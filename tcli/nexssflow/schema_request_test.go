package nexssflow

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexssp/flow/compiler"
	flowinclude "github.com/nexssp/flow/extensions/include"
	"github.com/nexssp/flow/extensions/pipeline"
	"github.com/nexssp/flow/extensions/runtime"
	flowschema "github.com/nexssp/flow/extensions/schema"
	"github.com/nexssp/flow/runner"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport/tcli"
)

// ─────────────────────────────────────────────────────────────────────
// Fixtures
// ─────────────────────────────────────────────────────────────────────

type schemaCLIRequest struct {
	Target   string   `json:"target"`
	Ext      string   `json:"ext"`
	NoTests  bool     `json:"no_tests"`
	Targets  []string `json:"targets"`
	Tests    bool     `json:"tests"`
	MaxLines int      `json:"max_lines"`
	View1    bool     `json:"view1"`
	T1       bool     `json:"t1"`
	T2       bool     `json:"t2"`
	T3       bool     `json:"t3"`
	File     string   `json:"file"`
	Repos    []string `json:"repos"`
}

const pipelineWithSchemaCLI = `
@schema PackConfig struct {
  Targets []string ` + "`json:\"targets\" cli:\"target,targets,t\" usage:\"source paths to include\" validate:\"required\"`" + `
  Tests bool ` + "`json:\"tests\" cli:\"tests\" usage:\"include tests\"`" + `
  MaxLines int ` + "`json:\"max_lines\" cli:\"max-lines,L\" usage:\"maximum source lines\"`" + `
}

@pipeline pack:cli="pack:Package source context"
  :request-schema=PackConfig
  probe.capture
@end

tcli.listen
`

const schemaWithoutCLITags = `
@schema NoCLI struct {
  Name string ` + "`json:\"name\"`" + `
}

@pipeline pack:cli="pack:No CLI schema"
  :request-schema=NoCLI
  probe.capture
@end

tcli.listen
`

const schemaUnknownReference = `
@pipeline pack:cli="pack:Unknown schema"
  :request-schema=DoesNotExist
  probe.capture
@end

tcli.listen
`

const schemaAliasCollision = `
@schema Colliding struct {
  A string ` + "`json:\"a\" cli:\"shared\"`" + `
  B string ` + "`json:\"b\" cli:\"shared\"`" + `
}

@pipeline pack:cli="pack:Collision"
  :request-schema=Colliding
  probe.capture
@end

tcli.listen
`

const schemaWithPositional = `
@schema WithPositional struct {
  Files []string ` + "`json:\"files\" cli:\",positional\"`" + `
  Ext   string   ` + "`json:\"ext\" cli:\"ext\"`" + `
}

@pipeline collect:cli="collect:Collect files"
  :request-schema=WithPositional
  probe.capture
@end

tcli.listen
`

const pipelineWithRootSchemaCLI = `
@schema RepoPeekConfig struct {
  View1 bool ` + "`json:\"view1\" cli:\"view1\" usage:\"show repository metadata\"`" + `
  T1 bool ` + "`json:\"t1\" cli:\"t1\" usage:\"plain rows\"`" + `
  T2 bool ` + "`json:\"t2\" cli:\"t2\" usage:\"subtle zebra rows\"`" + `
  T3 bool ` + "`json:\"t3\" cli:\"t3\" usage:\"strong zebra rows\"`" + `
  File string ` + "`json:\"file\" cli:\"f,file\" usage:\"read repositories from a list file\"`" + `
  Repos []string ` + "`json:\"repos\" cli:\",positional\" usage:\"repositories to inspect\"`" + `
}

@pipeline inspect:cli-root="Inspect GitHub repositories"
  :request-schema=RepoPeekConfig
  probe.capture
@end

tcli.listen
`

// ─────────────────────────────────────────────────────────────────────
// Test harness
// ─────────────────────────────────────────────────────────────────────

type schemaRunResult struct {
	captured schemaCLIRequest
	stdout   string
	stderr   string
	err      error
}

func runSchemaFlow(t *testing.T, source string, args ...string) schemaRunResult {
	return runSchemaFlowAt(t, source, "schema_cli_test.nflow", args...)
}

func runSchemaFlowAt(t *testing.T, source, name string, args ...string) schemaRunResult {
	t.Helper()

	var captured schemaCLIRequest
	probeAction := action.New("probe.capture", func(_ context.Context, req schemaCLIRequest) (schemaCLIRequest, error) {
		captured = req
		return req, nil
	}).Build()
	probeBundle := compiler.Bundle{
		ID: "schema-cli-test-probe",
		Libraries: []action.Library{{
			Name:    "schema-cli-test-probe",
			Actions: []action.AnyAction{probeAction},
		}},
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	tr := tcli.New(
		tcli.WithArgs(args...),
		tcli.WithOutput(&stdoutBuf, &stderrBuf),
		tcli.WithExecutable("srcpack"),
	)
	bundle := Bundle(nil)
	bundle.Libraries[0] = action.Library{
		Name:    "transport.tcli",
		Actions: []action.AnyAction{listenTriggerAction(tr)},
	}

	cfg, cfgErr := runner.BuildConfig([]compiler.Bundle{
		runtime.Bundle(nil),
		pipeline.Bundle(nil),
		flowinclude.Bundle(nil),
		flowschema.Bundle(nil),
		bundle,
		probeBundle,
	})
	if cfgErr != nil {
		return schemaRunResult{
			stdout: stdoutBuf.String(),
			stderr: stderrBuf.String(),
			err:    cfgErr,
		}
	}
	_, runErr := runner.Execute(context.Background(), cfg, source, name, nil)
	return schemaRunResult{
		captured: captured,
		stdout:   stdoutBuf.String(),
		stderr:   stderrBuf.String(),
		err:      runErr,
	}
}

func preprocessSchemaMetadata(t *testing.T, source, name string) map[string]any {
	t.Helper()

	directives := compiler.NewDirectiveTable(flowinclude.Directive, pipeline.Directive, flowschema.Directive)
	_, meta, err := compiler.Preprocess(context.Background(), directives, source, name)
	if err != nil {
		t.Fatalf("Preprocess() error = %v", err)
	}
	return meta
}

func TestSchemaCLI_IncludedModulesProvidePipelineAndSchemaMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "modules"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "schemas"), 0o700); err != nil {
		t.Fatal(err)
	}

	schemaSource := `@schema IncludedConfig struct {
  Targets []string ` + "`json:\"targets\" cli:\"target,targets,t\" usage:\"included source paths\" validate:\"required\"`" + `
  Tests bool ` + "`json:\"tests\" cli:\"tests\"`" + `
  MaxLines int ` + "`json:\"max_lines\" cli:\"max-lines,L\"`" + `
}
@pipeline pack:cli="pack:Included package command"
  :request-schema=IncludedConfig
  probe.capture
@end
`
	if err := os.WriteFile(filepath.Join(dir, "schemas", "config.nflow"), []byte(schemaSource), 0o600); err != nil {
		t.Fatal(err)
	}
	moduleSource := `@include ../schemas/config.nflow AS command
`
	if err := os.WriteFile(filepath.Join(dir, "modules", "pack.nflow"), []byte(moduleSource), 0o600); err != nil {
		t.Fatal(err)
	}
	rootSource := `@include ./modules/pack.nflow AS command_module
tcli.listen
`

	got := runSchemaFlowAt(t, rootSource, filepath.Join(dir, "root.nflow"), "pack", "--target", "./included", "--tests", "--max-lines", "18")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"./included"})
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
	if got.captured.MaxLines != 18 {
		t.Errorf("MaxLines = %d, want 18", got.captured.MaxLines)
	}
}

func TestRequestSchemasFromMeta_QualifiesRootAndNestedPipelineNames(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "modules"), 0o700); err != nil {
		t.Fatal(err)
	}

	leafSource := `@schema NestedConfig struct {
  Name string ` + "`json:\"name\" cli:\"name\"`" + `
}
@pipeline pack:cli="nested-pack"
  :request-schema=NestedConfig
  noop
@end
`
	if err := os.WriteFile(filepath.Join(dir, "modules", "leaf.nflow"), []byte(leafSource), 0o600); err != nil {
		t.Fatal(err)
	}
	moduleSource := `@include ./leaf.nflow AS nested
`
	if err := os.WriteFile(filepath.Join(dir, "modules", "module.nflow"), []byte(moduleSource), 0o600); err != nil {
		t.Fatal(err)
	}
	rootSource := `@schema RootConfig struct {
  Name string ` + "`json:\"name\" cli:\"name\"`" + `
}
@pipeline root:cli="root-pack"
  :request-schema=RootConfig
  noop
@end
@include ./modules/module.nflow AS included
`

	meta := preprocessSchemaMetadata(t, rootSource, filepath.Join(dir, "root.nflow"))
	got, err := requestSchemasFromMeta(meta)
	if err != nil {
		t.Fatalf("requestSchemasFromMeta() error = %v", err)
	}
	for actionName, schemaName := range map[string]string{
		"pipeline.root":                 "RootConfig",
		"included.nested.pipeline.pack": "NestedConfig",
	} {
		requestSchema, ok := got[actionName]
		if !ok || requestSchema.Name != schemaName {
			t.Errorf("schema for %q = %#v, present = %t; want %q", actionName, requestSchema, ok, schemaName)
		}
	}
}

func TestRequestSchemasFromMeta_RejectsQualifiedPipelineCollisionAcrossModules(t *testing.T) {
	dir := t.TempDir()
	moduleSource := `@schema SharedConfig struct {
  Name string ` + "`json:\"name\" cli:\"name\"`" + `
}
@pipeline pack:cli="nested-pack"
  :request-schema=SharedConfig
  noop
@end
`
	if err := os.WriteFile(filepath.Join(dir, "module.nflow"), []byte(moduleSource), 0o600); err != nil {
		t.Fatal(err)
	}
	rootSource := `@schema SharedConfig struct {
  Name string ` + "`json:\"name\" cli:\"name\"`" + `
}
@pipeline included.pipeline.pack:cli="root-pack"
  :request-schema=SharedConfig
  noop
@end
@include ./module.nflow AS included
`

	meta := preprocessSchemaMetadata(t, rootSource, filepath.Join(dir, "root.nflow"))
	_, err := requestSchemasFromMeta(meta)
	if err == nil || !strings.Contains(err.Error(), `pipeline action "included.pipeline.pack" already has`) {
		t.Fatalf("requestSchemasFromMeta() error = %v, want qualified pipeline collision", err)
	}
}

func requireSuccess(t *testing.T, got schemaRunResult) {
	t.Helper()
	if got.err != nil {
		t.Fatalf("Execute() error = %v\nstdout:\n%s\nstderr:\n%s",
			got.err, got.stdout, got.stderr)
	}
}

func requireFailure(t *testing.T, got schemaRunResult, needles ...string) {
	t.Helper()
	if got.err == nil {
		t.Fatalf("Execute() error = nil, want failure\nstdout:\n%s\nstderr:\n%s",
			got.stdout, got.stderr)
	}
	combined := got.err.Error() + "\n" + got.stderr
	for _, needle := range needles {
		if !strings.Contains(combined, needle) {
			t.Errorf("failure output does not mention %q\ncombined:\n%s", needle, combined)
		}
	}
}

func requireTargets(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Targets = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Targets[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// ─────────────────────────────────────────────────────────────────────
// Happy path
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_HappyPath_AllFlags(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI,
		"pack",
		"--target", "./src",
		"-t", "./lib",
		"--tests",
		"--max-lines", "42",
	)
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"./src", "./lib"})
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
	if got.captured.MaxLines != 42 {
		t.Errorf("MaxLines = %d, want 42", got.captured.MaxLines)
	}
}

func TestSchemaCLI_HappyPath_DefaultsForOmittedFields(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "./src")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"./src"})
	if got.captured.Tests {
		t.Errorf("Tests = true, want false (zero value)")
	}
	if got.captured.MaxLines != 0 {
		t.Errorf("MaxLines = %d, want 0 (zero value)", got.captured.MaxLines)
	}
}

// ─────────────────────────────────────────────────────────────────────
// Slices
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_SliceCommaSeparated(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "a,b,c")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"a", "b", "c"})
}

func TestSchemaCLI_SliceRepeated(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "-t", "a", "-t", "b", "-t", "c")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"a", "b", "c"})
}

func TestSchemaCLI_SliceMixedCommaAndRepeat(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "a,b", "-t", "c,d")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"a", "b", "c", "d"})
}

func TestSchemaCLI_SliceWhitespaceTrimmed(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", " a , b ")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"a", "b"})
}

// ─────────────────────────────────────────────────────────────────────
// Booleans
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_BoolBare(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--tests")
	requireSuccess(t, got)
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
}

func TestSchemaCLI_BoolEqualsTrue(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--tests=true")
	requireSuccess(t, got)
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
}

func TestSchemaCLI_BoolEqualsFalse(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--tests=false")
	requireSuccess(t, got)
	if got.captured.Tests {
		t.Errorf("Tests = true, want false")
	}
}

func TestSchemaCLI_BoolSeparateTokenTrue(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--tests", "true")
	requireSuccess(t, got)
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
}

func TestSchemaCLI_BoolLastWins(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--tests", "--tests=false")
	requireSuccess(t, got)
	if got.captured.Tests {
		t.Errorf("Tests = true, want false (last wins)")
	}
}

// ─────────────────────────────────────────────────────────────────────
// Ints
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_IntPositive(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--max-lines", "100")
	requireSuccess(t, got)
	if got.captured.MaxLines != 100 {
		t.Errorf("MaxLines = %d, want 100", got.captured.MaxLines)
	}
}

func TestSchemaCLI_IntNegativeSeparate(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--max-lines", "-1")
	requireSuccess(t, got)
	if got.captured.MaxLines != -1 {
		t.Errorf("MaxLines = %d, want -1", got.captured.MaxLines)
	}
}

func TestSchemaCLI_IntNegativeEquals(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--max-lines=-1")
	requireSuccess(t, got)
	if got.captured.MaxLines != -1 {
		t.Errorf("MaxLines = %d, want -1", got.captured.MaxLines)
	}
}

// ─────────────────────────────────────────────────────────────────────
// Short aliases
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_ShortAliases(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "-t", "x", "-L", "5")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"x"})
	if got.captured.MaxLines != 5 {
		t.Errorf("MaxLines = %d, want 5", got.captured.MaxLines)
	}
}

// ─────────────────────────────────────────────────────────────────────
// Bad paths
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_MissingRequiredField(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--tests")
	requireFailure(t, got, "required")
}

func TestSchemaCLI_MissingRequiredFieldWithEmptyArgs(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack")
	requireFailure(t, got, "required")
}

func TestSchemaCLI_UnknownFlag(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--nope", "y")
	requireFailure(t, got, "unknown flag")
}

func TestSchemaCLI_ShortUnknownFlag(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "-z")
	requireFailure(t, got, "unknown flag")
}

func TestSchemaCLI_ValueLooksLikeFlag(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "--tests")
	requireFailure(t, got, "requires a value")
}

func TestSchemaCLI_UnexpectedPositional(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "loose-arg")
	requireFailure(t, got, "positional")
}

func TestSchemaCLI_InvalidBoolValue(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--tests=maybe")
	requireFailure(t, got, "invalid syntax")
}

func TestSchemaCLI_InvalidIntValue(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--max-lines", "abc")
	requireFailure(t, got, "invalid syntax")
}

// ─────────────────────────────────────────────────────────────────────
// Positional field
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_PositionalSliceAccumulates(t *testing.T) {
	got := runSchemaFlow(t, schemaWithPositional,
		"collect",
		"--ext", "go",
		"a.go",
		"b.go",
	)
	requireSuccess(t, got)
	if got.captured.Targets != nil {
		t.Errorf("Targets = %#v, want nil for positional schema", got.captured.Targets)
	}
}

func TestSchemaCLI_DoubleDashTerminatorPassesRestToPositional(t *testing.T) {
	got := runSchemaFlow(t, schemaWithPositional,
		"collect",
		"--ext", "go",
		"--",
		"-not-a-flag",
		"file.go",
	)
	requireSuccess(t, got)
}

func TestSchemaCLI_RootRoutePreservesFlagFirstAndPositionals(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithRootSchemaCLI,
		"--view1", "-f", "repos.txt", "github.com/nexssp/repo", "owner/other",
	)
	requireSuccess(t, got)
	if !got.captured.View1 || got.captured.File != "repos.txt" {
		t.Fatalf("captured root request = %+v, want view1 and file", got.captured)
	}
	wantRepos := []string{"github.com/nexssp/repo", "owner/other"}
	if len(got.captured.Repos) != len(wantRepos) || got.captured.Repos[0] != wantRepos[0] || got.captured.Repos[1] != wantRepos[1] {
		t.Fatalf("captured repos = %#v, want %#v", got.captured.Repos, wantRepos)
	}
}

func TestSchemaCLI_RootRouteAcceptsSingleDashTemplateFlags(t *testing.T) {
	tests := []struct {
		flag string
		want string
	}{
		{flag: "-t1", want: "t1"},
		{flag: "-t2", want: "t2"},
		{flag: "-t3", want: "t3"},
	}
	for _, test := range tests {
		t.Run(test.want, func(t *testing.T) {
			got := runSchemaFlow(t, pipelineWithRootSchemaCLI, test.flag)
			requireSuccess(t, got)
			if got.captured.T1 != (test.want == "t1") || got.captured.T2 != (test.want == "t2") || got.captured.T3 != (test.want == "t3") {
				t.Fatalf("captured template flags = t1:%t t2:%t t3:%t, want only %s", got.captured.T1, got.captured.T2, got.captured.T3, test.want)
			}
		})
	}
}

func TestSchemaCLI_RootRouteNoArgsShowsHelp(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithRootSchemaCLI)
	requireSuccess(t, got)
	for _, want := range []string{"Command: srcpack", "Usage:", "srcpack [flags] [repos...]", "--view1", "-f", "--file"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("root help does not contain %q\nstderr:\n%s", want, got.stderr)
		}
	}
	if strings.TrimSpace(got.stdout) != "" {
		t.Errorf("root help unexpectedly ran the action: stdout=%q", got.stdout)
	}
}

// ─────────────────────────────────────────────────────────────────────
// Schema contract violations
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_SchemaWithoutCLITags_Rejected(t *testing.T) {
	got := runSchemaFlow(t, schemaWithoutCLITags, "pack")
	requireFailure(t, got, "no fields")
}

func TestSchemaCLI_UnknownSchemaReference_Rejected(t *testing.T) {
	got := runSchemaFlow(t, schemaUnknownReference, "pack")
	requireFailure(t, got, "DoesNotExist")
}

func TestRequestSchemasFromMeta_RejectsDuplicateSchemaReference(t *testing.T) {
	meta := map[string]any{
		"schemas": []flowschema.Schema{
			{Name: "Shared"},
			{Name: "Shared"},
		},
		"pipeline_modifiers": map[string][]string{
			"pack": {"cli=pack", "request-schema=Shared"},
		},
	}
	_, err := requestSchemasFromMeta(meta)
	if err == nil || !strings.Contains(err.Error(), "declared more than once") {
		t.Fatalf("requestSchemasFromMeta() error = %v, want duplicate-schema diagnostic", err)
	}
}

func TestSchemaCLI_AliasCollision_Rejected(t *testing.T) {
	got := runSchemaFlow(t, schemaAliasCollision, "pack")
	requireFailure(t, got, "assigned to both")
}

// ─────────────────────────────────────────────────────────────────────
// Help rendering
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_Help_RendersAllFlagsAndUsages(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--help")
	requireSuccess(t, got)

	for _, want := range []string{
		"Command: pack",
		"Package source context",
		"Usage:",
		"--target",
		"-t",
		"--tests",
		"--max-lines",
		"-L",
		"source paths to include",
		"include tests",
		"maximum source lines",
		"(required)",
	} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("help output does not contain %q\nstderr:\n%s", want, got.stderr)
		}
	}
}

func TestSchemaCLI_Help_DoesNotExecuteAction(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--help")
	requireSuccess(t, got)

	if len(got.captured.Targets) != 0 || got.captured.Tests || got.captured.MaxLines != 0 {
		t.Errorf("action ran during --help; captured = %+v", got.captured)
	}
}

// ─────────────────────────────────────────────────────────────────────
// Combinations
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_AllFlagsCombined_LastWinsForScalars(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI,
		"pack",
		"-t", "a",
		"--target", "b,c",
		"-L", "10",
		"--max-lines=20",
		"--tests",
	)
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"a", "b", "c"})
	if got.captured.MaxLines != 20 {
		t.Errorf("MaxLines = %d, want 20 (last wins)", got.captured.MaxLines)
	}
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
}

// ─────────────────────────────────────────────────────────────────────
// Error classification
// ─────────────────────────────────────────────────────────────────────

func TestSchemaCLI_MissingRequired_IsBadRequest(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack")
	if got.err == nil {
		t.Fatal("expected error")
	}
	if kind := xerr.KindFrom(got.err); kind != xerr.KindBadRequest {
		t.Errorf("KindFrom(error) = %v, want KindBadRequest\nerror: %v", kind, got.err)
	}
}

func TestSchemaCLI_UnknownFlag_IsBadRequest(t *testing.T) {
	got := runSchemaFlow(t, pipelineWithSchemaCLI, "pack", "--target", "x", "--nope", "y")
	if got.err == nil {
		t.Fatal("expected error")
	}
	if kind := xerr.KindFrom(got.err); kind != xerr.KindBadRequest {
		t.Errorf("KindFrom(error) = %v, want KindBadRequest\nerror: %v", kind, got.err)
	}
}

func TestSchemaCLI_NamedTypedPipelineSignature(t *testing.T) {
	const source = `
@schema TypedPackConfig struct {
  Targets []string ` + "`json:\"targets\" cli:\"target,targets,t\" usage:\"source paths to include\" validate:\"required\"`" + `
  Tests bool ` + "`json:\"tests\" cli:\"tests\" usage:\"include tests\"`" + `
  MaxLines int ` + "`json:\"max_lines\" cli:\"max-lines,L\" usage:\"maximum source lines\"`" + `
}

@pipeline pack(pack_input: !TypedPackConfig)
  :cli="pack:Package source context"
  probe.capture
@end

tcli.listen
`
	got := runSchemaFlow(t, source, "pack", "-t", "./src", "--tests", "--max-lines", "17")
	requireSuccess(t, got)
	requireTargets(t, got.captured.Targets, []string{"./src"})
	if !got.captured.Tests {
		t.Errorf("Tests = false, want true")
	}
	if got.captured.MaxLines != 17 {
		t.Errorf("MaxLines = %d, want 17", got.captured.MaxLines)
	}
}

func TestSchemaCLI_NamedTypedPipelineDefaultsAndScalarFlags(t *testing.T) {
	const source = `
@schema TypedPackConfig struct {
  Target string ` + "`json:\"target\" cli:\"target,t\" usage:\"source root\" default:\".\"`" + `
  Ext string ` + "`json:\"ext\" cli:\"ext,e\" usage:\"file extensions\" default:\"\"`" + `
  NoTests bool ` + "`json:\"no_tests\" cli:\"no-tests\" usage:\"exclude test files\" default:\"true\"`" + `
}

@pipeline pack(pack_input: !TypedPackConfig)
  :cli="pack:Package source context"
  probe.capture
@end

tcli.listen
`
	got := runSchemaFlow(t, source, "pack", "--target", "spec/fixtures", "--ext", "txt")
	requireSuccess(t, got)
	if got.captured.Target != "spec/fixtures" {
		t.Errorf("Target = %q, want spec/fixtures", got.captured.Target)
	}
	if got.captured.Ext != "txt" {
		t.Errorf("Ext = %q, want txt", got.captured.Ext)
	}
	if !got.captured.NoTests {
		t.Errorf("NoTests = false, want schema default true")
	}
}
