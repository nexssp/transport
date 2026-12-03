package nexssflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexssp/flow/compiler"
	"github.com/nexssp/flow/compiler/secret"
	"github.com/nexssp/kernel/action"

	"github.com/nexssp/transport/thttp"
	thttpflow "github.com/nexssp/transport/thttp/nexssflow"
)

func TestSecretHeaderRouteInjectsTypedSecret(t *testing.T) {
	var got secret.Value
	var act action.AnyAction = action.New("secret.echo", func(_ context.Context, payload any) (any, error) {
		input, ok := payload.(map[string]any)
		if !ok {
			t.Errorf("input type = %T, want map[string]any", payload)
			return nil, nil
		}
		v, ok := input["credential"].(secret.Value)
		if !ok {
			t.Errorf("credential type = %T, want secret.Value", input["credential"])
		} else {
			got = v
		}
		return map[string]any{"ok": true}, nil
	}).Build()
	table := compiler.NewModifierTable(thttpflow.Bundle(nil).Modifiers...)
	modified, err := table.ApplyAll(act, []string{"route=POST /secret", "secret_header=Authorization=credential"})
	if err != nil {
		t.Fatal(err)
	}
	act = modified
	serve := func(auth string, duplicate bool) *httptest.ResponseRecorder {
		server := thttp.New("")
		server.Mount([]action.AnyAction{act})
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/secret", strings.NewReader(`{"credential":"body-spoof","other":"kept"}`))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if duplicate {
			req.Header.Add("Authorization", "second")
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		return w
	}
	response := serve("Bearer correct", false)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var observed string
	if err := secret.WithValue(got, func(b []byte) error { observed = string(b); return nil }); err != nil {
		t.Fatal(err)
	}
	if observed != "Bearer correct" {
		t.Fatalf("secret value=%q", observed)
	}

	response = serve("", false)
	if response.Code != http.StatusOK {
		t.Fatalf("missing-header status=%d body=%s", response.Code, response.Body.String())
	}
	if !secret.IsEmpty(got) {
		t.Fatalf("missing Authorization injected nonempty secret")
	}

	response = serve("Bearer one", true)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("duplicate status=%d, want 400", response.Code)
	}
	if strings.Contains(response.Body.String(), "Bearer") {
		t.Fatalf("error exposed header: %s", response.Body.String())
	}

	// Ordinary routes do not alter arbitrary JSON map input or reject Authorization headers.
	plain := action.New("plain.echo", func(_ context.Context, input map[string]any) (map[string]any, error) { return input, nil }).Route(thttp.POST("/plain")).Build()
	server := thttp.New("")
	server.Mount([]action.AnyAction{plain})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/plain", strings.NewReader(`{"Authorization":"ordinary"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	server.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Authorization":"ordinary"`) {
		t.Fatalf("ordinary JSON changed: %d %s", w.Code, w.Body.String())
	}
	for _, values := range [][]string{{" "}, {"first", "second"}} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/plain", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		for _, value := range values {
			req.Header.Add("Authorization", value)
		}
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("ordinary route rejected Authorization values %q: %d %s", values, w.Code, w.Body.String())
		}
	}
}

func TestSecretHeaderRouteInjectsTypedSecretIntoStructRequest(t *testing.T) {
	type request struct {
		JobID               string       `json:"job_id"`
		ClientAuthorization secret.Value `json:"-"`
	}
	var got secret.Value
	act := action.New("secret.typed_echo", func(_ context.Context, input *request) (map[string]any, error) {
		if input.JobID != "body-job" {
			t.Errorf("job_id = %q, want body-job", input.JobID)
		}
		got = input.ClientAuthorization
		return map[string]any{"ok": true}, nil
	}).Build()
	table := compiler.NewModifierTable(thttpflow.Bundle(nil).Modifiers...)
	modified, err := table.ApplyAll(act, []string{"route=POST /typed-secret", "secret_header=Authorization=client_authorization"})
	if err != nil {
		t.Fatal(err)
	}
	server := thttp.New("")
	server.Mount([]action.AnyAction{modified})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/typed-secret", strings.NewReader(`{"job_id":"body-job","ClientAuthorization":"body-spoof"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer typed-secret")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var observed string
	if err := secret.WithValue(got, func(value []byte) error { observed = string(value); return nil }); err != nil {
		t.Fatal(err)
	}
	if observed != "Bearer typed-secret" {
		t.Fatalf("typed secret value = %q, want injected Authorization header", observed)
	}
}

func TestSecretHeaderBindingInjectsIntoJSONOmittedStructField(t *testing.T) {
	type request struct {
		JobID               string       `json:"job_id"`
		ClientAuthorization secret.Value `json:"-"`
	}
	var got secret.Value
	act := action.New("secret.json_omitted_echo", func(_ context.Context, input *request) (map[string]any, error) {
		got = input.ClientAuthorization
		return map[string]any{"ok": true}, nil
	}).Route(thttp.POST("/typed-secret/json-omitted")).Route(thttp.SecretHeaderBinding{
		Header: "Authorization",
		Field:  "client_authorization",
	}).Build()
	server := thttp.New("")
	server.Mount([]action.AnyAction{act})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/typed-secret/json-omitted", strings.NewReader(`{"job_id":"body-job","client_authorization":"body-spoof"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer json-omitted-secret")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var observed string
	if err := secret.WithValue(got, func(value []byte) error { observed = string(value); return nil }); err != nil {
		t.Fatal(err)
	}
	if observed != "Bearer json-omitted-secret" {
		t.Fatalf("json-omitted secret = %q, want injected Authorization header", observed)
	}
}

func TestSecretHeaderModifierRejectsInvalidValues(t *testing.T) {
	table := compiler.NewModifierTable(thttpflow.Bundle(nil).Modifiers...)
	for _, raw := range []string{"secret_header=Bearer=token", "secret_header=Authorization=bad-name", "secret_header=Authorization=1bad", "secret_header=Authorization=token;leak"} {
		t.Run(raw, func(t *testing.T) {
			probe := action.New("invalid", func(context.Context, any) (any, error) { return nil, nil }).Build()
			_, err := table.ApplyAll(probe, []string{raw})
			if err == nil {
				t.Fatalf("ApplyAll(%q) unexpectedly succeeded", raw)
			}
			if strings.Contains(err.Error(), "Bearer") || strings.Contains(err.Error(), "leak") {
				t.Fatalf("compile error disclosed modifier value: %v", err)
			}
		})
	}
}
