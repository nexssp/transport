package tcli

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nexssp/kernel/xerr"
)

func TestSafeCLIErrorKind(t *testing.T) {
	tests := []struct {
		name string
		kind xerr.Kind
		want string
	}{
		{name: "bad request", kind: xerr.KindBadRequest, want: "BadRequest"},
		{name: "unauthorized", kind: xerr.KindUnauthorized, want: "Unauthorized"},
		{name: "forbidden", kind: xerr.KindForbidden, want: "Forbidden"},
		{name: "not found", kind: xerr.KindNotFound, want: "NotFound"},
		{name: "conflict", kind: xerr.KindConflict, want: "Conflict"},
		{name: "validation", kind: xerr.KindValidation, want: "Validation"},
		{name: "too many requests", kind: xerr.KindTooManyRequests, want: "TooManyRequests"},
		{name: "timeout", kind: xerr.KindTimeout, want: "Timeout"},
		{name: "unavailable", kind: xerr.KindUnavailable, want: "Unavailable"},
		{name: "internal", kind: xerr.KindInternal, want: "Internal"},
		{name: "method not allowed", kind: xerr.KindMethodNotAllowed, want: "MethodNotAllowed"},
		{name: "unsupported media type", kind: xerr.KindUnsupportedMediaType, want: "UnsupportedMediaType"},
		{name: "rate limit", kind: xerr.KindRateLimit, want: "RateLimit"},
		{name: "canceled", kind: xerr.KindCanceled, want: "Canceled"},
		{name: "database", kind: xerr.KindDatabase, want: "Internal"},
		{name: "shutdown", kind: xerr.KindShutdown, want: "Shutdown"},
		{name: "circuit breaker", kind: xerr.KindCircuitBreaker, want: "Internal"},
		{name: "unknown kind", kind: xerr.Kind("unknown"), want: "Internal"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := safeCLIErrorKind(test.kind); got != test.want {
				t.Fatalf("safeCLIErrorKind(%q) = %q, want %q", test.kind, got, test.want)
			}
		})
	}
}

func TestSafeCLITextEscapesTerminalControlsAndBoundsOutput(t *testing.T) {
	input := "bad\x1b[31m\r\nname\u202e"
	got := safeCLIText(input, 64)
	for _, control := range []string{"\x1b", "\r", "\n", "\u202e"} {
		if strings.Contains(got, control) {
			t.Fatalf("safeCLIText() retained control %q in %q", control, got)
		}
	}
	for _, escaped := range []string{`\x1B`, `\r`, `\n`, `\u202E`} {
		if !strings.Contains(got, escaped) {
			t.Errorf("safeCLIText() = %q, want escaped form %q", got, escaped)
		}
	}

	bounded := safeCLIText(strings.Repeat("x", 200), 12)
	if runes := utf8.RuneCountInString(bounded); runes > 12 {
		t.Fatalf("safeCLIText() rendered %d runes, want at most 12: %q", runes, bounded)
	}
	if !strings.HasSuffix(bounded, "…") {
		t.Fatalf("bounded text lacks truncation marker: %q", bounded)
	}
}

func TestQuoteCLIArgumentEscapesControlsAndBoundsOutput(t *testing.T) {
	got := quoteCLIArgument("bad\x1b\nname", 64)
	if strings.ContainsAny(got, "\x1b\r\n") {
		t.Fatalf("quoted CLI argument contains terminal controls: %q", got)
	}
	if !strings.Contains(got, `\x1b`) || !strings.Contains(got, `\n`) {
		t.Fatalf("quoted CLI argument does not show escaped controls: %q", got)
	}
	if got := quoteCLIArgument(strings.Repeat("x", 200), 12); utf8.RuneCountInString(got) > 14 {
		t.Fatalf("quoted CLI argument is not bounded: %q", got)
	}
}

func TestSafeCLIErrorMessagePreservesPublic4xxAndHidesServerDetails(t *testing.T) {
	publicKinds := []xerr.Kind{
		xerr.KindBadRequest, xerr.KindValidation, xerr.KindNotFound, xerr.KindConflict,
		xerr.KindUnauthorized, xerr.KindForbidden, xerr.KindUnsupportedMediaType,
		xerr.KindMethodNotAllowed, xerr.KindRateLimit, xerr.KindTooManyRequests,
	}
	for _, kind := range publicKinds {
		t.Run(string(kind), func(t *testing.T) {
			public := &xerr.AppError{Kind: kind, Message: "missing required field name"}
			if got := safeCLIErrorMessage(public); got != "missing required field name" {
				t.Fatalf("%s message = %q, want actionable public message", kind, got)
			}
		})
	}
	public := &xerr.AppError{Kind: xerr.KindBadRequest, Message: "bad input\x1b[31m"}
	if got := safeCLIErrorMessage(public); strings.Contains(got, "\x1b") || !strings.Contains(got, `\x1B`) {
		t.Fatalf("BadRequest message is not terminal-safe: %q", got)
	}
	if got := safeCLIErrorMessage(&xerr.AppError{Kind: xerr.KindBadRequest}); got != "operation failed" {
		t.Fatalf("empty public message = %q, want generic fallback", got)
	}

	for _, test := range []struct {
		kind xerr.Kind
		want string
	}{
		{kind: xerr.KindInternal, want: "operation failed"},
		{kind: xerr.KindDatabase, want: "operation failed"},
		{kind: xerr.KindTimeout, want: "operation timed out"},
		{kind: xerr.KindUnavailable, want: "service unavailable"},
		{kind: xerr.KindCanceled, want: "operation canceled"},
		{kind: xerr.KindShutdown, want: "service is shutting down"},
	} {
		t.Run(string(test.kind), func(t *testing.T) {
			appErr := &xerr.AppError{Kind: test.kind, Message: "private internal detail"}
			if got := safeCLIErrorMessage(appErr); got != test.want {
				t.Fatalf("message = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSafeValidationFieldsIncludesReasonButNotSubmittedValue(t *testing.T) {
	details := xerr.ValidationDetails{{Field: "email", Validation: "required", Value: "private-value"}}
	got := strings.Join(safeValidationFields(details), ", ")
	if got != "email: required" {
		t.Fatalf("safeValidationFields() = %q, want field and reason only", got)
	}
}

func TestBindCLITargetDynamicRequestShowsSchemaHint(t *testing.T) {
	var request any
	const want = "cli: dynamic request has no CLI schema; declare @schema and set :request-schema=NAME"

	err := bindCLITarget(&request, []string{"untrusted-argument"})
	if err == nil || err.Error() != want {
		t.Fatalf("bindCLITarget() error = %v, want static schema hint %q", err, want)
	}
}
