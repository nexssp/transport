// Package transport defines the universal boundary interface for Nexss applications.
// Concrete adapters (thttp, tcli, tbus, cron, tworker) translate incoming network or CLI
// invocations into typed action.Executable dispatches.
package transport

import (
	"context"
	"fmt"
	"net/http"

	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xerr"
)

// Standard transport-level correlation headers and keys.
const (
	HeaderRequestID   = "X-Request-ID"
	HeaderExecutionID = "X-Execution-ID"
	HeaderTraceID     = "X-Trace-ID"
	HeaderSpanID      = "X-Span-ID"
)

type httpExchangeContextKey struct{}

// HTTPExchange carries the live request and response writer for one HTTP
// dispatch. It is request-scoped and must not be retained or serialized.
type HTTPExchange struct {
	Request  *http.Request
	Response http.ResponseWriter
}

// WithHTTPExchange attaches an HTTP exchange to ctx.
func WithHTTPExchange(ctx context.Context, request *http.Request, response http.ResponseWriter) context.Context {
	if ctx == nil || request == nil || response == nil {
		return ctx
	}
	return context.WithValue(ctx, httpExchangeContextKey{}, HTTPExchange{Request: request, Response: response})
}

// HTTPExchangeFromContext returns the request-scoped HTTP exchange, if present.
func HTTPExchangeFromContext(ctx context.Context) (HTTPExchange, bool) {
	if ctx == nil {
		return HTTPExchange{}, false
	}
	exchange, ok := ctx.Value(httpExchangeContextKey{}).(HTTPExchange)
	return exchange, ok && exchange.Request != nil && exchange.Response != nil
}

// Transport defines the universal lifecycle and routing contract for protocol listeners.
type Transport interface {
	fmt.Stringer

	// CanHandle reports whether this transport can process the given routing binding.
	CanHandle(b action.Binding) bool

	// Mount registers actions into the transport's internal routing table.
	Mount(actions []action.AnyAction)

	// Do starts the transport listener loop and blocks until ctx is canceled.
	Do(ctx context.Context, v any) (any, error)
}

// MapToHTTPStatus converts an xerr.Kind to its corresponding standard HTTP status code.
func MapToHTTPStatus(k xerr.Kind) int {
	switch k { //nolint:exhaustive // Internal and Shutdown intentionally share the default 500 response
	case xerr.KindBadRequest, xerr.KindValidation:
		return http.StatusBadRequest
	case xerr.KindUnsupportedMediaType:
		return http.StatusUnsupportedMediaType
	case xerr.KindUnauthorized:
		return http.StatusUnauthorized
	case xerr.KindForbidden:
		return http.StatusForbidden
	case xerr.KindNotFound:
		return http.StatusNotFound
	case xerr.KindConflict:
		return http.StatusConflict
	case xerr.KindMethodNotAllowed:
		return http.StatusMethodNotAllowed
	case xerr.KindRateLimit, xerr.KindTooManyRequests:
		return http.StatusTooManyRequests
	case xerr.KindTimeout:
		return http.StatusGatewayTimeout
	case xerr.KindUnavailable, xerr.KindDatabase, xerr.KindCircuitBreaker:
		return http.StatusServiceUnavailable
	case xerr.KindCanceled:
		return 499 // Client Closed Request
	default:
		return http.StatusInternalServerError
	}
}
