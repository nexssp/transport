package tcli

import "context"

type invocationContextKey struct{}

// CLIInvocation describes the route selected by TCLI and the arguments passed
// to its request binder. Command is the token used by the caller; it is empty
// when a default route handled selector-first input. Route is the canonical
// command name, or the primary named route on a default action when available.
type CLIInvocation struct {
	Command string
	Route   string
	Args    []string
}

func withCLIInvocation(ctx context.Context, invocation CLIInvocation) context.Context {
	invocation.Args = append([]string(nil), invocation.Args...)
	return context.WithValue(ctx, invocationContextKey{}, invocation)
}

// InvocationFromContext returns the TCLI route and bound arguments for the
// current action call, or false when the action was not invoked by TCLI.
func InvocationFromContext(ctx context.Context) (CLIInvocation, bool) {
	if ctx == nil {
		return CLIInvocation{}, false
	}
	invocation, ok := ctx.Value(invocationContextKey{}).(CLIInvocation)
	if !ok {
		return CLIInvocation{}, false
	}
	invocation.Args = append([]string(nil), invocation.Args...)
	return invocation, true
}
