package middleware

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type interimResponseWriter struct {
	header   http.Header
	statuses []int
	body     bytes.Buffer
}

func newInterimResponseWriter() *interimResponseWriter {
	return &interimResponseWriter{header: make(http.Header)}
}

func (writer *interimResponseWriter) Header() http.Header { return writer.header }

func (writer *interimResponseWriter) WriteHeader(status int) {
	writer.statuses = append(writer.statuses, status)
}

func (writer *interimResponseWriter) Write(body []byte) (int, error) {
	return writer.body.Write(body)
}

func TestRecoveryWritesFinalErrorAfterInformationalResponse(t *testing.T) {
	const panicSentinel = "RECOVERY_PANIC_SECRET_SENTINEL"
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	handler := Recovery(logger)(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusEarlyHints)
		panic(panicSentinel)
	}))

	response := newInterimResponseWriter()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	if len(response.statuses) != 2 || response.statuses[0] != http.StatusEarlyHints || response.statuses[1] != http.StatusInternalServerError {
		t.Fatalf("response statuses=%v, want [103 500]", response.statuses)
	}
	if !strings.Contains(response.body.String(), `"message":"internal server error"`) || strings.Contains(response.body.String(), panicSentinel) || strings.Contains(logs.String(), panicSentinel) {
		t.Fatalf("recovery response/logs were unsafe or incomplete: body=%q logs=%q", response.body.String(), logs.String())
	}
}
