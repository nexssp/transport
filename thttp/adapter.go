package thttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xctx"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport"
	httpmiddleware "github.com/nexssp/transport/thttp/middleware"
)

var sequence atomic.Uint64

type AdapterConfig struct {
	MaxBodyBytes        int64
	GenerateExecutionID bool
	Methods             []string
	Logger              *slog.Logger
}

type AdapterOption func(*AdapterConfig)

func WithMaxBodyBytes(n int64) AdapterOption {
	return func(c *AdapterConfig) {
		if n > 0 {
			c.MaxBodyBytes = n
		}
	}
}

func WithAdapterLogger(logger *slog.Logger) AdapterOption {
	return func(c *AdapterConfig) { c.Logger = logger }
}

func WithMethods(methods ...string) AdapterOption {
	return func(c *AdapterConfig) {
		if len(methods) > 0 {
			c.Methods = append(c.Methods[:0], methods...)
		}
	}
}

func HTTP[Req, Res any](act *action.BuiltAction[Req, Res], options ...AdapterOption) http.Handler {
	cfg := AdapterConfig{
		MaxBodyBytes:        10 << 20,
		GenerateExecutionID: true,
		Methods:             []string{http.MethodPost},
	}
	for _, opt := range options {
		if opt != nil {
			opt(&cfg)
		}
	}

	return RequestIdentity(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actionLabel := ""
		if act != nil {
			actionLabel = actionName(act.GetMeta())
		}
		if !allowedMethod(r.Method, cfg.Methods) {
			w.Header().Set("Allow", strings.Join(cfg.Methods, ", "))
			writeErrorWithRequestID(r.Context(), w, xerr.MethodNotAllowed("method not allowed"), xctx.RequestIDFrom(r.Context()), r, actionLabel, cfg.Logger)
			return
		}
		if act == nil {
			writeErrorWithRequestID(r.Context(), w, xerr.Internal("nil action"), xctx.RequestIDFrom(r.Context()), r, actionLabel, cfg.Logger)
			return
		}

		ctx := r.Context()
		requestID := xctx.RequestIDFrom(ctx)
		executionID := r.Header.Get(transport.HeaderExecutionID)
		if executionID == "" && cfg.GenerateExecutionID {
			executionID = "exec-" + strconv.FormatInt(time.Now().UnixNano(), 10) + "-" + strconv.FormatUint(sequence.Add(1), 10)
		}
		if executionID != "" {
			ctx = action.WithExecutionID(ctx, executionID)
			w.Header().Set(transport.HeaderExecutionID, executionID)
		}
		if requestID != "" {
			w.Header().Set(transport.HeaderRequestID, requestID)
		}
		traceID, spanID := r.Header.Get(transport.HeaderTraceID), r.Header.Get(transport.HeaderSpanID)
		if traceID != "" || spanID != "" {
			ctx = action.WithTraceContext(ctx, traceID, spanID)
		}
		if cfg.MaxBodyBytes > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, cfg.MaxBodyBytes)
		}
		defer r.Body.Close()

		decoder := json.NewDecoder(r.Body)
		decodeFailed := false
		decode := func(v any) error {
			if err := decoder.Decode(v); err != nil {
				if errors.Is(err, io.EOF) {
					return nil // Treat empty body safely as zero-value payload
				}
				decodeFailed = true
				return err
			}
			var extra any
			if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
				decodeFailed = true
				if err == nil {
					return errors.New("multiple JSON values in payload")
				}
				return err
			}
			return nil
		}

		result, err := act.ExecuteDecoded(ctx, decode)
		if err != nil {
			if decodeFailed {
				if !isMaxBytesError(err) {
					err = xerr.BadRequest("invalid JSON payload", err)
				}
			}
			writeErrorWithRequestID(ctx, w, err, requestID, r, actionLabel, cfg.Logger)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result) //nolint:errcheck // response write failure is terminal
	}))
}

// HTTPWithErrorPresenter builds the standalone adapter with an explicitly
// configured presenter for already-sanitized internal error diagnostics. It
// preserves AdapterConfig's existing public fields and the default HTTP wire
// contract when presenter is nil or returns nil.
func HTTPWithErrorPresenter[Req, Res any](act *action.BuiltAction[Req, Res], presenter ErrorPresenter, options ...AdapterOption) http.Handler {
	handler := HTTP(act, options...)
	return httpmiddleware.WithErrorPresenterContext(presenter)(handler)
}

func allowedMethod(method string, methods []string) bool {
	return slices.Contains(methods, method)
}

func isMaxBytesError(err error) bool {
	maxBytesErr, matched := errors.AsType[*http.MaxBytesError](err)
	return matched && maxBytesErr != nil
}

func writeErrorWithRequestID(ctx context.Context, w http.ResponseWriter, err error, requestID string, request *http.Request, actionLabel string, logger *slog.Logger) {
	status, err := normalizeBodyLimitError(err, http.StatusRequestEntityTooLarge)
	presenter, _ := httpmiddleware.ErrorPresenterFromContext(ctx)
	response, _ := presentHTTPError(ctx, err, requestID, status, presenter, logger, httpErrorLogAttrsForStatus(status, actionLabel, request, err)...)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if encodeErr := json.NewEncoder(w).Encode(response); encodeErr != nil {
		loggerOrDefault(logger).ErrorContext(ctx, "thttp: write HTTP adapter error response", correlatedHTTPErrorLogAttrs(ctx, actionLabel, encodeErr, requestID)...)
	}
}
