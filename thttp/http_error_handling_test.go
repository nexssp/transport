package thttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xctx"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport/thttp"
	httpmiddleware "github.com/nexssp/transport/thttp/middleware"
)

const (
	causeSentinel = "CAUSE_SECRET_SENTINEL"
	bodySentinel  = "REQUEST_BODY_SECRET_SENTINEL"
	pathSentinel  = "REQUEST_PATH_SECRET_SENTINEL"
)

type safeHTTPDiagnostic struct {
	Code   string `json:"code"`
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

func safeHTTPErrorPresenter(ctx context.Context, _ error, appErr *xerr.AppError) any {
	if appErr == nil || appErr.Kind != xerr.KindInternal {
		return nil
	}
	if xctx.RequestIDFrom(ctx) == "" {
		return nil
	}
	return safeHTTPDiagnostic{Code: "FLOW-TEST", File: "main.nflow", Line: 12, Column: 0}
}

func TestTypedInternalErrorKeepsDefaultSanitizedContract(t *testing.T) {
	act := action.New("error.default", func(context.Context, map[string]any) (any, error) {
		return nil, errors.New(causeSentinel)
	}).Route(thttp.POST("/error/default")).Build()
	server := thttp.New("")
	server.Mount([]action.AnyAction{act})

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/default", strings.NewReader(`{"value":"`+bodySentinel+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", "req-default")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)

	const want = "{\"error\":\"Internal\",\"message\":\"internal server error\",\"request_id\":\"req-default\"}\n"
	if response.Code != http.StatusInternalServerError || response.Body.String() != want {
		t.Fatalf("status=%d body=%q, want unchanged sanitized response %q", response.Code, response.Body.String(), want)
	}
	if strings.Contains(response.Body.String(), causeSentinel) || strings.Contains(response.Body.String(), bodySentinel) {
		t.Fatalf("response leaked a secret sentinel: %q", response.Body.String())
	}
}

func TestTypedPresenterIsExplicitAndOnlyAddsSafePayload(t *testing.T) {
	var calls int
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	presenter := func(ctx context.Context, err error, appErr *xerr.AppError) any {
		calls++
		if err == nil || appErr == nil || appErr.Kind != xerr.KindInternal {
			t.Fatalf("presenter received err=%v appErr=%#v", err, appErr)
		}
		if got := xctx.ExecutionIDFrom(ctx); got != "exec-typed" {
			t.Fatalf("execution ID in presenter context=%q", got)
		}
		return safeHTTPDiagnostic{Code: "FLOW-TEST", File: "main.nflow", Line: 12, Column: 0}
	}
	act := action.New("error.presented", func(context.Context, map[string]any) (any, error) {
		return nil, errors.New(causeSentinel)
	}).Route(thttp.POST("/error/presented")).Build()
	server := thttp.New("", thttp.WithLogger(logger), thttp.WithErrorPresenter(presenter))
	server.Mount([]action.AnyAction{act})

	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/presented", strings.NewReader(`{"value":"`+bodySentinel+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", "req-typed")
	request.Header.Set("X-Execution-Id", "exec-typed")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)

	var body struct {
		Error      string             `json:"error"`
		Message    string             `json:"message"`
		RequestID  string             `json:"request_id"`
		Diagnostic safeHTTPDiagnostic `json:"diagnostic"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || body.Error != "Internal" || body.Message != "internal server error" || body.RequestID != "req-typed" {
		t.Fatalf("status=%d body=%+v", response.Code, body)
	}
	if body.Diagnostic != (safeHTTPDiagnostic{Code: "FLOW-TEST", File: "main.nflow", Line: 12, Column: 0}) {
		t.Fatalf("diagnostic=%+v", body.Diagnostic)
	}
	if calls != 1 {
		t.Fatalf("presenter calls=%d, want 1", calls)
	}
	if strings.Contains(response.Body.String(), causeSentinel) || strings.Contains(response.Body.String(), bodySentinel) {
		t.Fatalf("response leaked a secret sentinel: %q", response.Body.String())
	}
	if !strings.Contains(logs.String(), `"diagnostic"`) || !strings.Contains(logs.String(), "FLOW-TEST") || !strings.Contains(logs.String(), "main.nflow") {
		t.Fatalf("server log omitted the scrubbed diagnostic: %q", logs.String())
	}
	for _, forbidden := range []string{causeSentinel, bodySentinel, pathSentinel} {
		if strings.Contains(logs.String(), forbidden) {
			t.Fatalf("server log leaked %q: %q", forbidden, logs.String())
		}
	}
}

func TestNilPresenterAndNonInternalErrorsPreservePublicResponse(t *testing.T) {
	var calls int
	presenter := func(context.Context, error, *xerr.AppError) any {
		calls++
		return map[string]string{"unexpected": "diagnostic"}
	}
	act := action.New("error.client", func(context.Context, struct{}) (any, error) {
		return nil, xerr.BadRequest("safe client message", errors.New(causeSentinel))
	}).Route(thttp.GET("/error/client")).Build()
	for _, server := range []*thttp.Transport{
		thttp.New("", thttp.WithErrorPresenter(nil)),
		thttp.New("", thttp.WithErrorPresenter(presenter)),
	} {
		server.Mount([]action.AnyAction{act})
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/error/client", http.NoBody)
		request.Header.Set("X-Request-ID", "req-client")
		response := httptest.NewRecorder()
		server.Handler().ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"message":"safe client message"`) || strings.Contains(response.Body.String(), "diagnostic") || strings.Contains(response.Body.String(), causeSentinel) {
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}
	}
	if calls != 0 {
		t.Fatalf("presenter calls for non-internal errors=%d, want 0", calls)
	}
}

func TestStreamAndRawErrorsUseOptInPresenterWithoutChangingRawDefault(t *testing.T) {
	streamAction := action.New("error.stream", func(context.Context, map[string]any) (any, error) {
		return nil, errors.New(causeSentinel)
	}).Route(thttp.StreamRoute(http.MethodPost, "/error/stream")).Build()
	defaultStreamServer := thttp.New("")
	defaultStreamServer.Mount([]action.AnyAction{streamAction})
	defaultStreamRequest := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/stream", strings.NewReader(`{"value":"`+bodySentinel+`"}`))
	defaultStreamRequest.Header.Set("Content-Type", "application/json")
	defaultStreamRequest.Header.Set("X-Request-ID", "req-stream-default")
	defaultStreamResponse := httptest.NewRecorder()
	defaultStreamServer.Handler().ServeHTTP(defaultStreamResponse, defaultStreamRequest)
	var defaultEvent map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(defaultStreamResponse.Body.Bytes()), &defaultEvent); err != nil {
		t.Fatal(err)
	}
	defaultError, ok := defaultEvent["error"].(map[string]any)
	if defaultEvent["type"] != "error" || !ok || defaultError["error"] != "Internal" || defaultError["message"] != "internal server error" || defaultError["request_id"] != "req-stream-default" {
		t.Fatalf("default stream error event=%#v", defaultEvent)
	}
	if _, ok := defaultError["diagnostic"]; ok || strings.Contains(defaultStreamResponse.Body.String(), causeSentinel) || strings.Contains(defaultStreamResponse.Body.String(), bodySentinel) {
		t.Fatalf("default stream error was enriched or leaked secrets: %q", defaultStreamResponse.Body.String())
	}

	streamServer := thttp.New("", thttp.WithErrorPresenter(safeHTTPErrorPresenter))
	streamServer.Mount([]action.AnyAction{streamAction})
	streamRequest := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/stream", strings.NewReader(`{"value":"`+bodySentinel+`"}`))
	streamRequest.Header.Set("Content-Type", "application/json")
	streamRequest.Header.Set("X-Request-ID", "req-stream")
	streamResponse := httptest.NewRecorder()
	streamServer.Handler().ServeHTTP(streamResponse, streamRequest)
	var event struct {
		Type  string `json:"type"`
		Error struct {
			Error      string             `json:"error"`
			Message    string             `json:"message"`
			RequestID  string             `json:"request_id"`
			Diagnostic safeHTTPDiagnostic `json:"diagnostic"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(streamResponse.Body.Bytes()), &event); err != nil {
		t.Fatal(err)
	}
	if event.Type != "error" || event.Error.Error != "Internal" || event.Error.Message != "internal server error" || event.Error.RequestID != "req-stream" || event.Error.Diagnostic.Code != "FLOW-TEST" {
		t.Fatalf("stream error event=%+v", event)
	}
	if strings.Contains(streamResponse.Body.String(), causeSentinel) || strings.Contains(streamResponse.Body.String(), bodySentinel) {
		t.Fatalf("stream leaked a secret sentinel: %q", streamResponse.Body.String())
	}

	rawAction := action.New("error.raw", func(context.Context, struct{}) (thttp.RawHTTPResponse, error) {
		return thttp.RawHTTPResponse{}, errors.New(causeSentinel)
	}).Route(thttp.RawRoute(http.MethodPost, "/error/raw")).Build()
	for _, test := range []struct {
		name       string
		presenter  thttp.ErrorPresenter
		wantBody   string
		wantStatus int
	}{
		{name: "default", wantBody: "internal server error\n", wantStatus: http.StatusInternalServerError},
		{name: "opt-in", presenter: safeHTTPErrorPresenter, wantStatus: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := thttp.New("", thttp.WithErrorPresenter(test.presenter))
			server.Mount([]action.AnyAction{rawAction})
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/raw", http.NoBody)
			request.Header.Set("X-Request-ID", "req-raw")
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status=%d", response.Code)
			}
			if test.wantBody != "" && response.Body.String() != test.wantBody {
				t.Fatalf("body=%q, want %q", response.Body.String(), test.wantBody)
			}
			if test.presenter != nil && !strings.Contains(response.Body.String(), `"diagnostic"`) {
				t.Fatalf("opt-in raw response lacks diagnostic: %q", response.Body.String())
			}
			if strings.Contains(response.Body.String(), causeSentinel) {
				t.Fatalf("raw response leaked cause: %q", response.Body.String())
			}
		})
	}
}

func TestRawRoutePreservesSafeClientErrorStatusAndEnvelope(t *testing.T) {
	for _, test := range []struct {
		name    string
		kind    xerr.Kind
		status  int
		message string
	}{
		{name: "bad request", kind: xerr.KindBadRequest, status: http.StatusBadRequest, message: "safe raw message"},
		{name: "not found", kind: xerr.KindNotFound, status: http.StatusNotFound, message: "safe raw message"},
	} {
		t.Run(test.name, func(t *testing.T) {
			act := action.New("error.raw.client", func(context.Context, struct{}) (thttp.RawHTTPResponse, error) {
				return thttp.RawHTTPResponse{}, &xerr.AppError{Kind: test.kind, Message: test.message, Cause: errors.New(causeSentinel)}
			}).Route(thttp.RawRoute(http.MethodPost, "/error/raw-client")).Build()
			server := thttp.New("")
			server.Mount([]action.AnyAction{act})
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/raw-client", http.NoBody)
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)
			if response.Code != test.status || !strings.Contains(response.Body.String(), `"message":"`+test.message+`"`) || strings.Contains(response.Body.String(), causeSentinel) {
				t.Fatalf("raw client error status=%d body=%q", response.Code, response.Body.String())
			}
		})
	}
}

func TestRawRouteGenericServerErrorFallbackMatchesStatusText(t *testing.T) {
	for _, test := range []struct {
		name     string
		kind     xerr.Kind
		status   int
		wantBody string
	}{
		{name: "unavailable", kind: xerr.KindUnavailable, status: http.StatusServiceUnavailable, wantBody: "service unavailable\n"},
		{name: "timeout", kind: xerr.KindTimeout, status: http.StatusGatewayTimeout, wantBody: "gateway timeout\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			act := action.New("error.raw.server", func(context.Context, struct{}) (thttp.RawHTTPResponse, error) {
				return thttp.RawHTTPResponse{}, &xerr.AppError{Kind: test.kind, Message: causeSentinel}
			}).Route(thttp.RawRoute(http.MethodPost, "/error/raw-server")).Build()
			server := thttp.New("")
			server.Mount([]action.AnyAction{act})
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/error/raw-server", http.NoBody)
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)

			if response.Code != test.status || response.Body.String() != test.wantBody {
				t.Fatalf("raw error status=%d body=%q, want status=%d body=%q", response.Code, response.Body.String(), test.status, test.wantBody)
			}
			if strings.Contains(response.Body.String(), causeSentinel) {
				t.Fatalf("raw error leaked internal message: %q", response.Body.String())
			}
		})
	}
}

func TestStandaloneAdapterNormalizesMaxBytesErrorTo413(t *testing.T) {
	act := action.New("oversized.adapter", func(context.Context, struct{}) (any, error) {
		return nil, nil
	}).Build()
	handler := thttp.HTTP[struct{}, any](act, thttp.WithMaxBodyBytes(4))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{"x":1}`))
	request.ContentLength = -1
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"message":"request body too large"`) {
		t.Fatalf("adapter oversized body status=%d body=%q", response.Code, response.Body.String())
	}
}

func TestStandaloneHTTPAdapterUsesPresenterAndCorrelationLogging(t *testing.T) {
	act := action.New("error.adapter", func(context.Context, struct{}) (map[string]string, error) {
		return nil, errors.New(causeSentinel)
	}).Build()
	defaultHandler := thttp.HTTP[struct{}, map[string]string](act)
	defaultRequest := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{}`))
	defaultRequest.Header.Set("X-Request-ID", "req-adapter-default")
	defaultResponse := httptest.NewRecorder()
	defaultHandler.ServeHTTP(defaultResponse, defaultRequest)
	const wantDefault = "{\"error\":\"Internal\",\"message\":\"internal server error\",\"request_id\":\"req-adapter-default\"}\n"
	if defaultResponse.Code != http.StatusInternalServerError || defaultResponse.Body.String() != wantDefault {
		t.Fatalf("default adapter status=%d body=%q, want %q", defaultResponse.Code, defaultResponse.Body.String(), wantDefault)
	}

	handler := thttp.HTTPWithErrorPresenter[struct{}, map[string]string](act, safeHTTPErrorPresenter)
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{}`))
	request.Header.Set("X-Request-ID", "req-adapter")
	request.Header.Set("X-Execution-Id", "exec-adapter")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	var body struct {
		Error      string             `json:"error"`
		RequestID  string             `json:"request_id"`
		Diagnostic safeHTTPDiagnostic `json:"diagnostic"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || body.Error != "Internal" || body.RequestID != "req-adapter" || body.Diagnostic.Code != "FLOW-TEST" {
		t.Fatalf("status=%d body=%+v", response.Code, body)
	}
	if strings.Contains(response.Body.String(), causeSentinel) {
		t.Fatalf("adapter response leaked cause: %q", response.Body.String())
	}
}

func TestRecoveryKeepsDefaultContractAndConfiguredPresenter(t *testing.T) {
	var defaultLogs bytes.Buffer
	defaultLogger := slog.New(slog.NewJSONHandler(&defaultLogs, nil))
	defaultHandler := thttp.RequestIdentity(httpmiddleware.Recovery(defaultLogger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(causeSentinel)
	})))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/panic/default", http.NoBody)
	request.Header.Set("X-Request-ID", "req-recovery-default")
	response := httptest.NewRecorder()
	defaultHandler.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"request_id":"req-recovery-default"`) || !strings.Contains(response.Body.String(), `"message":"internal server error"`) || strings.Contains(response.Body.String(), causeSentinel) {
		t.Fatalf("default recovery status=%d body=%q", response.Code, response.Body.String())
	}
	if strings.Contains(defaultLogs.String(), causeSentinel) || !strings.Contains(defaultLogs.String(), `"method":"GET"`) || !strings.Contains(defaultLogs.String(), `"panic_type":"string"`) || !strings.Contains(defaultLogs.String(), `"panic_frames"`) {
		t.Fatalf("recovery logs missing safe structural context or leaked panic: %q", defaultLogs.String())
	}

	var configuredLogs bytes.Buffer
	configuredLogger := slog.New(slog.NewJSONHandler(&configuredLogs, nil))
	server := thttp.New("", thttp.WithErrorPresenter(safeHTTPErrorPresenter)).Use(httpmiddleware.Recovery(configuredLogger))
	server.Mux().HandleFunc("GET /panic/{value}", func(http.ResponseWriter, *http.Request) {
		panic(causeSentinel)
	})
	request = httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/panic/"+pathSentinel, http.NoBody)
	request.Header.Set("X-Request-ID", "req-recovery-configured")
	request.Header.Set("X-Execution-Id", "exec-recovery-configured")
	response = httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	var body struct {
		Error      string             `json:"error"`
		Message    string             `json:"message"`
		RequestID  string             `json:"request_id"`
		Diagnostic safeHTTPDiagnostic `json:"diagnostic"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusInternalServerError || body.Error != "Internal" || body.Message != "internal server error" || body.RequestID != "req-recovery-configured" || body.Diagnostic.Code != "FLOW-TEST" {
		t.Fatalf("configured recovery status=%d body=%+v", response.Code, body)
	}
	if strings.Contains(response.Body.String(), causeSentinel) || strings.Contains(response.Body.String(), pathSentinel) {
		t.Fatalf("configured recovery leaked secret data: %q", response.Body.String())
	}
	if !strings.Contains(configuredLogs.String(), "req-recovery-configured") || !strings.Contains(configuredLogs.String(), "exec-recovery-configured") || !strings.Contains(configuredLogs.String(), `"method":"GET"`) || !strings.Contains(configuredLogs.String(), `"panic_frames"`) || !strings.Contains(configuredLogs.String(), `"diagnostic"`) || !strings.Contains(configuredLogs.String(), "FLOW-TEST") || strings.Contains(configuredLogs.String(), `"route"`) || strings.Contains(configuredLogs.String(), "/panic/{value}") || strings.Contains(configuredLogs.String(), causeSentinel) || strings.Contains(configuredLogs.String(), pathSentinel) {
		t.Fatalf("recovery logs missing correlation or leaking data: %q", configuredLogs.String())
	}
}

func TestRecoveryDoesNotAppendErrorAfterResponseCommit(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	handler := httpmiddleware.Recovery(logger)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/plain")
		writer.WriteHeader(http.StatusOK)
		_, _ = writer.Write([]byte("stream-start"))
		panic(causeSentinel)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/committed", http.NoBody))
	if response.Code != http.StatusOK || response.Body.String() != "stream-start" {
		t.Fatalf("recovery modified committed response: status=%d body=%q", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), `"error"`) || strings.Contains(logs.String(), causeSentinel) {
		t.Fatalf("committed recovery leaked response data or panic: body=%q logs=%q", response.Body.String(), logs.String())
	}
}

func TestInternalHTTPLogsContainSafeStructureButNotErrorsOrRequests(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))

	act := action.New("error.logs", func(context.Context, map[string]any) (any, error) {
		return nil, errors.New(causeSentinel)
	}).Route(thttp.POST("/logs/{value}")).Build()
	server := thttp.New("", thttp.WithLogger(logger))
	server.Mount([]action.AnyAction{act})
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logs/"+pathSentinel, strings.NewReader(`{"value":"`+bodySentinel+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", "req-log-typed")
	request.Header.Set("X-Execution-Id", "exec-log-typed")
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("typed status=%d body=%q", response.Code, response.Body.String())
	}

	streamAction := action.New("error.logs.stream", func(context.Context, map[string]any) (any, error) {
		return nil, errors.New("STREAM_CAUSE_SECRET")
	}).Route(thttp.StreamRoute(http.MethodPost, "/logs/stream")).Build()
	streamServer := thttp.New("", thttp.WithLogger(logger))
	streamServer.Mount([]action.AnyAction{streamAction})
	request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logs/stream", strings.NewReader(`{"value":"`+bodySentinel+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Request-ID", "req-log-stream")
	request.Header.Set("X-Execution-Id", "exec-log-stream")
	response = httptest.NewRecorder()
	streamServer.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"type":"error"`) {
		t.Fatalf("stream status=%d body=%q", response.Code, response.Body.String())
	}

	rawAction := action.New("error.logs.raw", func(context.Context, struct{}) (thttp.RawHTTPResponse, error) {
		return thttp.RawHTTPResponse{}, errors.New("RAW_CAUSE_SECRET")
	}).Route(thttp.RawRoute(http.MethodPost, "/logs/raw")).Build()
	rawServer := thttp.New("", thttp.WithLogger(logger))
	rawServer.Mount([]action.AnyAction{rawAction})
	request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/logs/raw", http.NoBody)
	request.Header.Set("X-Request-ID", "req-log-raw")
	request.Header.Set("X-Execution-Id", "exec-log-raw")
	response = httptest.NewRecorder()
	rawServer.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("raw status=%d body=%q", response.Code, response.Body.String())
	}

	adapterAction := action.New("error.logs.adapter", func(context.Context, struct{}) (any, error) {
		return nil, errors.New("ADAPTER_CAUSE_SECRET")
	}).Build()
	adapter := thttp.HTTP[struct{}, any](adapterAction, thttp.WithAdapterLogger(logger))
	request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(`{}`))
	request.Header.Set("X-Request-ID", "req-log-adapter")
	request.Header.Set("X-Execution-Id", "exec-log-adapter")
	response = httptest.NewRecorder()
	adapter.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("adapter status=%d body=%q", response.Code, response.Body.String())
	}

	output := logs.String()
	for _, expected := range []string{"req-log-typed", "exec-log-typed", "req-log-stream", "exec-log-stream", "req-log-raw", "exec-log-raw", "req-log-adapter", "exec-log-adapter", "Internal", `"action":"error.logs"`, `"action":"error.logs.stream"`, `"method":"POST"`} {
		if !strings.Contains(output, expected) {
			t.Errorf("logs missing %q: %s", expected, output)
		}
	}
	if !strings.Contains(output, `"error_type":"`) {
		t.Errorf("logs missing a structural error type: %s", output)
	}
	if strings.Contains(output, `"route"`) || strings.Contains(output, "/logs/{value}") {
		t.Errorf("logs included request-path data: %s", output)
	}
	for _, forbidden := range []string{causeSentinel, "STREAM_CAUSE_SECRET", "RAW_CAUSE_SECRET", "ADAPTER_CAUSE_SECRET", bodySentinel, pathSentinel} {
		if strings.Contains(output, forbidden) {
			t.Errorf("logs leaked %q: %s", forbidden, output)
		}
	}
}

func TestOversizedBodiesRemainClientErrorsAndSkipPresenter(t *testing.T) {
	for _, mode := range []string{"typed", "stream"} {
		t.Run(mode, func(t *testing.T) {
			var calls int
			presenter := func(context.Context, error, *xerr.AppError) any {
				calls++
				return map[string]string{"code": "should-not-be-presented"}
			}

			var act action.AnyAction
			path := "/oversized/typed"
			if mode == "typed" {
				act = action.New("oversized.typed", func(context.Context, map[string]any) (struct{}, error) {
					return struct{}{}, nil
				}).Route(thttp.POST(path)).Build()
			} else {
				path = "/oversized/stream"
				act = action.New("oversized.stream", func(context.Context, map[string]any) (struct{}, error) {
					return struct{}{}, nil
				}).Route(thttp.StreamRoute(http.MethodPost, path)).Build()
			}
			server := thttp.New("", thttp.WithMaxRequestBodyBytes(4), thttp.WithErrorPresenter(presenter))
			server.Mount([]action.AnyAction{act})

			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(`{"x":1}`))
			request.ContentLength = -1
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.Handler().ServeHTTP(response, request)

			var got struct {
				Error      string          `json:"error"`
				Message    string          `json:"message"`
				Diagnostic json.RawMessage `json:"diagnostic"`
			}
			if mode == "stream" {
				var event struct {
					Error json.RawMessage `json:"error"`
				}
				if err := json.Unmarshal(bytes.TrimSpace(response.Body.Bytes()), &event); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(event.Error, &got); err != nil {
					t.Fatal(err)
				}
			} else if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}

			wantStatus := http.StatusRequestEntityTooLarge
			if mode == "stream" {
				wantStatus = http.StatusOK
			}
			if response.Code != wantStatus || got.Error != string(xerr.KindBadRequest) || got.Message != "request body too large" || len(got.Diagnostic) != 0 {
				t.Fatalf("status=%d body=%q envelope=%+v", response.Code, response.Body.String(), got)
			}
			if calls != 0 {
				t.Fatalf("presenter calls for oversized %s body=%d, want 0", mode, calls)
			}
		})
	}
}
