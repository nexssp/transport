package nexssflow

import (
	"context"
	"testing"
	"time"

	"github.com/nexssp/kernel/action"
	"github.com/nexssp/kernel/xerr"

	"github.com/nexssp/transport/thttp"
)

func TestRuntimeConfigContextRoundTrip(t *testing.T) {
	presenter := thttp.ErrorPresenter(func(context.Context, error, *xerr.AppError) any { return nil })
	want := RuntimeConfig{
		Addr:              "127.0.0.1:9090",
		ReadHeaderTimeout: 2 * time.Second,
		ActionFilter:      func(_ action.AnyAction) bool { return true },
		ErrorPresenter:    presenter,
	}
	got := runtimeConfigFromContext(WithRuntimeConfig(context.Background(), want))
	if got.Addr != want.Addr || got.ReadHeaderTimeout != want.ReadHeaderTimeout || got.ActionFilter == nil || got.ErrorPresenter == nil {
		t.Fatalf("runtime config from context = %+v, want configured values", got)
	}
}
