package tworker_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport"
	"github.com/nexssp/transport/tworker"
)

type synchronizedLogBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

type panickingWorkerAction struct {
	meta       *action.Meta
	binding    action.Binding
	panicValue any
}

func (act *panickingWorkerAction) ExecuteDecoded(context.Context, action.DecodeFunc) (any, error) {
	panic(act.panicValue)
}

func (act *panickingWorkerAction) DoAny(context.Context, any) (any, error) {
	panic(act.panicValue)
}

func (act *panickingWorkerAction) Describe() *action.Meta { return act.meta }

func (act *panickingWorkerAction) GetBindings() []action.Binding {
	return []action.Binding{act.binding}
}

func (*panickingWorkerAction) GetAnyHooks() []action.AnyHook { return nil }

func (*panickingWorkerAction) AddAnyHook(...action.AnyHook) {}

func (act *panickingWorkerAction) CloneWithHooks(...action.AnyHook) action.AnyAction { return act }

func (buffer *synchronizedLogBuffer) Write(value []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.Write(value)
}

func (buffer *synchronizedLogBuffer) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return buffer.buffer.String()
}

func TestWorkerActionPanicIsCorrelatedAndLoggedOnce(t *testing.T) {
	const panicSentinel = "WORKER_PANIC_SECRET_SENTINEL"
	logs := &synchronizedLogBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	act := &panickingWorkerAction{
		meta:       &action.Meta{Name: "test.worker_panic"},
		binding:    tworker.Binding{Interval: time.Millisecond},
		panicValue: panicSentinel,
	}
	worker := tworker.New(tworker.Options{
		Logger: logger,
		OnStatus: func(status tworker.WorkerStatus) {
			if status.State == tworker.StateStopped {
				cancel()
			}
		},
	})
	worker.Mount([]action.AnyAction{act})
	done := make(chan error, 1)
	go func() {
		_, err := worker.Do(ctx, nil)
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not stop after action panic")
	}
	output := logs.String()
	if !strings.Contains(output, "worker_failed") || !strings.Contains(output, `"request_id":"wrk_`) || !strings.Contains(output, `"panic_type":"string"`) {
		t.Fatalf("panic log lacks scoped metadata: %s", output)
	}
	if strings.Contains(output, panicSentinel) || strings.Contains(output, "worker cycle failed; backing off") {
		t.Fatalf("panic value leaked or retry warning was emitted for a stopped worker: %s", output)
	}
	if count := strings.Count(output, "worker_failed"); count != 1 {
		t.Fatalf("worker_failed count=%d, want one event: %s", count, output)
	}
}

func TestWorkerIncludesOptInDiagnosticOnce(t *testing.T) {
	const causeSentinel = "WORKER_INTERNAL_CAUSE_SECRET_SENTINEL"
	logs := &synchronizedLogBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	act := action.New("test.worker_diagnostic", func(context.Context, struct{}) (string, error) {
		return "", xerr.Internal(causeSentinel)
	}).Route(tworker.Binding{Interval: time.Millisecond}).Build()
	var extractorCalls atomic.Int32
	worker := tworker.New(tworker.Options{
		Logger: logger,
		DiagnosticExtractor: func(context.Context, error) (transport.ErrorDiagnostic, bool) {
			extractorCalls.Add(1)
			return transport.ErrorDiagnostic{Code: "FLOW-WORKER", Stage: "run"}, true
		},
		OnStatus: func(status tworker.WorkerStatus) {
			if status.State == tworker.StateStopped {
				cancel()
			}
		},
	})
	worker.Mount([]action.AnyAction{act})
	done := make(chan error, 1)
	go func() {
		_, err := worker.Do(ctx, nil)
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not stop after internal error")
	}
	output := logs.String()
	for _, expected := range []string{"worker_failed", `"request_id":"wrk_`, "FLOW-WORKER", `"stage":"run"`} {
		if !strings.Contains(output, expected) {
			t.Errorf("worker logs missing %q: %s", expected, output)
		}
	}
	if strings.Contains(output, causeSentinel) || strings.Contains(output, "worker cycle failed; backing off") {
		t.Fatalf("worker logs leaked the cause or emitted a redundant retry warning: %s", output)
	}
	if count := strings.Count(output, "worker_failed"); count != 1 || extractorCalls.Load() != 1 {
		t.Fatalf("worker_failed count=%d and extractor calls=%d, want 1 each; logs=%s", count, extractorCalls.Load(), output)
	}
}

func TestWorkerLogsDoNotExposeErrorsOrObserverPanicValues(t *testing.T) {
	const (
		errorSentinel = "WORKER_ACTION_SECRET_SENTINEL"
		panicSentinel = "WORKER_OBSERVER_SECRET_SENTINEL"
	)

	logs := &synchronizedLogBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))

	fail := action.New("test.worker_failure", func(context.Context, struct{}) (string, error) {
		return "", xerr.Internal(errorSentinel)
	}).Route(tworker.Every(time.Millisecond)).Build()
	var observerOnce sync.Once
	worker := tworker.New(tworker.Options{
		Backoff: func(int) time.Duration { return time.Hour },
		Logger:  logger,
		OnStatus: func(tworker.WorkerStatus) {
			observerOnce.Do(func() { panic(panicSentinel) })
		},
	})
	worker.Mount([]action.AnyAction{fail})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := worker.Do(ctx, nil)
		done <- err
	}()

	deadline := time.After(3 * time.Second)
	for {
		output := logs.String()
		if strings.Contains(output, "worker_failed") && strings.Contains(output, "worker_status_observer_panicked") {
			break
		}
		select {
		case <-deadline:
			cancel()
			<-done
			t.Fatalf("worker logs did not include expected safe failure events: %s", output)
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("worker.Do error=%v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not stop after cancellation")
	}

	output := logs.String()
	for _, forbidden := range []string{errorSentinel, panicSentinel} {
		if strings.Contains(output, forbidden) {
			t.Errorf("worker logs leaked %q: %s", forbidden, output)
		}
	}
	for _, expected := range []string{"worker_failed", "worker_status_observer_panicked", `"error_type"`, `"request_id":"wrk_`, `"panic_type":"string"`} {
		if !strings.Contains(output, expected) {
			t.Errorf("worker logs missing safe field %q: %s", expected, output)
		}
	}
}
