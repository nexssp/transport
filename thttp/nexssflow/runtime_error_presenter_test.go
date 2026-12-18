package nexssflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexssp/flow/compiler"
	"github.com/nexssp/flow/native"
	"github.com/nexssp/flow/runner"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport/internal/flowutil"
	"github.com/nexssp/transport/thttp"
)

func TestRuntimeConfigExplicitlyWiresErrorPresenter(t *testing.T) {
	const causeCanary = "flow-error-cause-canary"
	flowFailure := action.New("reviewprobe.fail", func(context.Context, any) (any, error) {
		return nil, xerr.Internal(causeCanary)
	}).Build()
	bundle := compiler.Bundle{
		ID:        "runtime-error-presenter-test",
		Libraries: []action.Library{{Name: "reviewprobe", Actions: []action.AnyAction{flowFailure}}},
	}
	flowConfig, err := runner.BuildConfig(append(native.Bundles(), bundle))
	if err != nil {
		t.Fatalf("BuildConfig: %v", err)
	}
	flowSource := `@pipeline handle
  reviewprobe.fail
@end
pipeline.handle
`
	_, flowErr := runner.Execute(context.Background(), flowConfig, flowSource, "main.nflow", nil)
	if flowErr == nil {
		t.Fatal("runner.Execute succeeded, want a Flow action error")
	}

	calls := 0
	presenter := func(ctx context.Context, err error, appErr *xerr.AppError) any {
		calls++
		if err == nil || appErr == nil || appErr.Kind != xerr.KindInternal {
			t.Errorf("presenter received err=%v appErr=%#v", err, appErr)
		}
		diagnostic, ok := flowutil.SanitizedDiagnosticOf(ctx, err)
		if !ok {
			t.Error("presenter could not retrieve the post-Execute sanitized Flow snapshot")
			return nil
		}
		if diagnostic.Code != string(xerr.KindInternal) || diagnostic.Stage != "run" || len(diagnostic.CallFrames) == 0 {
			t.Errorf("presenter received incomplete Flow diagnostic: %#v", diagnostic)
		}
		return diagnostic
	}
	failingAction := action.New("fixture.failure", func(context.Context, struct{}) (any, error) {
		return nil, flowErr
	}).Route(thttp.HTTPRoute{Method: http.MethodGet, Path: "/failure"}).Build()

	request := func() *http.Request {
		return httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/failure", http.NoBody)
	}

	server, err := newListenerServer(Config{}, RuntimeConfig{ErrorPresenter: presenter}, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server.Mount([]action.AnyAction{failingAction})
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request())
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"stage":"run"`) || !strings.Contains(response.Body.String(), `"call_frames"`) {
		t.Fatalf("configured presenter status=%d body=%q", response.Code, response.Body.String())
	}
	if calls != 1 {
		t.Fatalf("presenter calls=%d, want 1", calls)
	}
	if strings.Contains(response.Body.String(), causeCanary) {
		t.Fatalf("configured response leaked the original cause: %q", response.Body.String())
	}

	defaultServer, err := newListenerServer(Config{}, RuntimeConfig{}, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defaultServer.Mount([]action.AnyAction{failingAction})
	defaultResponse := httptest.NewRecorder()
	defaultServer.Handler().ServeHTTP(defaultResponse, request())
	if defaultResponse.Code != http.StatusInternalServerError || !strings.Contains(defaultResponse.Body.String(), `"message":"internal server error"`) || strings.Contains(defaultResponse.Body.String(), `"diagnostic"`) || strings.Contains(defaultResponse.Body.String(), causeCanary) {
		t.Fatalf("default response changed or leaked the cause: status=%d body=%q", defaultResponse.Code, defaultResponse.Body.String())
	}
}
