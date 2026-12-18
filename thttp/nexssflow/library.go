package nexssflow

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nexssp/flow/compiler"
	"github.com/nexssp/flow/compiler/contracts"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xctx"

	"github.com/nexssp/transport/thttp"
	httpmiddleware "github.com/nexssp/transport/thttp/middleware"
)

type Config struct {
	Addr                  string        `nflow:"addr" default:":8080"`
	ServiceID             string        `nflow:"service_id"`
	AdvertisedURL         string        `nflow:"advertised_url"`
	ReadHeaderTimeout     time.Duration `nflow:"read_header_timeout" default:"5s"`
	ReadTimeout           time.Duration `nflow:"read_timeout" default:"30s"`
	WriteTimeout          time.Duration `nflow:"write_timeout" default:"30s"`
	IdleTimeout           time.Duration `nflow:"idle_timeout" default:"120s"`
	SecurityHeaders       bool          `nflow:"security_headers" default:"false"`
	LoopbackOnly          bool          `nflow:"loopback_only" default:"false"`
	MaxBodyBytes          int64         `nflow:"max_body_bytes"`
	MaxConcurrentRequests int           `nflow:"max_concurrent_requests"`
	RateLimitRPS          float64       `nflow:"rate_limit_rps"`
	RateLimitBurst        int           `nflow:"rate_limit_burst"`
	MiddlewareProviders   string        `nflow:"middleware_providers"`
}

// RuntimeConfig overrides bundle-level server settings for one listener
// invocation. It is useful when the host chooses its bind address at runtime.
// Positive MaxBodyBytes and RateLimitRPS values override the bundle settings;
// a negative RateLimitRPS disables a bundle-level rate limit, while zero leaves
// it unchanged. A nil ErrorPresenter preserves the generic public HTTP errors.
type RuntimeConfig struct {
	Addr              string
	ReadHeaderTimeout time.Duration
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	IdleTimeout       time.Duration
	MaxBodyBytes      int64
	RateLimitRPS      float64
	RateLimitBurst    int
	ActionFilter      func(action.AnyAction) bool
	Middlewares       []func(http.Handler) http.Handler
	ErrorPresenter    thttp.ErrorPresenter
}

var runtimeConfigKey = xctx.NewKey[RuntimeConfig]("transport.thttp.runtime_config")

// WithRuntimeConfig attaches per-invocation listener settings to ctx.
func WithRuntimeConfig(ctx context.Context, cfg RuntimeConfig) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return runtimeConfigKey.With(ctx, cfg)
}

func runtimeConfigFromContext(ctx context.Context) RuntimeConfig {
	if ctx == nil {
		return RuntimeConfig{}
	}
	cfg, _ := runtimeConfigKey.From(ctx)
	return cfg
}

func combineMiddlewares(existing, additional []func(http.Handler) http.Handler) []func(http.Handler) http.Handler {
	return append(slices.Clone(existing), additional...)
}

func configuredRateLimit(requestsPerSecond float64, burst int) (func(http.Handler) http.Handler, error) {
	if requestsPerSecond <= 0 {
		return func(next http.Handler) http.Handler { return next }, nil
	}
	return httpmiddleware.NewRateLimit(httpmiddleware.RateLimitConfig{
		RequestsPerSecond: requestsPerSecond,
		Burst:             burst,
	})
}

func newListenerServer(cfg Config, runtime RuntimeConfig, addr string) (*thttp.Transport, error) {
	if cfg.LoopbackOnly && !isLoopbackListenAddress(addr) {
		return nil, errors.New("thttp.listen: loopback_only requires an explicit loopback bind address")
	}
	if cfg.MaxConcurrentRequests < 0 {
		return nil, errors.New("thttp.listen: max_concurrent_requests must not be negative")
	}
	readHeaderTimeout := cfg.ReadHeaderTimeout
	if runtime.ReadHeaderTimeout > 0 {
		readHeaderTimeout = runtime.ReadHeaderTimeout
	}
	readTimeout := cfg.ReadTimeout
	if runtime.ReadTimeout > 0 {
		readTimeout = runtime.ReadTimeout
	}
	writeTimeout := cfg.WriteTimeout
	if runtime.WriteTimeout > 0 {
		writeTimeout = runtime.WriteTimeout
	}
	idleTimeout := cfg.IdleTimeout
	if runtime.IdleTimeout > 0 {
		idleTimeout = runtime.IdleTimeout
	}
	maxBodyBytes := cfg.MaxBodyBytes
	if runtime.MaxBodyBytes > 0 {
		maxBodyBytes = runtime.MaxBodyBytes
	}
	rateLimitRPS := cfg.RateLimitRPS
	rateLimitBurst := cfg.RateLimitBurst
	if runtime.RateLimitRPS != 0 {
		rateLimitRPS = runtime.RateLimitRPS
		rateLimitBurst = runtime.RateLimitBurst
	}
	for _, middleware := range runtime.Middlewares {
		if middleware == nil {
			return nil, errors.New("thttp.listen: host middleware must not be nil")
		}
	}

	options := []thttp.Option{
		thttp.WithListenerReadyMetadata(cfg.ServiceID, cfg.AdvertisedURL),
		thttp.WithErrorPresenter(runtime.ErrorPresenter),
		thttp.WithReadHeaderTimeout(readHeaderTimeout),
		thttp.WithReadTimeout(readTimeout),
		thttp.WithWriteTimeout(writeTimeout),
		thttp.WithIdleTimeout(idleTimeout),
	}
	if maxBodyBytes > 0 {
		options = append(options, thttp.WithMaxRequestBodyBytes(maxBodyBytes))
	}
	server := thttp.New(addr, options...)
	if cfg.SecurityHeaders {
		server.Use(httpmiddleware.SecurityHeaders, httpmiddleware.NoStoreAPIResponses)
	}
	if cfg.LoopbackOnly {
		server.Use(httpmiddleware.LoopbackOnly)
	}
	if cfg.MaxConcurrentRequests > 0 {
		server.Use(httpmiddleware.MaxConcurrentRequests(cfg.MaxConcurrentRequests))
	}
	rateLimit, err := configuredRateLimit(rateLimitRPS, rateLimitBurst)
	if err != nil {
		return nil, fmt.Errorf("thttp.listen: configure request rate limit: %w", err)
	}
	server.Use(rateLimit)
	server.Use(runtime.Middlewares...)
	return server, nil
}

func isLoopbackListenAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func init() {
	compiler.Register("thttp", Bundle)
}

func Bundle(opts map[string]string) compiler.Bundle {
	cfg, err := compiler.Decode[Config](opts)
	if err != nil {
		panic(err)
	}
	requiredServices, err := middlewareProviderSlots(cfg.MiddlewareProviders)
	if err != nil {
		panic(err)
	}
	return compiler.Bundle{
		ID:               "thttp",
		Libraries:        []action.Library{Library(cfg)},
		RequiredServices: requiredServices,
		Modifiers: []compiler.Modifier{
			compiler.String("route", func(b *action.Builder[any, any], raw string) *action.Builder[any, any] {
				method, path := parseRoutePattern(raw, http.MethodPost)
				return b.Route(thttp.HTTPRoute{Method: method, Path: path})
			}),
			compiler.String("raw_route", func(b *action.Builder[any, any], raw string) *action.Builder[any, any] {
				method, path := parseRoutePattern(raw, http.MethodPost)
				return b.Route(thttp.RawRoute(method, path))
			}),
			compiler.String("stream_route", func(b *action.Builder[any, any], raw string) *action.Builder[any, any] {
				method, path := parseRoutePattern(raw, http.MethodPost)
				return b.Route(thttp.StreamRoute(method, path))
			}),
			{
				Name: "secret_header", ValueKind: compiler.ModifierKindString,
				ApplyTarget: func(target action.AnyAction, b *action.Builder[any, any], raw string) error {
					name, field, ok := strings.Cut(raw, "=")
					if !ok || !strings.EqualFold(name, "Authorization") || !validSecretField(field) {
						return errors.New("invalid :secret_header modifier (expected Authorization=field_name)")
					}
					resolvedField, err := resolveSecretHeaderField(target, field)
					if err != nil {
						return err
					}
					b.Route(thttp.SecretHeaderBinding{Header: http.CanonicalHeaderKey("Authorization"), Field: resolvedField})
					return nil
				},
			},
		},
		Events: []compiler.EventSpec{
			{
				Name:        "thttp.events.listener_ready",
				Subject:     "events.listener_ready",
				Description: "Emitted when the HTTP listener is ready.",
				PayloadType: reflect.TypeFor[thttp.ListenerReadyEvent](),
			},
		},
	}
}

func validSecretField(field string) bool {
	if field == "" {
		return false
	}
	for i, c := range []byte(field) {
		isLetter := c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
		isDigit := i > 0 && c >= '0' && c <= '9'
		if !isLetter && c != '_' && !isDigit {
			return false
		}
	}
	return true
}

func resolveSecretHeaderField(target action.AnyAction, field string) (string, error) {
	typed, ok := target.(action.TypedPayload)
	if !ok {
		return field, nil
	}
	requestType := reflect.TypeOf(typed.ReqPayload())
	for requestType != nil && requestType.Kind() == reflect.Pointer {
		requestType = requestType.Elem()
	}
	if requestType == nil || requestType.Kind() != reflect.Struct {
		return field, nil
	}
	normalize := func(name string) string {
		return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
	}
	var match string
	for requestField := range requestType.Fields() {
		if !requestField.IsExported() {
			continue
		}
		jsonName, _, _ := strings.Cut(requestField.Tag.Get("json"), ",")
		matchesJSON := jsonName != "" && jsonName != "-" && jsonName == field
		matchesGoName := requestField.Name == field || normalize(requestField.Name) == normalize(field)
		if !matchesJSON && !matchesGoName {
			continue
		}
		if match != "" {
			return "", errors.New("secret_header field matches multiple request fields")
		}
		match = requestField.Name
	}
	if match == "" {
		return "", errors.New("secret_header field does not match an exported request field")
	}
	return match, nil
}

func parseRoutePattern(raw, defaultMethod string) (method, path string) {
	method = defaultMethod
	path = raw
	if separator := strings.IndexByte(raw, ' '); separator > 0 {
		method = strings.ToUpper(strings.TrimSpace(raw[:separator]))
		path = strings.TrimSpace(raw[separator+1:])
	}
	if path == "" {
		path = "/"
	}
	return method, path
}

func Library(cfg Config) action.Library {
	return action.Library{
		Name: "transport.thttp",
		Actions: []action.AnyAction{
			listenTriggerAction(cfg),
			thttp.StaticAction(),
		},
	}
}

type httpWorkload struct {
	actions []action.AnyAction
	addr    string
}

// resolveHTTPWorkload decides the action set for thttp.listen:
//
//  1. action.Library or []action.AnyAction — explicit, authoritative.
//  2. map[string]any — a route table (either bare or under "routes:").
//     This is only treated as explicit when it resolves to at least one
//     action. A bare thttp.listen atom receives the pipeline's current value
//     as its workload; when empty, it falls through to auto-discovery.
//  3. resolver from context — auto-discovery of every binding supported by
//     the HTTP transport, including HTTPRoute, SSERoute, and RawHTTPHandler.
func resolveHTTPWorkload(ctx context.Context, workload any, defaultAddr string) (httpWorkload, error) {
	switch w := workload.(type) {
	case action.Library:
		addr := defaultAddr
		if w.Name != "" && strings.Contains(w.Name, ":") {
			addr = w.Name
		}
		return httpWorkload{actions: w.Actions, addr: addr}, nil
	case []action.AnyAction:
		return httpWorkload{actions: w, addr: defaultAddr}, nil
	case map[string]any:
		resolved := resolveHTTPWorkloadMap(ctx, w, defaultAddr)
		if len(resolved.actions) > 0 {
			return resolved, nil
		}
	}
	return autoDiscoverHTTPWorkload(ctx, defaultAddr)
}

func resolveHTTPWorkloadMap(ctx context.Context, w map[string]any, defaultAddr string) httpWorkload {
	routes := w
	if nested, found := w["routes"].(map[string]any); found {
		routes = nested
	}
	return httpWorkload{actions: resolveHTTPRouteMap(ctx, routes), addr: defaultAddr}
}

func autoDiscoverHTTPWorkload(ctx context.Context, defaultAddr string) (httpWorkload, error) {
	resolver := contracts.ActionResolverFromContext(ctx)
	if resolver == nil {
		return httpWorkload{}, errors.New("thttp.listen: action resolver is nil in execution context")
	}
	lister, ok := resolver.(interface{ Actions() []action.AnyAction })
	if !ok {
		return httpWorkload{}, fmt.Errorf("thttp.listen: resolver (%T) does not implement Actions()", resolver)
	}
	allActions := lister.Actions()
	var server thttp.Transport
	discovered := filterHTTPBoundActions(allActions, server.CanHandle)
	if filter := runtimeConfigFromContext(ctx).ActionFilter; filter != nil {
		filtered := discovered[:0]
		for _, act := range discovered {
			if filter(act) {
				filtered = append(filtered, act)
			}
		}
		discovered = filtered
	}
	if len(discovered) == 0 {
		return httpWorkload{}, fmt.Errorf("thttp.listen: auto-discovery found 0 supported actions. Available in resolver: %v", describeHTTPActions(allActions))
	}
	return httpWorkload{actions: discovered, addr: defaultAddr}, nil
}

func filterHTTPBoundActions(actions []action.AnyAction, canHandle func(action.Binding) bool) []action.AnyAction {
	var out []action.AnyAction
	for _, act := range actions {
		if act != nil && canHandle != nil && slices.ContainsFunc(act.GetBindings(), canHandle) {
			out = append(out, act)
		}
	}
	return out
}

func describeHTTPActions(actions []action.AnyAction) []string {
	var names []string
	for _, act := range actions {
		if act == nil || act.Describe() == nil {
			continue
		}
		names = append(names, fmt.Sprintf("%s (bindings=%v)", act.Describe().Name, act.GetBindings()))
	}
	return names
}

func resolveHTTPRouteMap(ctx context.Context, routes map[string]any) []action.AnyAction {
	resolver := contracts.ActionResolverFromContext(ctx)
	if resolver == nil {
		return nil
	}
	var out []action.AnyAction
	for routeStr, target := range routes {
		targetName, ok := target.(string)
		if !ok {
			continue
		}
		method := http.MethodPost
		path := strings.TrimSpace(routeStr)
		if sp := strings.IndexByte(path, ' '); sp > 0 {
			method = strings.ToUpper(strings.TrimSpace(path[:sp]))
			path = strings.TrimSpace(path[sp+1:])
		}
		if path == "" {
			path = "/"
		}
		if act, found := resolver.Action(targetName); found {
			act = action.Dynamic(act).Route(thttp.HTTPRoute{Method: method, Path: path}).Build()
			out = append(out, act)
		}
	}
	return out
}

func listenTriggerAction(cfg Config) action.AnyAction {
	return action.New("thttp.listen", func(ctx context.Context, workload any) (any, error) {
		resolved, err := resolveHTTPWorkload(ctx, workload, cfg.Addr)
		if err != nil {
			return nil, err
		}
		if len(resolved.actions) == 0 {
			return nil, errors.New("thttp.listen: no actions mounted to server")
		}

		runtime := runtimeConfigFromContext(ctx)
		middlewares, err := configuredHTTPMiddlewares(ctx, cfg.MiddlewareProviders)
		if err != nil {
			return nil, err
		}
		runtime.Middlewares = combineMiddlewares(runtime.Middlewares, middlewares)
		ctx = WithRuntimeConfig(ctx, runtime)
		addr := runtime.Addr
		if addr == "" {
			addr = resolved.addr
		}
		server, err := newListenerServer(cfg, runtime, addr)
		if err != nil {
			return nil, err
		}

		toMount := make([]action.AnyAction, 0, len(resolved.actions))
		for _, act := range resolved.actions {
			if act == nil {
				continue
			}
			if !slices.ContainsFunc(act.GetBindings(), server.CanHandle) {
				p := "/"
				if desc := act.Describe(); desc != nil && desc.Name != "" {
					p = "/" + strings.TrimPrefix(desc.Name, "pipeline.")
				}
				act = action.Dynamic(act).Route(thttp.POST(p)).Build()
			}
			toMount = append(toMount, act)
		}
		if len(toMount) == 0 {
			return nil, errors.New("thttp.listen: no actions mounted to server")
		}
		server.Mount(toMount)
		return server.Do(ctx, nil)
	}).
		Tag("transport", "thttp").
		Build()
}
