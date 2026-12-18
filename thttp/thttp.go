package thttp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nexssp/flow/compiler/contracts"
	flowevents "github.com/nexssp/flow/extensions/events"
	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xctx"

	"github.com/nexssp/transport"
	"github.com/nexssp/transport/codec"
	httpmiddleware "github.com/nexssp/transport/thttp/middleware"
)

var _ transport.Transport = (*Transport)(nil)

type Option func(*Transport)

const listenerReadyPublishTimeout = 5 * time.Second

type Transport struct {
	addr              string
	serviceID         string
	advertisedURL     string
	mux               *http.ServeMux
	routes            map[string]*pathDispatcher
	server            *http.Server
	mdws              []func(http.Handler) http.Handler
	broadcaster       StreamBroadcaster
	idemStore         action.IdempotencyStore
	codec             codec.Codec
	errorPresenter    ErrorPresenter
	logger            *slog.Logger
	maxBodyBytes      int64
	bodyLimitStatus   int
	maxIdemRespBytes  int
	readHeaderTimeout time.Duration
	readTimeout       time.Duration
	writeTimeout      time.Duration
	idleTimeout       time.Duration
}

var _ transport.Transport = (*Transport)(nil)

func New(addr string, opts ...Option) *Transport {
	if addr != "" && !strings.Contains(addr, ":") {
		addr = ":" + addr
	}

	t := &Transport{
		addr:              addr,
		mux:               http.NewServeMux(),
		routes:            make(map[string]*pathDispatcher),
		broadcaster:       NewBroadcaster(16),
		idemStore:         action.NewMemoryIdempotencyStore(0),
		codec:             codec.Default,
		maxBodyBytes:      10 << 20,
		bodyLimitStatus:   http.StatusRequestEntityTooLarge,
		maxIdemRespBytes:  defaultMaxIdempotentResponseBytes,
		readHeaderTimeout: 5 * time.Second,
		readTimeout:       15 * time.Second,
		writeTimeout:      30 * time.Second,
		idleTimeout:       120 * time.Second,
	}

	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t
}

func WithCodec(c codec.Codec) Option {
	return func(t *Transport) {
		if c != nil {
			t.codec = c
		}
	}
}

// WithErrorPresenter installs an explicit presenter for sanitized diagnostics
// on internal typed, streaming, and raw action errors. The default nil presenter
// leaves the public Kernel error envelope unchanged. The same presenter is made
// available to middleware.Recovery when that middleware is installed.
func WithErrorPresenter(presenter ErrorPresenter) Option {
	return func(t *Transport) {
		t.errorPresenter = presenter
	}
}

// WithLogger sets the logger used for HTTP transport failures. Nil retains the
// standard slog default.
func WithLogger(logger *slog.Logger) Option {
	return func(t *Transport) { t.logger = logger }
}

func (t *Transport) loggerForRequest() *slog.Logger {
	if t.logger != nil {
		return t.logger
	}
	return slog.Default()
}

func WithIdempotencyStore(store action.IdempotencyStore) Option {
	return func(t *Transport) {
		t.idemStore = store
	}
}

func WithBroadcaster(b StreamBroadcaster) Option {
	return func(t *Transport) {
		if b != nil {
			t.broadcaster = b
		}
	}
}

// WithListenerReadyMetadata sets the service identity and externally advertised
// URL included in the listener-ready event. BindAddress is always taken from the
// operating system after the listener has successfully bound.
func WithListenerReadyMetadata(serviceID, advertisedURL string) Option {
	return func(t *Transport) {
		t.serviceID = serviceID
		t.advertisedURL = advertisedURL
	}
}

func WithReadTimeout(d time.Duration) Option  { return func(t *Transport) { t.readTimeout = d } }
func WithWriteTimeout(d time.Duration) Option { return func(t *Transport) { t.writeTimeout = d } }
func WithReadHeaderTimeout(d time.Duration) Option {
	return func(t *Transport) { t.readHeaderTimeout = d }
}
func WithIdleTimeout(d time.Duration) Option { return func(t *Transport) { t.idleTimeout = d } }

// WithMaxRequestBodyBytes sets the server-wide request body limit when requests
// are served through Handler or Do. It applies before custom middleware, typed
// handlers, raw routes, and raw handlers. Serving Mux directly bypasses it. A
// non-positive value leaves the existing default unchanged.
func WithMaxRequestBodyBytes(n int64) Option {
	return func(t *Transport) {
		if n > 0 {
			t.maxBodyBytes = n
		}
	}
}

// WithRequestBodyLimitStatus sets the status used for oversized declared bodies
// and typed-handler MaxBytesError responses. Raw handlers remain responsible for
// mapping their own body-read errors. It defaults to 413; values outside 400–599
// are ignored.
func WithRequestBodyLimitStatus(status int) Option {
	return func(t *Transport) {
		if status >= http.StatusBadRequest && status <= 599 {
			t.bodyLimitStatus = status
		}
	}
}

func WithIdempotencyResponseLimit(limit int) Option {
	return func(t *Transport) {
		if limit >= 0 {
			t.maxIdemRespBytes = limit
		}
	}
}

func (t *Transport) CanHandle(b action.Binding) bool {
	switch b.(type) {
	case HTTPRoute, RawHTTPRoute, SSERoute, RawHTTPHandler:
		return true
	case NDJSONRoute:
		return true
	default:
		return false
	}
}

func (t *Transport) String() string {
	return "http(" + t.addr + ")"
}

func (t *Transport) Mux() *http.ServeMux { return t.mux }

func (t *Transport) Use(mw ...func(http.Handler) http.Handler) *Transport {
	t.mdws = append(t.mdws, mw...)
	return t
}

func (t *Transport) Mount(actions []action.AnyAction) {
	validateBindings(actions)
	for _, act := range actions {
		ex, ok := act.(action.Executable)
		if !ok {
			continue
		}
		meta := act.Describe()

		for _, b := range act.GetBindings() {
			switch r := b.(type) {
			case HTTPRoute:
				h := t.httpHandler(ex, meta, modeTyped, secretHeaderFor(act))
				if meta != nil && meta.Idempotency.Enabled && t.idemStore != nil {
					h = withIdempotency(t.idemStore, meta.Idempotency, h, t.maxIdemRespBytes)
				}
				t.registerRoute(r.Path, r.Method, h)
			case RawHTTPRoute:
				t.registerRoute(r.Path, r.Method, t.httpHandler(ex, meta, modeRaw))
			case NDJSONRoute:
				t.registerRoute(r.Path, r.Method, t.httpHandler(ex, meta, modeStream))
			case SSERoute:
				broadcaster := r.Broadcaster
				if broadcaster == nil {
					broadcaster = t.broadcaster
				}
				t.registerRoute(r.Path, http.MethodGet, t.sseHandler(r.Channel, broadcaster))
			case RawHTTPHandler:
				t.registerRoute(r.Path, r.Method, r.Handler)
			}
		}
	}
}

func (t *Transport) Handler() http.Handler {
	var h http.Handler = t.mux
	for _, m := range slices.Backward(t.mdws) {
		h = m(h)
	}
	if t.errorPresenter != nil {
		h = httpmiddleware.WithErrorPresenterContext(t.errorPresenter)(h)
	}
	h = httpmiddleware.RequestBodyLimit(t.maxBodyBytes, t.bodyLimitStatus)(h)
	return RequestIdentity(h)
}

func (t *Transport) Do(ctx context.Context, _ any) (any, error) {
	if ctx == nil {
		return nil, errors.New("http server context is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(ctx, "tcp", t.addr)
	if err != nil {
		return nil, fmt.Errorf("http server crash: %w", err)
	}
	requestContext, cancelRequestContext := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelRequestContext()
	server := &http.Server{
		Addr:              t.addr,
		Handler:           t.Handler(),
		BaseContext:       func(net.Listener) context.Context { return requestContext },
		ReadHeaderTimeout: t.readHeaderTimeout,
		ReadTimeout:       t.readTimeout,
		WriteTimeout:      t.writeTimeout,
		IdleTimeout:       t.idleTimeout,
	}
	t.server = server

	serveErr := make(chan error, 1)
	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("http server crash: %w", err)
		}
	}()
	if err := ctx.Err(); err != nil {
		_ = server.Close()
		<-serveDone
		return nil, err
	}
	if pub, ok := xctx.EventPublisherFrom(ctx); ok && pub != nil {
		// PublishEvent is synchronous: implementations must honor this
		// deadline because Go cannot preempt a publisher that ignores ctx.
		publishCtx, cancelPublish := context.WithTimeout(ctx, listenerReadyPublishTimeout)
		err := flowevents.PublishFromBundle(publishCtx, "thttp", "events.listener_ready", &ListenerReadyEvent{
			ServiceID:     t.serviceID,
			AdvertisedURL: t.advertisedURL,
			BindAddress:   listener.Addr().String(),
		})
		cancelPublish()
		if err != nil {
			xctx.AddTrace(ctx, fmt.Sprintf("event_emit_failed:events.listener_ready: %v", err))
		}
	}
	// Flow releases service dependents as soon as SignalReady closes the barrier.
	// Publish synchronously first so observers finish before dependent services start.
	contracts.SignalReady(ctx)

	select {
	case err := <-serveErr:
		cancelRequestContext()
		_ = server.Close()
		<-serveDone
		return nil, err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		cancelRequestContext()
		_ = server.Close()
		<-serveDone
		return nil, fmt.Errorf("http server graceful shutdown failed: %w", err)
	}
	cancelRequestContext()
	<-serveDone
	return nil, ctx.Err()
}

func (t *Transport) sseHandler(channel string, broadcaster StreamBroadcaster) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{}) //nolint:errcheck // best-effort; not all ResponseWriters support it

		ch, unsubscribe := broadcaster.Subscribe(channel)
		defer unsubscribe()

		_, _ = w.Write([]byte("event: connected\ndata: {\"status\":\"ready\"}\n\n")) //nolint:errcheck // response write failure is terminal
		flusher.Flush()

		pingTicker := time.NewTicker(25 * time.Second)
		defer pingTicker.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case <-pingTicker.C:
				_, _ = w.Write([]byte(": ping\n\n")) //nolint:errcheck // response write failure is terminal
				flusher.Flush()
			case payload, ok := <-ch:
				if !ok {
					return
				}
				message := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(payload))
				_, _ = w.Write([]byte("event: message\ndata: " + strings.ReplaceAll(message, "\n", "\ndata: ") + "\n\n")) //nolint:errcheck // response write failure is terminal
				flusher.Flush()
			}
		}
	}
}

func formatPattern(method, path string) string {
	if path == "" {
		path = "/"
	} else if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if method == "" {
		return path
	}
	return method + " " + path
}

func secretHeaderFor(act action.AnyAction) *SecretHeaderBinding {
	for _, binding := range act.GetBindings() {
		if b, ok := secretHeaderBindingValue(binding); ok {
			return &b
		}
	}
	return nil
}
