package transport

import "context"

// ErrorDiagnostic is a transport-neutral projection of safe diagnostic metadata.
// Extractors must return only pre-scrubbed, bounded values and must fail closed
// when the execution context has no active secret scrubber.
type ErrorDiagnostic struct {
	Code       string                   `json:"code"`
	Stage      string                   `json:"stage"`
	Position   *ErrorDiagnosticPosition `json:"position,omitempty"`
	CallFrames []ErrorDiagnosticFrame   `json:"call_frames,omitempty"`
}

// ErrorDiagnosticPosition identifies a module label and source coordinates without
// retaining an absolute path or source text.
type ErrorDiagnosticPosition struct {
	Module string `json:"module"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// ErrorDiagnosticFrame identifies one bounded action call frame.
type ErrorDiagnosticFrame struct {
	Action   string                   `json:"action"`
	Phase    string                   `json:"phase,omitempty"`
	Position *ErrorDiagnosticPosition `json:"position,omitempty"`
}

// DiagnosticExtractor returns a safe diagnostic projection when one is available.
// Implementations must never return raw causes, messages, request data, or secrets.
type DiagnosticExtractor func(ctx context.Context, err error) (ErrorDiagnostic, bool)
