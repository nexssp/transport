package nexssflow

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nexssp/flow/compiler/contracts"
	"github.com/nexssp/flow/native"
	"github.com/nexssp/flow/runner"
)

func TestConfiguredHTTPMiddlewaresFailClosedWithoutRegistryOrSlot(t *testing.T) {
	if _, err := configuredHTTPMiddlewares(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "service registry") {
		t.Fatalf("expected invocation-registry error, got %v", err)
	}
	ctx := middlewareTestContext(t, map[string]any{
		"missing": HTTPMiddlewareFactory(func(context.Context) (func(http.Handler) http.Handler, error) {
			return func(next http.Handler) http.Handler { return next }, nil
		}),
	})
	if _, err := configuredHTTPMiddlewares(ctx, "other"); err == nil || !strings.Contains(err.Error(), "missing service slot") {
		t.Fatalf("expected missing service-slot error, got %v", err)
	}
}

func TestConfiguredHTTPMiddlewaresRejectInvalidAndDuplicateNames(t *testing.T) {
	if _, err := middlewareProviderSlots("invalid/provider"); err == nil || !strings.Contains(err.Error(), "invalid") {
		t.Fatalf("expected invalid provider name error, got %v", err)
	}
	if _, err := middlewareProviderSlots("example, example"); err == nil || !strings.Contains(err.Error(), "listed more than once") {
		t.Fatalf("expected duplicate provider error, got %v", err)
	}
}

func TestConfiguredHTTPMiddlewareFactoryWrapsListener(t *testing.T) {
	ctx := middlewareTestContext(t, map[string]any{
		"example": HTTPMiddlewareFactory(func(context.Context) (func(http.Handler) http.Handler, error) {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-Test-Middleware", "active")
					next.ServeHTTP(w, r)
				})
			}, nil
		}),
	})
	middlewares, err := configuredHTTPMiddlewares(ctx, "example")
	if err != nil {
		t.Fatalf("construct middleware: %v", err)
	}
	if len(middlewares) != 1 {
		t.Fatalf("expected one middleware, got %d", len(middlewares))
	}
	handler := middlewares[0](http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody))
	if response.Code != http.StatusNoContent || response.Header().Get("X-Test-Middleware") != "active" {
		t.Fatalf("middleware did not wrap request: status=%d header=%q", response.Code, response.Header().Get("X-Test-Middleware"))
	}
}

func TestConfiguredHTTPMiddlewareResolutionIsInvocationScopedAndOrdered(t *testing.T) {
	makeFactory := func(value string) HTTPMiddlewareFactory {
		return func(context.Context) (func(http.Handler) http.Handler, error) {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Add("X-Order", value)
					next.ServeHTTP(w, r)
				})
			}, nil
		}
	}
	ctxA := middlewareTestContext(t, map[string]any{
		"one": makeFactory("a"),
		"two": makeFactory("b"),
	})
	ctxB := middlewareTestContext(t, map[string]any{
		"one": makeFactory("x"),
		"two": makeFactory("y"),
	})
	for _, tc := range []struct {
		ctx  context.Context
		want string
	}{{ctxA, "a,b"}, {ctxB, "x,y"}} {
		middlewares, err := configuredHTTPMiddlewares(tc.ctx, "one,two")
		if err != nil {
			t.Fatalf("resolve invocation middleware: %v", err)
		}
		var handler http.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
		for i := range slices.Backward(middlewares) {
			handler = middlewares[i](handler)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody))
		if got := strings.Join(response.Header().Values("X-Order"), ","); got != tc.want {
			t.Fatalf("middleware order/value = %q, want %q", got, tc.want)
		}
	}
}

func TestConfiguredHTTPMiddlewareRejectsWrongTypeAndFactoryFailure(t *testing.T) {
	wrongType := middlewareTestContext(t, map[string]any{"example": "not a factory"})
	if _, err := configuredHTTPMiddlewares(wrongType, "example"); err == nil || !strings.Contains(err.Error(), "want nexssflow.HTTPMiddlewareFactory") {
		t.Fatalf("expected factory type error, got %v", err)
	}
	wantErr := errors.New("middleware init failed")
	broken := middlewareTestContext(t, map[string]any{
		"example": HTTPMiddlewareFactory(func(context.Context) (func(http.Handler) http.Handler, error) {
			return nil, wantErr
		}),
	})
	if _, err := configuredHTTPMiddlewares(broken, "example"); !errors.Is(err, wantErr) {
		t.Fatalf("factory error = %v, want %v", err, wantErr)
	}
}

func TestConfiguredHTTPMiddlewareRequirementFailsBuildConfig(t *testing.T) {
	bundle := Bundle(map[string]string{"middleware_providers": "missing"})
	if _, err := runner.BuildConfig(append(native.Bundles(), bundle)); err == nil || !strings.Contains(err.Error(), "has no provider") {
		t.Fatalf("BuildConfig error = %v, want missing provider requirement", err)
	}
}

func TestCombineMiddlewaresDoesNotMutateExistingBackingArray(t *testing.T) {
	base := func(http.Handler) http.Handler { return nil }
	additional := func(http.Handler) http.Handler { return nil }
	backing := make([]func(http.Handler) http.Handler, 2)
	backing[0] = base
	existing := backing[:1]
	combined := combineMiddlewares(existing, []func(http.Handler) http.Handler{additional})
	if len(combined) != 2 || combined[0] == nil || combined[1] == nil {
		t.Fatalf("combined middleware slice = %#v", combined)
	}
	if backing[1] != nil {
		t.Fatal("middleware composition wrote into the context-owned backing array")
	}
}

func middlewareTestContext(t *testing.T, providers map[string]any) context.Context {
	t.Helper()
	registry := contracts.NewServiceRegistry()
	for name, provider := range providers {
		if err := registry.Register(HTTPMiddlewareServiceSlot(name), provider); err != nil {
			t.Fatalf("register test factory: %v", err)
		}
	}
	return contracts.WithServiceRegistry(context.Background(), registry)
}
