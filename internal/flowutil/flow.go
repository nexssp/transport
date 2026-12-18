// Package flowutil contains shared helpers for Nexss Flow adapters.
package flowutil

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/nexssp/flow/compiler/contracts"
	"github.com/nexssp/flow/runner"
	"github.com/nexssp/kernel/action"

	"github.com/nexssp/transport"
)

// ResolveActions accepts an explicit library or action slice, then falls back
// to the action resolver available in a Flow execution context.
func ResolveActions(ctx context.Context, workload any) (actions []action.AnyAction, ok bool) {
	if lib, isLibrary := workload.(action.Library); isLibrary {
		return lib.Actions, true
	}
	if acts, isActions := workload.([]action.AnyAction); isActions {
		return acts, true
	}

	resolver := contracts.ActionResolverFromContext(ctx)
	if resolver == nil {
		return nil, false
	}
	lister, isLister := resolver.(interface{ Actions() []action.AnyAction })
	if !isLister {
		return nil, false
	}
	return lister.Actions(), true
}

// SanitizedDiagnosticOf returns only the bounded, scrubbed Flow diagnostic
// projection associated with err. It fails closed without an active Flow
// execution scrubber.
func SanitizedDiagnosticOf(ctx context.Context, err error) (runner.SanitizedDiagnostic, bool) {
	return runner.SanitizedDiagnosticOf(ctx, err)
}

// TransportDiagnosticOf adapts Flow's scrubbed diagnostic into the small
// transport-owned contract used by core transports.
func TransportDiagnosticOf(ctx context.Context, err error) (transport.ErrorDiagnostic, bool) {
	diagnostic, ok := runner.SanitizedDiagnosticOf(ctx, err)
	if !ok {
		return transport.ErrorDiagnostic{}, false
	}
	result := transport.ErrorDiagnostic{Code: diagnostic.Code, Stage: diagnostic.Stage}
	if diagnostic.Position != nil {
		result.Position = &transport.ErrorDiagnosticPosition{
			Module: diagnostic.Position.Module,
			Line:   diagnostic.Position.Line,
			Column: diagnostic.Position.Column,
		}
	}
	if diagnostic.CallFrames != nil {
		result.CallFrames = make([]transport.ErrorDiagnosticFrame, len(diagnostic.CallFrames))
		for index, frame := range diagnostic.CallFrames {
			result.CallFrames[index] = transport.ErrorDiagnosticFrame{
				Action: frame.Action,
				Phase:  frame.Phase,
			}
			if frame.Position != nil {
				result.CallFrames[index].Position = &transport.ErrorDiagnosticPosition{
					Module: frame.Position.Module,
					Line:   frame.Position.Line,
					Column: frame.Position.Column,
				}
			}
		}
	}
	return result, true
}

// Decode returns a Kernel decoder that converts a Flow value (usually a map)
// into the concrete request type expected by an action.
func Decode(value any) action.DecodeFunc {
	return func(target any) error {
		if value == nil {
			return nil
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encode Flow payload: %w", err)
		}
		if err := json.Unmarshal(encoded, target); err != nil {
			return fmt.Errorf("decode Flow payload: %w", err)
		}
		return nil
	}
}

// DecodeInto converts a Flow input into a typed adapter request.
func DecodeInto(value, target any) error {
	return Decode(value)(target)
}
