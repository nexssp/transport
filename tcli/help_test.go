package tcli_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/nexssp/kernel/action"

	"github.com/nexssp/transport/tcli"
)

type HelpSampleReq struct {
	Name    string   `cli:"n,name" usage:"User full name"`
	Force   bool     `cli:"f,force" usage:"Force overwrite without confirmation"`
	Verbose bool     `cli:"v,verbose" usage:"Enable verbose output"`
	Tags    []string `cli:"diff,check,dry-run" usage:"Dry run mode"`
	Files   []string `cli:",positional"`
}

func TestHelp_RoutingAndFlagDiscovery(t *testing.T) {
	t.Parallel()

	testAct := action.New("user.create", func(_ context.Context, _ HelpSampleReq) (string, error) {
		return "ok", nil
	}).
		Description("Create a new user account").
		Route(
			tcli.Command("create", "Create a new user account").
				WithAliases("c", "new").
				WithExamples(
					"mytool create --name Alice --force",
					"mytool create -n Bob -f",
				),
		).
		Build()

	t.Run("Subcommand Help dynamic binary name and all aliases", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cli := tcli.New(
			tcli.WithArgs("create", "--help"),
			tcli.WithExecutable("mytool"),
			tcli.WithOutput(&stdout, &stderr),
		)
		cli.Mount([]action.AnyAction{testAct})

		_, err := cli.Do(context.Background(), nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}

		out := stderr.String()
		if !strings.Contains(out, "Usage:\n  mytool create [flags] [files...]") {
			t.Errorf("expected positional args in usage, got:\n%s", out)
		}
		if !strings.Contains(out, "-n, --name <string>") || !strings.Contains(out, "User full name") {
			t.Errorf("missing reflected flags in help output:\n%s", out)
		}
		if !strings.Contains(out, "--diff, --check, --dry-run <paths...>") {
			t.Errorf("missing multi-alias flag rendering:\n%s", out)
		}
	})

	t.Run("Help with unknown topic returns error", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cli := tcli.New(
			tcli.WithArgs("help", "unknown-topic"),
			tcli.WithOutput(&stdout, &stderr),
		)
		cli.Mount([]action.AnyAction{testAct})

		_, err := cli.Do(context.Background(), nil)
		if err == nil {
			t.Fatal("expected error for unknown help topic")
		}
		if !strings.Contains(stderr.String(), `NotFound: unknown command "unknown-topic"`) {
			t.Fatalf("expected actionable unknown-topic error, got:\n%s", stderr.String())
		}
	})

	t.Run("Unknown root command returns safe error", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cli := tcli.New(
			tcli.WithArgs("unknown-topic"),
			tcli.WithOutput(&stdout, &stderr),
		)
		cli.Mount([]action.AnyAction{testAct})

		_, err := cli.Do(context.Background(), nil)
		if err == nil {
			t.Fatal("expected error for unknown root command")
		}
		if !strings.Contains(stderr.String(), `NotFound: unknown command "unknown-topic"`) {
			t.Fatalf("expected actionable unknown-command error, got:\n%s", stderr.String())
		}
	})

	t.Run("Unknown command escapes controls and bounds long tokens", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		command := "bad\x1b[31m\n" + strings.Repeat("x", 400)
		cli := tcli.New(tcli.WithArgs(command), tcli.WithOutput(&stdout, &stderr))
		_, err := cli.Do(context.Background(), nil)
		if err == nil {
			t.Fatal("expected error for unknown root command")
		}
		firstLine, _, _ := strings.Cut(stderr.String(), "\n")
		if strings.ContainsAny(firstLine, "\x1b\r") || len(firstLine) > 500 {
			t.Fatalf("unknown command line is unsafe or unbounded: %q", firstLine)
		}
		if !strings.Contains(firstLine, `\x1b`) || !strings.Contains(firstLine, `\n`) || !strings.Contains(firstLine, "…") {
			t.Fatalf("unknown command line lacks visible escapes/truncation: %q", firstLine)
		}
	})
}

func TestHelp_DefaultRouteKeepsCommandInventory(t *testing.T) {
	t.Parallel()

	root := action.New("root.run", func(_ context.Context, _ map[string]any) (string, error) {
		return "ok", nil
	}).Route(tcli.RootCommand("Run the default target")).Build()
	command := action.New("deploy", func(_ context.Context, _ map[string]any) (string, error) {
		return "ok", nil
	}).Route(tcli.Command("deploy", "Deploy the application")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(
		tcli.WithExecutable("tool"),
		tcli.WithOutput(&stdout, &stderr),
	)
	cli.Mount([]action.AnyAction{root, command})
	cli.PrintHelp()

	output := stderr.String()
	if !strings.Contains(output, "Command: tool") || !strings.Contains(output, "Usage:\n  tool [flags]") {
		t.Fatalf("root usage missing from help output:\n%s", output)
	}
	sections := strings.SplitN(output, "Available Commands:\n", 2)
	if len(sections) != 2 {
		t.Fatalf("named command inventory missing from help output:\n%s", output)
	}
	if !strings.Contains(sections[1], "deploy") || !strings.Contains(sections[1], "Deploy the application") {
		t.Fatalf("named command missing from inventory:\n%s", sections[1])
	}
	if strings.Contains(sections[1], "Run the default target") {
		t.Fatalf("default route was duplicated as a command row:\n%s", sections[1])
	}
}
