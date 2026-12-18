package tcli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport"
	"github.com/nexssp/transport/codec"
	"github.com/nexssp/transport/tcli"
)

func TestTransport_OutputFormatting(t *testing.T) {
	t.Parallel()

	t.Run("Outputs plain string directly", func(t *testing.T) {
		stringAct := action.New("test.string", func(_ context.Context, _ struct{}) (string, error) {
			return "Plain Text Result", nil
		}).Route(tcli.Command("str-cmd", "String")).Build()

		var stdout, stderr bytes.Buffer
		cli := tcli.New(tcli.WithArgs("str-cmd"), tcli.WithOutput(&stdout, &stderr))
		cli.Mount([]action.AnyAction{stringAct})

		_, err := cli.Do(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(stdout.String()) != "Plain Text Result" {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("Outputs action.MessageRes unwrapped", func(t *testing.T) {
		msgAct := action.New("test.msg", func(_ context.Context, _ struct{}) (action.MessageRes, error) {
			return action.MessageRes{Message: "Operation Completed Successfully"}, nil
		}).Route(tcli.Command("msg-cmd", "Message")).Build()

		var stdout, stderr bytes.Buffer
		cli := tcli.New(tcli.WithArgs("msg-cmd"), tcli.WithOutput(&stdout, &stderr))
		cli.Mount([]action.AnyAction{msgAct})

		_, err := cli.Do(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(stdout.String()) != "Operation Completed Successfully" {
			t.Fatalf("unexpected stdout: %q", stdout.String())
		}
	})

	t.Run("Outputs struct as formatted JSON with Default/JSON codec", func(t *testing.T) {
		type DataRes struct {
			ID    int    `json:"id"`
			Title string `json:"title"`
		}
		structAct := action.New("test.struct", func(_ context.Context, _ struct{}) (DataRes, error) {
			return DataRes{ID: 101, Title: "Nexss Architect"}, nil
		}).Route(tcli.Command("json-cmd", "JSON Struct")).Build()

		var stdout, stderr bytes.Buffer
		cli := tcli.New(
			tcli.WithArgs("json-cmd"),
			tcli.WithCodec(codec.JSON{}),
			tcli.WithOutput(&stdout, &stderr),
		)
		cli.Mount([]action.AnyAction{structAct})

		_, err := cli.Do(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}

		var parsed DataRes
		if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
			t.Fatalf("failed parsing stdout as JSON: %v\nOutput: %s", err, stdout.String())
		}
		if parsed.ID != 101 || parsed.Title != "Nexss Architect" {
			t.Fatalf("unexpected parsed JSON: %+v", parsed)
		}
	})
}

func TestTransport_ActionExecutionFailure(t *testing.T) {
	t.Parallel()

	const causeSentinel = "MISSING_PARAMETER_CAUSE_SECRET_SENTINEL"
	failingAct := action.New("test.failing", func(_ context.Context, _ struct{}) (string, error) {
		return "", xerr.BadRequest("missing required parameter: name", errors.New(causeSentinel))
	}).Route(tcli.Command("fail", "Failing action")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(
		tcli.WithArgs("fail"),
		tcli.WithOutput(&stdout, &stderr),
	)
	cli.Mount([]action.AnyAction{failingAct})

	_, err := cli.Do(context.Background(), nil)
	if err == nil {
		t.Fatal("expected action failure error, got nil")
	}

	var appErr *xerr.AppError
	if !errors.As(err, &appErr) || appErr.Kind != xerr.KindBadRequest {
		t.Fatalf("expected KindBadRequest error, got: %v", err)
	}
	if !strings.Contains(stderr.String(), "BadRequest: missing required parameter: name") || strings.Contains(stderr.String(), causeSentinel) {
		t.Fatalf("stderr should preserve the public 4xx message but hide its cause, got:\n%s", stderr.String())
	}
}

func TestTransport_UnknownCommandNamesTheRejectedToken(t *testing.T) {
	t.Parallel()

	const command = "deplyo"
	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs(command), tcli.WithOutput(&stdout, &stderr))
	_, err := cli.Do(context.Background(), nil)
	if err == nil || xerr.KindFrom(err) != xerr.KindNotFound {
		t.Fatalf("Do() error = %v, want NotFound", err)
	}
	if !strings.Contains(stderr.String(), `NotFound: unknown command "deplyo"`) || !strings.Contains(err.Error(), `unknown command "deplyo"`) {
		t.Fatalf("unknown command is not actionable: stderr=%q err=%q", stderr.String(), err.Error())
	}
}

func TestTransport_ParserErrorsAreActionableWithoutEchoingValues(t *testing.T) {
	t.Parallel()

	const valueSentinel = "CLI_VALUE_SECRET_SENTINEL"
	type request struct {
		Age int `cli:"age"`
	}
	act := action.New("test.parse", func(context.Context, request) (string, error) {
		return "unused", nil
	}).Route(tcli.Command("create", "Create record")).Build()
	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs("create", "--age", valueSentinel), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{act})
	_, err := cli.Do(context.Background(), nil)
	if err == nil || xerr.KindFrom(err) != xerr.KindBadRequest {
		t.Fatalf("Do() error = %v, want safe BadRequest", err)
	}
	if !strings.Contains(stderr.String(), `invalid value for field "Age": invalid syntax`) {
		t.Fatalf("stderr lacks actionable field hint: %q", stderr.String())
	}
	if strings.Contains(stderr.String(), valueSentinel) || strings.Contains(err.Error(), valueSentinel) {
		t.Fatalf("CLI value was echoed: stderr=%q err=%q", stderr.String(), err.Error())
	}
}

func TestTransport_OptInDiagnosticsAreReadableAndRedacted(t *testing.T) {
	t.Parallel()

	const causeSentinel = "CLI_INTERNAL_CAUSE_SECRET_SENTINEL"
	act := action.New("test.internal", func(context.Context, struct{}) (string, error) {
		return "", xerr.Internal(causeSentinel)
	}).Route(tcli.Command("run", "Run action")).Build()
	var stdout, stderr bytes.Buffer
	cli := tcli.New(
		tcli.WithArgs("run"),
		tcli.WithOutput(&stdout, &stderr),
		tcli.WithDiagnosticExtractor(func(context.Context, error) (transport.ErrorDiagnostic, bool) {
			return transport.ErrorDiagnostic{
				Code:  "FLOW-RUN",
				Stage: "run",
				Position: &transport.ErrorDiagnosticPosition{
					Module: "main.nflow",
					Line:   12,
					Column: 0,
				},
				CallFrames: []transport.ErrorDiagnosticFrame{{Action: "module.step", Phase: "execution failed"}},
			}, true
		}),
	)
	cli.Mount([]action.AnyAction{act})
	if _, err := cli.Do(context.Background(), nil); err == nil {
		t.Fatal("Do() succeeded, want internal failure")
	}
	for _, expected := range []string{"Error: [FLOW-RUN] stage=run (main.nflow:12:0)", "at module.step [execution failed]"} {
		if !strings.Contains(stderr.String(), expected) {
			t.Errorf("stderr=%q, want diagnostic fragment %q", stderr.String(), expected)
		}
	}
	if strings.Contains(stderr.String(), causeSentinel) {
		t.Fatalf("CLI diagnostic leaked internal cause: %q", stderr.String())
	}
}

func TestTransport_SchemaInputErrorsAreActionableAndSafe(t *testing.T) {
	t.Parallel()

	schema := tcli.CLIRequestSchema{
		Name:   "create",
		Fields: []tcli.CLIFieldSpec{{Name: "email", Type: "string", Flags: []string{"email"}, Required: true}},
	}
	for _, test := range []struct {
		name      string
		args      []string
		want      string
		forbidden string
	}{
		{name: "unknown flag", args: []string{"create", "--emial", "FLAG_VALUE_SECRET_SENTINEL"}, want: "BadRequest: unknown flag: -emial", forbidden: "FLAG_VALUE_SECRET_SENTINEL"},
		{name: "missing required field", args: []string{"create"}, want: `BadRequest: missing required field "email"`},
		{name: "unexpected positional", args: []string{"create", "surprise"}, want: `BadRequest: unexpected positional argument "surprise"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			act := action.New("test.schema", func(context.Context, map[string]any) (string, error) {
				return "unused", nil
			}).Route(tcli.Command("create", "Create record"), tcli.CLIInputBinding{Schema: schema}).Build()
			cli := tcli.New(tcli.WithArgs(test.args...), tcli.WithOutput(&stdout, &stderr))
			cli.Mount([]action.AnyAction{act})
			if _, err := cli.Do(context.Background(), nil); err == nil {
				t.Fatal("Do() succeeded, want schema input error")
			}
			if !strings.Contains(stderr.String(), test.want) {
				t.Fatalf("stderr=%q, want actionable message %q", stderr.String(), test.want)
			}
			if test.forbidden != "" && strings.Contains(stderr.String(), test.forbidden) {
				t.Fatalf("stderr echoed untrusted value %q: %q", test.forbidden, stderr.String())
			}
		})
	}
}

func TestTransport_UnknownErrorKindFallsBackWithoutMessage(t *testing.T) {
	t.Parallel()

	const kindSentinel = "CLI_ERROR_KIND_SECRET_SENTINEL"
	const messageSentinel = "CLI_ERROR_MESSAGE_SECRET_SENTINEL"
	failingAct := action.New("test.unknown_error_kind", func(context.Context, struct{}) (string, error) {
		return "", &xerr.AppError{Kind: xerr.Kind(kindSentinel), Message: messageSentinel}
	}).Route(tcli.Command("fail", "Failing action")).Build()
	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs("fail"), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{failingAct})
	if _, err := cli.Do(context.Background(), nil); err == nil {
		t.Fatal("Do() succeeded, want error")
	}
	if !strings.Contains(stderr.String(), "Internal: operation failed") || strings.Contains(stderr.String(), kindSentinel) || strings.Contains(stderr.String(), messageSentinel) {
		t.Fatalf("stderr did not use a safe fallback: %q", stderr.String())
	}
}

func TestTransport_DuplicateCommandBindingsAreRejected(t *testing.T) {
	first := action.New("module_a.pipeline.pack", func(_ context.Context, _ struct{}) (string, error) {
		return "first", nil
	}).Route(tcli.Command("pack", "First package command")).Build()
	second := action.New("module_b.pipeline.pack", func(_ context.Context, _ struct{}) (string, error) {
		return "second", nil
	}).Route(tcli.Command("pack", "Second package command")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs("pack"), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{first, second})

	_, err := cli.Do(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), `CLI command "pack" is bound to multiple actions`) {
		t.Fatalf("Do() error = %v, want duplicate-command conflict", err)
	}
	if kind := xerr.KindFrom(err); kind != xerr.KindConflict {
		t.Fatalf("KindFrom(error) = %v, want %v", kind, xerr.KindConflict)
	}
	if strings.Contains(err.Error(), "module_a.pipeline.pack") || strings.Contains(err.Error(), "module_b.pipeline.pack") || strings.Contains(stderr.String(), "module_a.pipeline.pack") || strings.Contains(stderr.String(), "module_b.pipeline.pack") {
		t.Fatalf("conflict error exposed internal action names: err=%v stderr=%q", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), `Conflict: CLI command "pack" is bound to multiple actions`) {
		t.Fatalf("stderr lacks an actionable safe conflict message: %q", stderr.String())
	}
}

func TestTransport_DuplicateCommandBindingsAreReportedBeforeHelp(t *testing.T) {
	first := action.New("same.action", func(_ context.Context, _ struct{}) (string, error) {
		return "first", nil
	}).Route(tcli.Command("pack", "First package command")).Build()
	second := action.New("same.action", func(_ context.Context, _ struct{}) (string, error) {
		return "second", nil
	}).Route(tcli.Command("pack", "Second package command")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs(), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{first, second})

	_, err := cli.Do(context.Background(), nil)
	if err == nil || xerr.KindFrom(err) != xerr.KindConflict {
		t.Fatalf("Do() error = %v, want duplicate-command conflict", err)
	}
	if !strings.Contains(stderr.String(), `Conflict: CLI command "pack" is bound to multiple actions`) {
		t.Fatalf("stderr = %q, want safe conflict classification", stderr.String())
	}
	if strings.Contains(stderr.String(), "module_a.pipeline.pack") || strings.Contains(stderr.String(), "module_b.pipeline.pack") {
		t.Fatalf("stderr leaked action names: %q", stderr.String())
	}
	if strings.Contains(stderr.String(), "Available Commands:") {
		t.Fatalf("duplicate commands should fail before help is rendered: %q", stderr.String())
	}
}

func TestTransport_NilSafetyAndEmptyArgs(t *testing.T) {
	t.Parallel()

	cli := tcli.New(nil, tcli.WithCodec(nil))
	if cli == nil {
		t.Fatal("expected non-nil transport instance")
	}

	var stdout, stderr bytes.Buffer
	cli = tcli.New(tcli.WithArgs(), tcli.WithOutput(&stdout, &stderr))
	res, err := cli.Do(context.Background(), nil)
	if err != nil || res != nil {
		t.Fatalf("expected nil result and error on empty args, got res=%v, err=%v", res, err)
	}
	if !strings.Contains(stderr.String(), "Available Commands:") {
		t.Fatalf("expected Available Commands in stderr:\n%s", stderr.String())
	}

	if cli.String() != "cli" {
		t.Fatalf("expected String() 'cli', got %q", cli.String())
	}
}
