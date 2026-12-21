package nexssflow

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nexssp/flow/compiler"
	"github.com/nexssp/flow/compiler/contracts"
	flowschema "github.com/nexssp/flow/extensions/schema"
	"github.com/nexssp/flow/runner"
	"github.com/nexssp/kernel/action"

	"github.com/nexssp/transport/internal/flowutil"
	"github.com/nexssp/transport/tcli"
)

type Config struct {
	Executable string `nflow:"executable"`
}

func init() {
	compiler.Register("tcli", Bundle)
}

func Bundle(opts map[string]string) compiler.Bundle {
	cfg, err := compiler.Decode[Config](opts)
	if err != nil {
		panic(err)
	}
	return compiler.Bundle{
		ID:        "tcli",
		Libraries: []action.Library{Library(cfg)},
		Modifiers: []compiler.Modifier{
			compiler.String("cli-root", func(b *action.Builder[any, any], raw string) *action.Builder[any, any] {
				return b.Route(tcli.RootCommand(strings.TrimSpace(raw)))
			}),
			compiler.String("cli", func(b *action.Builder[any, any], raw string) *action.Builder[any, any] {
				commandSpec, desc, _ := strings.Cut(raw, ":")
				commands := strings.Split(commandSpec, "|")
				cmd := strings.TrimSpace(commands[0])
				aliases := make([]string, 0, len(commands)-1)
				for _, alias := range commands[1:] {
					if alias = strings.TrimSpace(alias); alias != "" {
						aliases = append(aliases, alias)
					}
				}
				return b.Route(tcli.Command(cmd, strings.TrimSpace(desc)).WithAliases(aliases...))
			}),
		},
		WrapPipeline: wrapPipelineRequestSchemas,
	}
}

type requestSchemasContextKey struct{}

func wrapPipelineRequestSchemas(meta map[string]any, inner action.AnyAction) (action.AnyAction, error) {
	requestSchemas, err := requestSchemasFromMeta(meta)
	if err != nil {
		return nil, err
	}
	if len(requestSchemas) == 0 {
		return inner, nil
	}

	return action.Dynamic(inner).Use(func(next action.Fn[any, any]) action.Fn[any, any] {
		return func(ctx context.Context, req any) (any, error) {
			ctx = context.WithValue(ctx, requestSchemasContextKey{}, requestSchemas)
			return next(ctx, req)
		}
	}).Build(), nil
}

func requestSchemasFromMeta(meta map[string]any) (map[string]tcli.CLIRequestSchema, error) {
	requestSchemas := make(map[string]tcli.CLIRequestSchema)
	if err := collectRequestSchemasFromMeta(meta, "", requestSchemas); err != nil {
		return nil, err
	}
	return requestSchemas, nil
}

func collectRequestSchemasFromMeta(meta map[string]any, namespace string, requestSchemas map[string]tcli.CLIRequestSchema) error {
	schemas := make(map[string]flowschema.Schema)
	duplicateSchemas := make(map[string]struct{})
	for _, schema := range flowschema.SchemasFromMap(meta) {
		if _, exists := schemas[schema.Name]; exists {
			duplicateSchemas[schema.Name] = struct{}{}
		}
		schemas[schema.Name] = schema
	}
	if err := collectLegacyRequestSchemas(meta, namespace, schemas, duplicateSchemas, requestSchemas); err != nil {
		return err
	}
	if err := collectTypedRequestSchemas(meta, namespace, schemas, duplicateSchemas, requestSchemas); err != nil {
		return err
	}
	return collectImportedRequestSchemas(meta, namespace, requestSchemas)
}

func collectLegacyRequestSchemas(
	meta map[string]any,
	namespace string,
	schemas map[string]flowschema.Schema,
	duplicateSchemas map[string]struct{},
	requestSchemas map[string]tcli.CLIRequestSchema,
) error {
	pipelineModifiers, _ := meta["pipeline_modifiers"].(map[string][]string)
	for pipelineName, modifiers := range pipelineModifiers {
		hasCLI, schemaName := legacyCLIRequestSchema(modifiers)
		if !hasCLI || schemaName == "" {
			continue
		}
		if err := addRequestSchema(pipelineName, namespace, schemaName, schemas, duplicateSchemas, requestSchemas); err != nil {
			return err
		}
	}
	return nil
}

func legacyCLIRequestSchema(modifiers []string) (hasCLI bool, schemaName string) {
	for _, raw := range modifiers {
		key, value, hasValue := strings.Cut(raw, "=")
		if !hasValue {
			continue
		}
		switch strings.TrimSpace(key) {
		case "cli", "cli-root":
			hasCLI = true
		case "request-schema":
			schemaName = strings.TrimSpace(value)
		}
	}
	return hasCLI, schemaName
}

func collectTypedRequestSchemas(
	meta map[string]any,
	namespace string,
	schemas map[string]flowschema.Schema,
	duplicateSchemas map[string]struct{},
	requestSchemas map[string]tcli.CLIRequestSchema,
) error {
	for _, signature := range compiler.PipelineSignaturesFromMap(meta) {
		if signature.Input.Name == "" {
			continue
		}
		canonicalName := qualifiedPipelineActionName(namespace, signature.Name)
		if _, exists := requestSchemas[canonicalName]; exists {
			continue
		}
		if signature.Input.Array {
			return fmt.Errorf("tcli: pipeline %q uses array request schema %q; CLI binding supports object request schemas only", signature.Name, signature.Input.Name)
		}
		if err := addRequestSchema(signature.Name, namespace, signature.Input.Name, schemas, duplicateSchemas, requestSchemas); err != nil {
			return err
		}
	}
	return nil
}

func addRequestSchema(
	pipelineName, namespace, schemaName string,
	schemas map[string]flowschema.Schema,
	duplicateSchemas map[string]struct{},
	requestSchemas map[string]tcli.CLIRequestSchema,
) error {
	if _, duplicate := duplicateSchemas[schemaName]; duplicate {
		return fmt.Errorf("tcli: pipeline %q references @schema %q, which is declared more than once in its source module", pipelineName, schemaName)
	}
	schema, ok := schemas[schemaName]
	if !ok {
		return fmt.Errorf("tcli: pipeline %q references undeclared @schema %q", pipelineName, schemaName)
	}
	requestSchema, err := CLIRequestSchemaFromFlowSchema(schema)
	if err != nil {
		return fmt.Errorf("tcli: pipeline %q: %w", pipelineName, err)
	}
	canonicalName := qualifiedPipelineActionName(namespace, pipelineName)
	if _, exists := requestSchemas[canonicalName]; exists {
		return fmt.Errorf("tcli: pipeline action %q already has a request-schema binding", canonicalName)
	}
	requestSchemas[canonicalName] = requestSchema
	return nil
}

func collectImportedRequestSchemas(meta map[string]any, namespace string, requestSchemas map[string]tcli.CLIRequestSchema) error {
	for _, imported := range compiler.SourceImports(meta) {
		childNamespace := imported.Namespace
		if namespace != "" {
			childNamespace = namespace + "." + childNamespace
		}
		if err := collectRequestSchemasFromMeta(imported.Source.Metadata(), childNamespace, requestSchemas); err != nil {
			return err
		}
	}
	return nil
}

func qualifiedPipelineActionName(namespace, name string) string {
	if !strings.Contains(name, ".") {
		name = "pipeline." + name
	}
	if namespace != "" {
		return namespace + "." + name
	}
	return name
}

// CLIRequestSchemaFromFlowSchema converts a Flow @schema declaration
// into the tcli request schema consumed by ParseCLIRequest.
func CLIRequestSchemaFromFlowSchema(schema flowschema.Schema) (tcli.CLIRequestSchema, error) {
	requestSchema := tcli.CLIRequestSchema{Name: schema.Name}
	for i := range schema.Fields {
		field := &schema.Fields[i]
		cliTag := strings.TrimSpace(field.Tags["cli"])
		if cliTag == "" {
			continue
		}
		var flags []string
		positional := false
		for part := range strings.SplitSeq(cliTag, ",") {
			part = strings.TrimSpace(part)
			switch part {
			case "positional", "args":
				positional = true
			case "":
			default:
				flags = append(flags, part)
			}
		}
		requestSchema.Fields = append(requestSchema.Fields, tcli.CLIFieldSpec{
			Name:       field.JSONName,
			Type:       field.Type,
			Flags:      flags,
			Usage:      field.Tags["usage"],
			Required:   hasTag(field.Tags["validate"], "required"),
			Positional: positional,
		})
	}
	if err := tcli.ValidateRequestSchema(requestSchema); err != nil {
		return tcli.CLIRequestSchema{}, err
	}
	return requestSchema, nil
}

func hasTag(raw, name string) bool {
	for part := range strings.SplitSeq(raw, ",") {
		if strings.TrimSpace(part) == name {
			return true
		}
	}
	return false
}

func requestSchemasFromContext(ctx context.Context) map[string]tcli.CLIRequestSchema {
	requestSchemas, _ := ctx.Value(requestSchemasContextKey{}).(map[string]tcli.CLIRequestSchema)
	return requestSchemas
}

func Library(cfg Config) action.Library {
	opts := []tcli.Option{tcli.WithDiagnosticExtractor(flowutil.TransportDiagnosticOf)}
	if cfg.Executable != "" {
		opts = append(opts, tcli.WithExecutable(cfg.Executable))
	}
	return LibraryWithTransport(tcli.New(opts...))
}

// RoutingOnlyBundle returns a bundle that registers CLI routing modifiers as no-op modifiers.
func RoutingOnlyBundle() compiler.Bundle {
	return compiler.Bundle{
		ID:        "tcli.routing",
		Libraries: []action.Library{{Name: "tcli.routing"}},
		Modifiers: []compiler.Modifier{
			compiler.String("cli-root", func(b *action.Builder[any, any], _ string) *action.Builder[any, any] {
				return b
			}),
			compiler.String("cli", func(b *action.Builder[any, any], _ string) *action.Builder[any, any] {
				return b
			}),
		},
	}
}

// LibraryWithTransport returns the Flow listener library using a
// caller-built transport.
func LibraryWithTransport(tr *tcli.Transport) action.Library {
	if tr == nil {
		tr = tcli.New()
	}
	return action.Library{
		Name: "transport.tcli",
		Actions: []action.AnyAction{
			listenTriggerAction(tr),
		},
	}
}

type tcliWorkload struct {
	actions        []action.AnyAction
	autoDiscovered bool
}

func resolveTCLIWorkload(ctx context.Context, workload any) (tcliWorkload, error) {
	switch w := workload.(type) {
	case action.Library:
		return tcliWorkload{actions: w.Actions}, nil
	case []action.AnyAction:
		return tcliWorkload{actions: w}, nil
	}

	resolver := contracts.ActionResolverFromContext(ctx)
	if resolver == nil {
		return tcliWorkload{}, errors.New("tcli.listen: action resolver is nil in execution context")
	}
	lister, ok := resolver.(interface{ Actions() []action.AnyAction })
	if !ok {
		return tcliWorkload{}, fmt.Errorf("tcli.listen: resolver (%T) does not implement Actions()", resolver)
	}

	var discovered []action.AnyAction
	allActions := lister.Actions()
	for _, act := range allActions {
		if act == nil {
			continue
		}
		for _, binding := range act.GetBindings() {
			if _, isCLI := binding.(tcli.CLIBinding); isCLI {
				discovered = append(discovered, act)
				break
			}
		}
	}
	if len(discovered) == 0 {
		var names []string
		for _, act := range allActions {
			if act != nil && act.Describe() != nil {
				names = append(names, fmt.Sprintf("%s (bindings=%v)", act.Describe().Name, act.GetBindings()))
			}
		}
		return tcliWorkload{}, fmt.Errorf("tcli.listen: auto-discovery found 0 CLI-bound actions. Available in resolver: %v", names)
	}
	return tcliWorkload{actions: discovered, autoDiscovered: true}, nil
}

func listenTriggerAction(tr *tcli.Transport) action.AnyAction {
	return action.New("tcli.listen", func(ctx context.Context, workload any) (any, error) {
		resolved, err := resolveTCLIWorkload(ctx, workload)
		if err != nil {
			return nil, err
		}
		actionsToMount := resolved.actions

		if resolved.autoDiscovered {
			requestSchemas := requestSchemasFromContext(ctx)
			for index, act := range actionsToMount {
				if act == nil || act.Describe() == nil {
					continue
				}
				if requestSchema, ok := requestSchemas[act.Describe().Name]; ok {
					actionsToMount[index] = action.Dynamic(act).Route(tcli.CLIInputBinding{Schema: requestSchema}).Build()
				}
			}
		}

		tr.Mount(actionsToMount)
		_, err = tr.Do(ctx, nil)
		if err != nil {
			return nil, err
		}
		return runner.SuppressOutput(nil), nil
	}).
		Tag("transport", "tcli").
		Build()
}
