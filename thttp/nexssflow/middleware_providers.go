package nexssflow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nexssp/flow/compiler/contracts"
)

const httpMiddlewareServicePrefix = "transport.http_middleware."

// HTTPMiddlewareFactory constructs one middleware for the current Flow
// invocation. Implementations must not retain request-scoped values after return.
type HTTPMiddlewareFactory func(context.Context) (func(http.Handler) http.Handler, error)

// HTTPMiddlewareServiceSlot maps the configured short name to its stable service
// slot. The name must satisfy Flow's domain-neutral service-name rules.
func HTTPMiddlewareServiceSlot(name string) string {
	return httpMiddlewareServicePrefix + name
}

func middlewareProviderSlots(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	names := strings.Split(raw, ",")
	slots := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if !contracts.ValidServiceName(name) {
			return nil, fmt.Errorf("thttp: invalid HTTP middleware provider name %q", name)
		}
		if _, duplicate := seen[name]; duplicate {
			return nil, fmt.Errorf("thttp: HTTP middleware provider %q is listed more than once", name)
		}
		seen[name] = struct{}{}
		slots = append(slots, HTTPMiddlewareServiceSlot(name))
	}
	return slots, nil
}

func configuredHTTPMiddlewares(ctx context.Context, raw string) ([]func(http.Handler) http.Handler, error) {
	slots, err := middlewareProviderSlots(raw)
	if err != nil {
		return nil, err
	}
	if len(slots) == 0 {
		return nil, nil
	}
	registry, ok := contracts.ServiceRegistryFromContext(ctx)
	if !ok || registry == nil {
		return nil, errors.New("thttp.listen: invocation service registry is unavailable")
	}
	middlewares := make([]func(http.Handler) http.Handler, 0, len(slots))
	for _, slot := range slots {
		name := strings.TrimPrefix(slot, httpMiddlewareServicePrefix)
		value, exists := registry.Get(slot)
		if !exists {
			return nil, fmt.Errorf("thttp.listen: HTTP middleware provider %q requires missing service slot %q", name, slot)
		}
		factory, ok := value.(HTTPMiddlewareFactory)
		if !ok || factory == nil {
			return nil, fmt.Errorf("thttp.listen: service slot %q has type %T, want nexssflow.HTTPMiddlewareFactory", slot, value)
		}
		middleware, factoryErr := factory(ctx)
		if factoryErr != nil {
			return nil, fmt.Errorf("thttp.listen: construct HTTP middleware provider %q: %w", name, factoryErr)
		}
		if middleware == nil {
			return nil, fmt.Errorf("thttp.listen: HTTP middleware provider %q returned nil", name)
		}
		middlewares = append(middlewares, middleware)
	}
	return middlewares, nil
}
