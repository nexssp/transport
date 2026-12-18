package middleware

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"

	"github.com/nexssp/kernel/xctx"
	"github.com/nexssp/kernel/xerr"
)

// ErrorPresenter returns optional, already-sanitized diagnostic metadata for an
// internal HTTP error. It is called only after explicit configuration and only
// for internal errors whose response status is 5xx. The returned value is
// serialized to the client, so implementations must expose only approved data
// and must scrub values originating from errors, source files, requests, or
// secrets before returning. Returning nil preserves the standard public error
// response.
type ErrorPresenter func(ctx context.Context, err error, appErr *xerr.AppError) any

// PresentedErrorEnvelope declares the HTTP error response fields explicitly,
// avoiding promoted marshal methods from embedded error response types.
type PresentedErrorEnvelope struct {
	Error      string                 `json:"error"`
	Message    string                 `json:"message"`
	RequestID  string                 `json:"request_id,omitempty"`
	Details    xerr.ValidationDetails `json:"details,omitempty"`
	Diagnostic any                    `json:"diagnostic,omitempty"`
}

type errorPresenterContextKey struct{}

// WithErrorPresenterContext makes an explicitly configured presenter available
// to downstream middleware such as Recovery. A nil presenter leaves the handler
// chain unchanged.
func WithErrorPresenterContext(presenter ErrorPresenter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if presenter == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := context.WithValue(r.Context(), errorPresenterContextKey{}, presenter)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// ErrorPresenterFromContext returns a presenter explicitly attached to ctx.
func ErrorPresenterFromContext(ctx context.Context) (ErrorPresenter, bool) {
	if ctx == nil {
		return nil, false
	}
	presenter, ok := ctx.Value(errorPresenterContextKey{}).(ErrorPresenter)
	return presenter, ok && presenter != nil
}

// PresentErrorEnvelope applies an explicitly configured presenter only to
// internal 5xx errors. It is shared by thttp and Recovery so both paths keep
// the same response and nil/panic behavior.
func PresentErrorEnvelope(ctx context.Context, err error, appErr *xerr.AppError, requestID string, status int, presenter ErrorPresenter, logger *slog.Logger, logAttrs ...any) (any, bool) {
	if appErr == nil {
		appErr = xerr.From(err)
	}
	public := appErr.Public(requestID)
	if presenter == nil || status < http.StatusInternalServerError || appErr == nil || appErr.Kind != xerr.KindInternal {
		return public, false
	}

	diagnostic, panicked := callErrorPresenter(ctx, presenter, err, appErr)
	if panicked {
		LogPresenterFailure(ctx, logger, requestID, logAttrs...)
	}
	if isNilPresenterResult(diagnostic) {
		return public, false
	}
	return PresentedErrorEnvelope{
		Error:      public.Error,
		Message:    public.Message,
		RequestID:  public.RequestID,
		Details:    public.Details,
		Diagnostic: diagnostic,
	}, true
}

// LogHTTPError emits safe, structured metadata for a server-side HTTP failure.
// Callers may provide compile-time action/route labels, error-type names, and a
// diagnostic returned by an explicitly configured presenter. They must never
// pass raw errors, request paths, bodies, panic values, or secrets.
func LogHTTPError(ctx context.Context, logger *slog.Logger, message string, appErr *xerr.AppError, requestID string, status int, attrs ...any) {
	if status < http.StatusInternalServerError || appErr == nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	fields := []any{"status", status, "kind", appErr.Kind}
	fields = append(fields, CorrelationLogAttrs(ctx, requestID)...)
	fields = append(fields, attrs...)
	logger.ErrorContext(ctx, message, fields...)
}

// PresentedDiagnosticLogAttrs returns a log attribute only when response is an
// envelope containing a presenter-approved diagnostic. Presenters must return
// sanitized, bounded data because the same diagnostic is included in the public
// error response.
func PresentedDiagnosticLogAttrs(response any) []any {
	envelope, ok := response.(PresentedErrorEnvelope)
	if !ok || isNilPresenterResult(envelope.Diagnostic) {
		return nil
	}
	return []any{"diagnostic", envelope.Diagnostic}
}

// CorrelationLogAttrs returns only the request/execution/trace identifiers
// available in ctx. An explicit requestID takes precedence over the context.
func CorrelationLogAttrs(ctx context.Context, requestID string) []any {
	if requestID == "" {
		requestID = xctx.RequestIDFrom(ctx)
	}
	attrs := make([]any, 0, 8)
	appendAttr := func(name, value string) {
		if value != "" {
			attrs = append(attrs, name, value)
		}
	}
	appendAttr("request_id", requestID)
	appendAttr("execution_id", xctx.ExecutionIDFrom(ctx))
	appendAttr("trace_id", xctx.TraceIDFrom(ctx))
	appendAttr("span_id", xctx.SpanIDFrom(ctx))
	return attrs
}

// LogPresenterFailure records a presenter failure without logging its panic
// value or any raw diagnostic data.
func LogPresenterFailure(ctx context.Context, logger *slog.Logger, requestID string, attrs ...any) {
	if logger == nil {
		logger = slog.Default()
	}
	fields := CorrelationLogAttrs(ctx, requestID)
	fields = append(fields, attrs...)
	logger.ErrorContext(ctx, "thttp: error presenter failed", fields...)
}

func callErrorPresenter(ctx context.Context, presenter ErrorPresenter, err error, appErr *xerr.AppError) (diagnostic any, panicked bool) {
	defer func() {
		if recover() != nil {
			diagnostic = nil
			panicked = true
		}
	}()
	return presenter(ctx, err, appErr), false
}

func isNilPresenterResult(value any) bool {
	if value == nil {
		return true
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return reflected.IsNil()
	case reflect.Array, reflect.Bool, reflect.Complex64, reflect.Complex128, reflect.Float32, reflect.Float64,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Invalid,
		reflect.String, reflect.Struct, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32,
		reflect.Uint64, reflect.Uintptr, reflect.UnsafePointer:
		return false
	}
	return false
}
