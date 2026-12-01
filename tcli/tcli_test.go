package tcli_test

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nexssp/kernel/action"

	"github.com/nexssp/transport/tcli"
)

type PackReq struct {
	Profile string   `cli:"profile,p"`
	Compact bool     `cli:"compact,c"`
	Files   []string `cli:",positional"`
}

type PackRes struct {
	Status string   `json:"status"`
	Files  []string `json:"files"`
}

func TestTCLI_CommandRoutingAndFlagBinding(t *testing.T) {
	t.Parallel()

	packAct := action.New("srcpack.pack", func(_ context.Context, req PackReq) (PackRes, error) {
		return PackRes{
			Status: "packed:" + req.Profile,
			Files:  req.Files,
		}, nil
	}).Route(tcli.Command("pack", "Package code").WithAliases("p")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(
		tcli.WithArgs("pack", "-c", "--profile=arch", "main.go", "config.go"),
		tcli.WithOutput(&stdout, &stderr),
	)

	cli.Mount([]action.AnyAction{packAct})

	_, err := cli.Do(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	out := stdout.String()
	if !strings.Contains(out, `"status": "packed:arch"`) {
		t.Fatalf("unexpected status:\n%s", out)
	}
	if !strings.Contains(out, `"main.go"`) || !strings.Contains(out, `"config.go"`) {
		t.Fatalf("positional files were not captured:\n%s", out)
	}
}

func TestTCLI_RootRoutePreservesFlagsAndPositionals(t *testing.T) {
	t.Parallel()

	type RepoPeekRequest struct {
		View1 bool     `cli:"view1"`
		File  string   `cli:"f,file"`
		Repos []string `cli:",positional"`
	}
	var captured RepoPeekRequest
	var invocation tcli.CLIInvocation
	root := action.New("repopeek.root", func(ctx context.Context, req RepoPeekRequest) (string, error) {
		captured = req
		invocation, _ = tcli.InvocationFromContext(ctx)
		return "ok", nil
	}).Route(tcli.RootCommand("Inspect repositories")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(
		tcli.WithArgs("--view1", "-f", "repos.txt", "github.com/nexssp/repo", "owner/other"),
		tcli.WithOutput(&stdout, &stderr),
		tcli.WithExecutable("repopeek"),
	)
	cli.Mount([]action.AnyAction{root})

	if _, err := cli.Do(context.Background(), nil); err != nil {
		t.Fatalf("Do() error = %v; stderr: %s", err, stderr.String())
	}
	if !captured.View1 || captured.File != "repos.txt" {
		t.Fatalf("captured flags = %+v, want view1 and file", captured)
	}
	wantInvocationArgs := []string{"--view1", "-f", "repos.txt", "github.com/nexssp/repo", "owner/other"}
	if invocation.Command != "" || !reflect.DeepEqual(invocation.Args, wantInvocationArgs) {
		t.Fatalf("invocation = %+v, want default route and complete bound args", invocation)
	}
	wantRepos := []string{"github.com/nexssp/repo", "owner/other"}
	if len(captured.Repos) != len(wantRepos) || captured.Repos[0] != wantRepos[0] || captured.Repos[1] != wantRepos[1] {
		t.Fatalf("captured repos = %#v, want %#v", captured.Repos, wantRepos)
	}
	if got := strings.TrimSpace(stdout.String()); got != "ok" {
		t.Fatalf("stdout = %q, want %q", got, "ok")
	}
}

func TestTCLI_InvocationContextRecordsAliasAndBoundArgs(t *testing.T) {
	t.Parallel()

	var invocation tcli.CLIInvocation
	type PackArgs struct {
		Quiet bool `cli:"quiet"`
	}
	pack := action.New("srcpack.pack", func(ctx context.Context, _ PackArgs) (string, error) {
		invocation, _ = tcli.InvocationFromContext(ctx)
		return "packed", nil
	}).Route(tcli.Command("pack", "Package code").WithAliases("p")).Route(tcli.RootCommand("Selector-first pack input")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs("p", "--quiet"), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{pack})
	if _, err := cli.Do(context.Background(), nil); err != nil {
		t.Fatalf("Do() error = %v; stderr: %s", err, stderr.String())
	}
	if invocation.Command != "p" || invocation.Route != "pack" || !reflect.DeepEqual(invocation.Args, []string{"--quiet"}) {
		t.Fatalf("invocation = %+v, want alias p, canonical route pack, and its remaining args", invocation)
	}

	invocation = tcli.CLIInvocation{}
	cli = tcli.New(tcli.WithArgs("--quiet"), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{pack})
	if _, err := cli.Do(context.Background(), nil); err != nil {
		t.Fatalf("default-route Do() error = %v; stderr: %s", err, stderr.String())
	}
	if invocation.Command != "" || invocation.Route != "pack" || !reflect.DeepEqual(invocation.Args, []string{"--quiet"}) {
		t.Fatalf("default-route invocation = %+v, want canonical route pack and all bound args", invocation)
	}
}

func TestTCLI_BareHelpUsesDeclaredHelpAlias(t *testing.T) {
	t.Parallel()

	help := action.New("app.usage", func(context.Context, struct{}) (string, error) {
		return "full reference", nil
	}).Route(tcli.Command("usage", "Show full reference").WithAliases("help")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs("help"), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{help})
	if _, err := cli.Do(context.Background(), nil); err != nil {
		t.Fatalf("Do() error = %v; stderr: %s", err, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "full reference" {
		t.Fatalf("stdout = %q, want the command-owned help reference", got)
	}
}

func TestTCLI_NamedCommandTakesPrecedenceOverRootRoute(t *testing.T) {
	t.Parallel()

	root := action.New("app.root", func(context.Context, struct{}) (string, error) {
		return "root", nil
	}).Route(tcli.RootCommand("Default route")).Build()
	named := action.New("app.named", func(context.Context, struct{}) (string, error) {
		return "named", nil
	}).Route(tcli.Command("run", "Run command")).Build()

	var stdout, stderr bytes.Buffer
	cli := tcli.New(tcli.WithArgs("run"), tcli.WithOutput(&stdout, &stderr))
	cli.Mount([]action.AnyAction{root, named})
	if _, err := cli.Do(context.Background(), nil); err != nil {
		t.Fatalf("Do() error = %v; stderr: %s", err, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "named" {
		t.Fatalf("stdout = %q, want named command result", got)
	}
}

func TestTCLI_NilOptionSafety(t *testing.T) {
	t.Parallel()

	// Should not panic when nil option is passed.
	cli := tcli.New(nil)
	if cli == nil {
		t.Fatal("expected non-nil cli instance")
	}
}
