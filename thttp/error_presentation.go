package thttp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport"
	httpmiddleware "github.com/nexssp/transport/thttp/middleware"
)

// ErrorPresenter is an optional, explicitly configured hook for adding
// already-sanitized diagnostics to internal HTTP errors. The default is nil,
// which preserves the standard Kernel public error response.
type ErrorPresenter = httpmiddleware.ErrorPresenter

func presentHTTPError(ctx context.Context, err error, requestID string, status int, presenter ErrorPresenter, logger *slog.Logger, logAttrs ...any) (any, bool) {
	appErr := xerr.From(err)
	response, presented := httpmiddleware.PresentErrorEnvelope(ctx, err, appErr, requestID, status, presenter, logger, logAttrs...)
	logAttrs = append(logAttrs, httpmiddleware.PresentedDiagnosticLogAttrs(response)...)
	httpmiddleware.LogHTTPError(ctx, logger, "thttp: HTTP request failed", appErr, requestID, status, logAttrs...)
	return response, presented
}

func loggerOrDefault(logger *slog.Logger) *slog.Logger {
	if logger != nil {
		return logger
	}
	return slog.Default()
}

func httpErrorLogAttrs(action string, request *http.Request, err error) []any {
	attrs := httpRequestLogAttrs(action, request)
	if err != nil {
		attrs = append(attrs, "error_type", fmt.Sprintf("%T", err))
	}
	return attrs
}

func httpErrorLogAttrsForStatus(status int, action string, request *http.Request, err error) []any {
	if status < http.StatusInternalServerError {
		return nil
	}
	return httpErrorLogAttrs(action, request, err)
}

func normalizeBodyLimitError(err error, bodyLimitStatus int) (int, error) {
	if maxBytesErr, ok := errors.AsType[*http.MaxBytesError](err); ok && maxBytesErr != nil {
		return bodyLimitStatus, xerr.BadRequest("request body too large", err)
	}
	return transport.MapToHTTPStatus(xerr.From(err).Kind), err
}

func httpRequestLogAttrs(action string, request *http.Request) []any {
	attrs := make([]any, 0, 4)
	if action != "" {
		attrs = append(attrs, "action", action)
	}
	if request != nil {
		if request.Method != "" {
			attrs = append(attrs, "method", request.Method)
		}
	}
	return attrs
}

func httpRequestLogAttrsFromContext(ctx context.Context, action string) []any {
	exchange, ok := transport.HTTPExchangeFromContext(ctx)
	if !ok {
		return httpRequestLogAttrs(action, nil)
	}
	return httpRequestLogAttrs(action, exchange.Request)
}

func correlatedHTTPErrorLogAttrs(ctx context.Context, action string, err error, requestID string) []any {
	attrs := correlatedHTTPRequestLogAttrs(ctx, action, requestID)
	return append(attrs, errorTypeLogAttr(err)...)
}

func correlatedHTTPRequestLogAttrs(ctx context.Context, action, requestID string) []any {
	attrs := httpmiddleware.CorrelationLogAttrs(ctx, requestID)
	return append(attrs, httpRequestLogAttrsFromContext(ctx, action)...)
}

func errorTypeLogAttr(err error) []any {
	if err == nil {
		return nil
	}
	return []any{"error_type", fmt.Sprintf("%T", err)}
}
