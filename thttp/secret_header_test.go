package thttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexssp/flow/compiler/secret"
	"github.com/nexssp/kernel/action"

	"github.com/nexssp/transport"
	"github.com/nexssp/transport/thttp"
)

func TestSecretHeaderBindingUsesConfiguredHeaderAndOverridesBody(t *testing.T) {
	var got secret.Value
	act := action.New("secret.custom_header", func(_ context.Context, input map[string]any) (map[string]any, error) {
		value, ok := input["credential"].(secret.Value)
		if !ok {
			t.Errorf("credential type = %T, want secret.Value", input["credential"])
		} else {
			got = value
		}
		if input["keep"] != "body" {
			t.Errorf("keep = %v, want body", input["keep"])
		}
		return map[string]any{"ok": true}, nil
	}).Route(thttp.POST("/secret/custom-header")).Route(thttp.SecretHeaderBinding{
		Header: "X-Api-Key",
		Field:  "credential",
	}).Build()

	server := thttp.New("")
	server.Mount([]action.AnyAction{act})
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/secret/custom-header", strings.NewReader(`{"credential":"body-spoof","keep":"body"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Api-Key", "custom-header-secret")
	request.Header.Set("Authorization", "not-the-configured-header")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}

	var observed string
	if err := secret.WithValue(got, func(value []byte) error { observed = string(value); return nil }); err != nil {
		t.Fatal(err)
	}
	if observed != "custom-header-secret" {
		t.Fatalf("secret value = %q, want configured X-API-Key value", observed)
	}
}

func TestSecretHeaderInvalidDuplicateIncludesRequestID(t *testing.T) {
	act := action.New("secret.request_id", func(context.Context, map[string]any) (map[string]any, error) {
		t.Error("action executed for duplicate secret headers")
		return nil, nil
	}).Route(thttp.POST("/secret/request-id")).Route(thttp.SecretHeaderBinding{
		Header: "Authorization",
		Field:  "credential",
	}).Build()
	server := thttp.New("")
	server.Mount([]action.AnyAction{act})

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/secret/request-id", strings.NewReader(`{}`))
	request.Header.Add("Authorization", "Bearer first")
	request.Header.Add("Authorization", "Bearer second")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s, want 400", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "Bearer") {
		t.Fatalf("error response exposed an Authorization value: %s", response.Body.String())
	}
	requestID := response.Header().Get(transport.HeaderRequestID)
	if requestID == "" {
		t.Fatal("response is missing its generated request ID")
	}
	var body struct {
		RequestID string `json:"request_id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.RequestID != requestID {
		t.Fatalf("body request_id = %q, response header = %q", body.RequestID, requestID)
	}
}

func TestSecretHeaderRejectsMalformedAndNonObjectJSON(t *testing.T) {
	called := false
	act := action.New("secret.object_body", func(context.Context, any) (any, error) {
		called = true
		return map[string]any{"ok": true}, nil
	}).Route(thttp.POST("/secret/object-body")).Route(thttp.SecretHeaderBinding{
		Header: "X-Api-Key",
		Field:  "credential",
	}).Build()
	server := thttp.New("")
	server.Mount([]action.AnyAction{act})

	for _, body := range []string{`{"credential":`, `[1, 2]`, `"hello"`} {
		t.Run(body, func(t *testing.T) {
			called = false
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/secret/object-body", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("X-Api-Key", "request-secret")
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", response.Code, response.Body.String())
			}
			if called {
				t.Fatal("action executed for invalid or non-object JSON")
			}
		})
	}
}

func TestMountRejectsInvalidSecretHeaderBindings(t *testing.T) {
	credential := thttp.SecretHeaderBinding{Header: "Authorization", Field: "credential"}
	cases := []struct {
		name       string
		bindings   []action.Binding
		idempotent bool
		want       string
	}{
		{
			name:     "duplicate bindings",
			bindings: []action.Binding{thttp.POST("/secret/duplicate"), credential, &credential},
			want:     "multiple :secret_header bindings",
		},
		{
			name:     "empty header",
			bindings: []action.Binding{thttp.POST("/secret/empty-header"), thttp.SecretHeaderBinding{Field: "credential"}},
			want:     "invalid :secret_header header name",
		},
		{
			name:     "invalid header syntax",
			bindings: []action.Binding{thttp.POST("/secret/invalid-header"), thttp.SecretHeaderBinding{Header: "X Bad", Field: "credential"}},
			want:     "invalid :secret_header header name",
		},
		{
			name:     "empty field",
			bindings: []action.Binding{thttp.POST("/secret/empty-field"), thttp.SecretHeaderBinding{Header: "Authorization"}},
			want:     "empty or invalid :secret_header field",
		},
		{
			name:     "whitespace field",
			bindings: []action.Binding{thttp.POST("/secret/whitespace-field"), thttp.SecretHeaderBinding{Header: "Authorization", Field: " "}},
			want:     "empty or invalid :secret_header field",
		},
		{
			name:     "requires typed route",
			bindings: []action.Binding{credential},
			want:     ":secret_header requires a typed :route",
		},
		{
			name:     "raw route",
			bindings: []action.Binding{thttp.POST("/secret/raw-typed"), thttp.RawRoute(http.MethodPost, "/secret/raw"), credential},
			want:     "cannot combine :secret_header with raw or streaming routes",
		},
		{
			name:     "NDJSON route",
			bindings: []action.Binding{thttp.POST("/secret/ndjson-typed"), thttp.StreamRoute(http.MethodPost, "/secret/ndjson"), credential},
			want:     "cannot combine :secret_header with raw or streaming routes",
		},
		{
			name:     "SSE route",
			bindings: []action.Binding{thttp.POST("/secret/sse-typed"), thttp.Stream("/secret/sse"), credential},
			want:     "cannot combine :secret_header with raw or streaming routes",
		},
		{
			name: "raw HTTP handler",
			bindings: []action.Binding{
				thttp.POST("/secret/raw-handler-typed"),
				thttp.RawHandler(http.MethodPost, "/secret/raw-handler", func(http.ResponseWriter, *http.Request) {}),
				credential,
			},
			want: "cannot combine :secret_header with raw or streaming routes",
		},
		{
			name:       "idempotency",
			bindings:   []action.Binding{thttp.POST("/secret/idempotent"), credential},
			idempotent: true,
			want:       "cannot combine :secret_header with :idempotent",
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			builder := action.New("secret.validation."+strings.ReplaceAll(testCase.name, " ", "_"), func(context.Context, map[string]any) (map[string]any, error) {
				return nil, nil
			})
			if testCase.idempotent {
				builder = builder.Idempotent()
			}
			act := builder.Route(testCase.bindings...).Build()
			assertMountPanicsWith(t, act, testCase.want)
		})
	}
}

func assertMountPanicsWith(t *testing.T, act action.AnyAction, want string) {
	t.Helper()
	meta := act.Describe()
	defer func() {
		recovered := recover()
		if recovered == nil {
			t.Fatal("Mount succeeded, want validation panic")
		}
		message := fmt.Sprint(recovered)
		if !strings.Contains(message, want) {
			t.Fatalf("panic=%q, want substring %q", message, want)
		}
		if meta == nil || !strings.Contains(message, fmt.Sprintf("action %q", meta.Name)) {
			t.Fatalf("panic=%q, want action name %q", message, meta.Name)
		}
	}()
	thttp.New("").Mount([]action.AnyAction{act})
}
