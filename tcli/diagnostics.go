package tcli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport"
)

const (
	maxCLIArgumentRunes       = 96
	maxCLIMessageRunes        = 1024
	maxCLIValidationDetails   = 8
	maxCLIValidationTextRunes = 160
)

type cliDiagnosticError struct {
	message string
	cause   *xerr.AppError
}

func (err *cliDiagnosticError) Error() string { return err.message }

func (err *cliDiagnosticError) Unwrap() error { return err.cause }

func newCLIInputError(kind xerr.Kind, message string) error {
	message = safeCLIText(message, maxCLIMessageRunes)
	return &cliDiagnosticError{
		message: message,
		cause:   &xerr.AppError{Kind: kind, Message: message},
	}
}

func unknownCLICommandError(command string) error {
	return newCLIInputError(xerr.KindNotFound, "unknown command "+quoteCLIArgument(command, maxCLIArgumentRunes))
}

func cliCommandConflictError(command string) error {
	message := "CLI command " + quoteCLIArgument(command, maxCLIArgumentRunes) + " is bound to multiple actions"
	return newCLIInputError(xerr.KindConflict, message)
}

func quoteCLIArgument(value string, maxRunes int) string {
	if maxRunes < 1 {
		return `""`
	}
	var bounded strings.Builder
	bounded.Grow(min(len(value), maxRunes))
	runeCount := 0
	truncated := false
	for _, char := range value {
		if runeCount >= maxRunes-1 {
			truncated = true
			break
		}
		bounded.WriteRune(char)
		runeCount++
	}
	if truncated {
		bounded.WriteRune('…')
	}
	return strconv.Quote(bounded.String())
}

// safeCLIText escapes terminal-control and bidirectional-format characters and
// bounds the rendered text to one line. It preserves ordinary user-facing text.
func safeCLIText(value string, maxRunes int) string {
	if maxRunes < 1 {
		return ""
	}
	contentLimit := maxRunes - 1 // reserve one rune for a truncation marker
	var output strings.Builder
	output.Grow(min(len(value), maxRunes))
	renderedRunes := 0
	truncated := false
	for _, char := range value {
		text := string(char)
		if unsafeCLICharacter(char) {
			text = escapeCLICharacter(char)
		}
		textRunes := utf8.RuneCountInString(text)
		if renderedRunes+textRunes > contentLimit {
			truncated = true
			break
		}
		output.WriteString(text)
		renderedRunes += textRunes
	}
	if truncated {
		output.WriteRune('…')
	}
	return output.String()
}

func unsafeCLICharacter(char rune) bool {
	return unicode.IsControl(char) || char == '\u2028' || char == '\u2029' ||
		char >= '\u202a' && char <= '\u202e' || char >= '\u2066' && char <= '\u2069'
}

func escapeCLICharacter(char rune) string {
	switch char {
	case '\n':
		return `\n`
	case '\r':
		return `\r`
	case '\t':
		return `\t`
	}
	switch {
	case char <= 0xff:
		return fmt.Sprintf(`\x%02X`, char)
	case char <= 0xffff:
		return fmt.Sprintf(`\u%04X`, char)
	default:
		return fmt.Sprintf(`\U%08X`, char)
	}
}

func safeCLIIdentifier(value, fallback string) string {
	if value == "" || len(value) > 64 {
		return fallback
	}
	for _, char := range value {
		if char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' {
			continue
		}
		if strings.ContainsRune("._-<>#[]", char) {
			continue
		}
		return fallback
	}
	return value
}

func (t *Transport) writeError(ctx context.Context, err error) {
	if err == nil {
		fmt.Fprintln(t.stderr, "Error: operation failed")
		return
	}
	var cliErr *cliDiagnosticError
	if errors.As(err, &cliErr) && cliErr != nil {
		kind := xerr.KindInternal
		if cliErr.cause != nil {
			kind = cliErr.cause.Kind
		}
		fmt.Fprintf(t.stderr, "Error: %s: %s\n", safeCLIErrorKind(kind), safeCLIText(cliErr.message, maxCLIMessageRunes))
		return
	}

	appErr := xerr.From(err)
	if appErr != nil && appErr.Kind == xerr.KindValidation {
		if fields := safeValidationFields(appErr.ValidationDetails); len(fields) > 0 {
			message := "invalid field(s): " + strings.Join(fields, ", ")
			fmt.Fprintf(t.stderr, "Error: Validation: %s\n", safeCLIText(message, maxCLIMessageRunes))
			return
		}
	}

	if appErr != nil && appErr.Kind == xerr.KindInternal && t.diagnosticExtractor != nil && ctx != nil {
		if diagnostic, ok := t.diagnosticExtractor(ctx, err); ok {
			if message := formatCLIDiagnostic(diagnostic); message != "" {
				fmt.Fprintf(t.stderr, "Error: %s\n", message)
				return
			}
		}
	}

	kind := xerr.KindInternal
	if appErr != nil {
		kind = appErr.Kind
	}
	fmt.Fprintf(t.stderr, "Error: %s: %s\n", safeCLIErrorKind(kind), safeCLIErrorMessage(appErr))
}

func safeCLIErrorMessage(appErr *xerr.AppError) string {
	if appErr == nil {
		return "operation failed"
	}
	switch appErr.Kind {
	case xerr.KindBadRequest, xerr.KindValidation, xerr.KindNotFound, xerr.KindConflict,
		xerr.KindUnauthorized, xerr.KindForbidden, xerr.KindUnsupportedMediaType,
		xerr.KindMethodNotAllowed, xerr.KindRateLimit, xerr.KindTooManyRequests:
		if message := appErr.Public("").Message; message != "" {
			return safeCLIText(message, maxCLIMessageRunes)
		}
	case xerr.KindTimeout:
		return "operation timed out"
	case xerr.KindUnavailable:
		return "service unavailable"
	case xerr.KindCanceled:
		return "operation canceled"
	case xerr.KindShutdown:
		return "service is shutting down"
	case xerr.KindInternal, xerr.KindDatabase, xerr.KindCircuitBreaker:
		return "operation failed"
	}
	return "operation failed"
}

func safeCLIErrorKind(kind xerr.Kind) string {
	switch kind {
	case xerr.KindBadRequest, xerr.KindValidation, xerr.KindNotFound, xerr.KindConflict,
		xerr.KindUnauthorized, xerr.KindForbidden, xerr.KindUnsupportedMediaType,
		xerr.KindMethodNotAllowed, xerr.KindRateLimit, xerr.KindTooManyRequests,
		xerr.KindTimeout, xerr.KindUnavailable, xerr.KindCanceled, xerr.KindShutdown:
		return string(kind)
	case xerr.KindInternal, xerr.KindDatabase, xerr.KindCircuitBreaker:
		return string(xerr.KindInternal)
	default:
		return string(xerr.KindInternal)
	}
}

func safeValidationFields(details xerr.ValidationDetails) []string {
	fields := make([]string, 0, min(len(details), maxCLIValidationDetails))
	seen := make(map[string]struct{}, min(len(details), maxCLIValidationDetails))
	for index, detail := range details {
		if index >= maxCLIValidationDetails {
			fields = append(fields, "…")
			break
		}
		field := safeCLIText(detail.Field, maxCLIArgumentRunes)
		if field == "" {
			field = "field"
		}
		reason := safeCLIText(detail.Validation, maxCLIValidationTextRunes)
		label := field
		if reason != "" {
			label += ": " + reason
		}
		if _, exists := seen[label]; exists {
			continue
		}
		seen[label] = struct{}{}
		fields = append(fields, label)
	}
	return fields
}

func formatCLIDiagnostic(diagnostic transport.ErrorDiagnostic) string {
	code := safeCLIIdentifier(diagnostic.Code, "Internal")
	var output strings.Builder
	output.WriteByte('[')
	output.WriteString(code)
	output.WriteByte(']')
	if stage := safeCLIIdentifier(diagnostic.Stage, ""); stage != "" {
		output.WriteString(" stage=")
		output.WriteString(stage)
	}
	if position := formatCLIPosition(diagnostic.Position); position != "" {
		output.WriteString(" (")
		output.WriteString(position)
		output.WriteByte(')')
	}
	limit := min(len(diagnostic.CallFrames), 8)
	for _, frame := range diagnostic.CallFrames[:limit] {
		action := safeCLIIdentifier(frame.Action, "")
		if action == "" {
			continue
		}
		output.WriteString("\n  at ")
		output.WriteString(action)
		if phase := safeCLIPhase(frame.Phase); phase != "" {
			output.WriteString(" [")
			output.WriteString(phase)
			output.WriteByte(']')
		}
		if position := formatCLIPosition(frame.Position); position != "" {
			output.WriteString(" (")
			output.WriteString(position)
			output.WriteByte(')')
		}
	}
	return output.String()
}

func safeCLIPhase(value string) string {
	switch value {
	case "execution failed", "before-hook failed", "configuration", "other":
		return value
	default:
		return ""
	}
}

func formatCLIPosition(position *transport.ErrorDiagnosticPosition) string {
	if position == nil {
		return ""
	}
	module := safeCLIIdentifier(position.Module, "")
	if module == "" {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", module, max(position.Line, 0), max(position.Column, 0))
}
