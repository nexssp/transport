package middleware

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nexssp/kernel/xctx"
	"github.com/nexssp/kernel/xerr"
)

// Recovery catches panics that escape from downstream handlers, converts them
// into a sanitized 500 response, and logs safe structural metadata, correlation
// IDs, the panic's type, and a bounded set of server-side caller frames. Panic
// values and request paths/bodies are never logged.
func Recovery(logger *slog.Logger) func(http.Handler) http.Handler {
	return recovery(logger, nil, true)
}

// RecoveryWithErrorPresenter enables an explicitly trusted presenter for
// sanitized diagnostic metadata on recovered internal errors. If presenter is
// nil, the standard public error response is retained.
func RecoveryWithErrorPresenter(logger *slog.Logger, presenter ErrorPresenter) func(http.Handler) http.Handler {
	return recovery(logger, presenter, false)
}

func recovery(logger *slog.Logger, configured ErrorPresenter, useContextPresenter bool) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			tracked := &recoveryResponseWriter{ResponseWriter: w}
			defer func(ctx context.Context, request *http.Request) {
				rec := recover()
				if rec == nil {
					return
				}

				appErr := xerr.PanicRecovery(rec)
				reqID := xctx.RequestIDFrom(ctx)
				logAttrs := []any{"method", request.Method, "panic_type", fmt.Sprintf("%T", rec), "panic_frames", panicCallerFrames()}
				if tracked.committed {
					LogHTTPError(ctx, logger, "http_handler_panic", appErr, reqID, http.StatusInternalServerError, logAttrs...)
					return
				}

				presenter := configured
				if useContextPresenter {
					presenter, _ = ErrorPresenterFromContext(ctx)
				}
				response := recoveryErrorBody(ctx, appErr, reqID, presenter, logger, logAttrs...)
				logAttrs = append(logAttrs, PresentedDiagnosticLogAttrs(response)...)
				LogHTTPError(ctx, logger, "http_handler_panic", appErr, reqID, http.StatusInternalServerError, logAttrs...)

				tracked.Header().Set("Content-Type", "application/json")
				tracked.WriteHeader(http.StatusInternalServerError)
				if err := writeErrorJSON(tracked, response); err != nil {
					writeAttrs := CorrelationLogAttrs(ctx, reqID)
					writeAttrs = append(writeAttrs, "method", request.Method)
					logger.ErrorContext(ctx, "http_error_response_write_failed", writeAttrs...)
				}
			}(ctx, r)

			next.ServeHTTP(tracked, r)
		})
	}
}

func recoveryErrorBody(ctx context.Context, appErr *xerr.AppError, requestID string, presenter ErrorPresenter, logger *slog.Logger, logAttrs ...any) any {
	response, _ := PresentErrorEnvelope(ctx, appErr, appErr, requestID, http.StatusInternalServerError, presenter, logger, logAttrs...)
	return response
}

func panicCallerFrames() []string {
	const maxFrames = 8
	var pcs [32]uintptr
	n := runtime.Callers(2, pcs[:])
	if n == 0 {
		return nil
	}

	frames := runtime.CallersFrames(pcs[:n])
	callers := make([]string, 0, maxFrames)
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !strings.HasPrefix(frame.Function, "runtime.") && !strings.HasPrefix(frame.Function, "github.com/nexssp/transport/thttp/middleware.recovery") {
			callers = append(callers, fmt.Sprintf("%s:%d:%s", filepath.Base(frame.File), frame.Line, frame.Function))
			if len(callers) == maxFrames {
				break
			}
		}
		if !more {
			break
		}
	}
	return callers
}

// writeErrorJSON marshals explicitly declared response fields rather than
// relying on promoted methods from an embedded external error type.
func writeErrorJSON(w http.ResponseWriter, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = w.Write(body)
	return err
}

type recoveryResponseWriter struct {
	http.ResponseWriter
	committed bool
}

func (w *recoveryResponseWriter) WriteHeader(status int) {
	if w.committed {
		return
	}
	if status >= http.StatusOK || status == http.StatusSwitchingProtocols {
		w.committed = true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *recoveryResponseWriter) Write(body []byte) (int, error) {
	w.committed = true
	return w.ResponseWriter.Write(body)
}

func (w *recoveryResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *recoveryResponseWriter) Flush() {
	w.committed = true
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *recoveryResponseWriter) FlushError() error {
	w.committed = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *recoveryResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	w.committed = true
	return hijacker.Hijack()
}

func (w *recoveryResponseWriter) Push(target string, options *http.PushOptions) error {
	pusher, ok := w.ResponseWriter.(http.Pusher)
	if !ok {
		return http.ErrNotSupported
	}
	return pusher.Push(target, options)
}

func (w *recoveryResponseWriter) ReadFrom(reader io.Reader) (int64, error) {
	w.committed = true
	if readerFrom, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return readerFrom.ReadFrom(reader)
	}
	return io.Copy(struct{ io.Writer }{w.ResponseWriter}, reader)
}
