package thttp

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/nexssp/kernel/action"
)

var decoderType = reflect.TypeFor[HTTPDecoder]()

//nolint:gocyclo // Binding validation enforces independent route/idempotency/decoder constraints.
func validateBindings(actions []action.AnyAction) {
	for _, act := range actions {
		if act == nil {
			continue
		}
		meta := act.Describe()
		bindings := act.GetBindings()
		hasSecret := false
		hasTyped := false
		secretCount := 0
		var secretBinding SecretHeaderBinding
		for _, b := range bindings {
			if binding, ok := secretHeaderBindingValue(b); ok {
				hasSecret = true
				secretCount++
				secretBinding = binding
			}
			if _, ok := b.(HTTPRoute); ok {
				hasTyped = true
			}
		}
		if hasSecret {
			actionLabel := bindingActionLabel(act, meta)
			if secretCount != 1 {
				panic(fmt.Sprintf("thttp: action %q has multiple :secret_header bindings; exactly one is allowed", actionLabel))
			}
			if !validRawHeaderName(secretBinding.Header) {
				panic(fmt.Sprintf("thttp: action %q has an invalid :secret_header header name", actionLabel))
			}
			if secretBinding.Field == "" || strings.TrimSpace(secretBinding.Field) != secretBinding.Field {
				panic(fmt.Sprintf("thttp: action %q has an empty or invalid :secret_header field", actionLabel))
			}
			if !hasTyped {
				panic(fmt.Sprintf("thttp: action %q :secret_header requires a typed :route", actionLabel))
			}
			if meta != nil && meta.Idempotency.Enabled {
				panic(fmt.Sprintf("thttp: action %q cannot combine :secret_header with :idempotent", actionLabel))
			}
			for _, b := range bindings {
				switch b.(type) {
				case RawHTTPRoute, RawHTTPHandler, NDJSONRoute, SSERoute:
					panic(fmt.Sprintf("thttp: action %q cannot combine :secret_header with raw or streaming routes", actionLabel))
				}
			}
		}
		for _, b := range bindings {
			if _, ok := b.(RawHTTPRoute); ok {
				if meta != nil && meta.Idempotency.Enabled {
					panic(fmt.Sprintf("thttp: action %q cannot combine :idempotent with :raw_route; raw HTTP responses are not cached", meta.Name))
				}
				continue
			}
			if _, ok := b.(NDJSONRoute); ok && meta != nil && meta.Idempotency.Enabled {
				panic(fmt.Sprintf("thttp: action %q cannot combine :idempotent with a streaming route; stream responses are not cached", meta.Name))
			}
			if _, ok := b.(HTTPRoute); !ok {
				if _, stream := b.(NDJSONRoute); !stream {
					continue
				}
			}
			typed, ok := act.(action.TypedPayload)
			if !ok {
				continue
			}
			reqVal := typed.ReqPayload()
			if reqVal == nil {
				continue
			}
			actionName := ""
			if meta != nil {
				actionName = meta.Name
			}
			checkDecoder(actionName, reqVal)
		}
	}
}

func bindingActionLabel(act action.AnyAction, meta *action.Meta) string {
	if meta != nil && meta.Name != "" {
		return meta.Name
	}
	return fmt.Sprintf("%T", act)
}

func checkDecoder(actionName string, reqVal any) {
	t := reflect.TypeOf(reqVal)
	if t == nil {
		return
	}

	types := []reflect.Type{t}
	if t.Kind() != reflect.Pointer {
		types = append(types, reflect.PointerTo(t))
	}

	for _, rt := range types {
		method, exists := rt.MethodByName("FromHTTPRequest")
		if !exists {
			continue
		}
		if rt.Implements(decoderType) {
			return
		}
		sig := methodSignature(method)
		panic(fmt.Sprintf(
			"\n\nthttp: action %q — request type %s has FromHTTPRequest with wrong signature:\n"+
				"  got:  %s\n"+
				"  want: func(r *http.Request) error\n\n"+
				"Fix: implement thttp.HTTPDecoder exactly: var _ thttp.HTTPDecoder = (*%s)(nil)\n",
			actionName, typeName(t), sig, baseTypeName(t),
		))
	}
}

func methodSignature(m reflect.Method) string {
	t := m.Type
	args := make([]string, 0, t.NumIn())
	for i := 1; i < t.NumIn(); i++ {
		args = append(args, t.In(i).String())
	}
	outs := make([]string, 0, t.NumOut())
	for out := range t.Outs() {
		outs = append(outs, out.String())
	}
	return fmt.Sprintf("func(%v) (%v)", args, outs)
}

func typeName(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		return "*" + t.Elem().Name()
	}
	return t.Name()
}

func baseTypeName(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		return t.Elem().Name()
	}
	return t.Name()
}
