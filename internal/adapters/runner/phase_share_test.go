package runner

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/config"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

func TestAuxiliaryPhasesUseOnlyAShareOfTheWorkers(t *testing.T) {
	t.Parallel()

	for workers, want := range map[int]int32{1: 1, 3: 1, 12: 4} {
		monitorings := make([]monitor.Monitoring, 24)
		for i := range monitorings {
			monitorings[i] = monitor.Monitoring{ID: fmt.Sprint(i), Type: monitor.TypeHTTP}
		}
		service := NewWithTelemetry(&fakeCoreClient{sslMonitorings: monitorings}, config.Config{WebGuardLocation: "de-1", QueueDefaultWorkers: workers}, nil, nil)
		var running, peak atomic.Int32
		service.executors = newExecutorRegistry(functionExecutor{phase: PhaseSSL, monitoringTypes: []monitor.Type{monitor.TypeHTTP}, execute: func(context.Context, monitor.Monitoring) Execution {
			now := running.Add(1)
			for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
			}
			time.Sleep(5 * time.Millisecond)
			running.Add(-1)
			return Execution{}
		}})

		if err := service.runSSL(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := peak.Load(); got != want {
			t.Errorf("workers=%d: expected %d concurrent SSL checks, got %d", workers, want, got)
		}
	}
}
