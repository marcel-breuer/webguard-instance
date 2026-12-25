package runner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/config"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

type sslHarness struct {
	now      time.Time
	client   *fakeCoreClient
	service  *MonitoringService
	validFor time.Duration
	invalid  bool
	down     bool
}

func newSSLHarness(monitorings ...monitor.Monitoring) *sslHarness {
	h := &sslHarness{
		now:      time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC),
		client:   &fakeCoreClient{},
		validFor: 90 * 24 * time.Hour,
	}
	h.set(monitorings...)
	h.restart()
	return h
}

func (h *sslHarness) set(monitorings ...monitor.Monitoring) {
	h.client.responseMonitorings = monitorings
	h.client.sslMonitorings = monitorings
}

// restart builds a fresh service, as after a worker restart.
func (h *sslHarness) restart() {
	h.service = NewWithTelemetry(h.client, config.Config{WebGuardLocation: "de-1", QueueDefaultWorkers: 1}, nil, nil)
	h.service.now = func() time.Time { return h.now }
	h.service.executors = newExecutorRegistry(
		functionExecutor{phase: PhaseResponse, monitoringTypes: []monitor.Type{monitor.TypeHTTP, monitor.TypePing}, execute: func(_ context.Context, m monitor.Monitoring) Execution {
			status := monitor.StatusUp
			if h.down {
				status = monitor.StatusDown
			}
			return responseExecution(m.ID, status, nil, nil)
		}},
		functionExecutor{phase: PhaseSSL, monitoringTypes: []monitor.Type{monitor.TypeHTTP}, execute: func(_ context.Context, m monitor.Monitoring) Execution {
			expires := h.now.Add(h.validFor)
			return Execution{SSL: &monitor.SSLResultPayload{MonitoringID: m.ID, IsValid: !h.invalid, ExpiresAt: &expires}}
		}},
	)
}

// tick runs one scheduler minute and reports how many SSL results it posted.
func (h *sslHarness) tick(t *testing.T, after time.Duration) int {
	t.Helper()
	h.now = h.now.Add(after)
	before := len(h.client.snapshotPostedSSL())
	if err := h.service.RunResponse(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.service.RunAuxiliary(context.Background()); err != nil {
		t.Fatal(err)
	}
	return len(h.client.snapshotPostedSSL()) - before
}

func checkedHTTP(id string) monitor.Monitoring {
	last := time.Date(2026, 8, 20, 11, 59, 0, 0, time.UTC)
	return monitor.Monitoring{ID: id, Type: monitor.TypeHTTP, Target: "https://example.test", CheckIntervalSeconds: 60, LastResponseAt: &last}
}

func expectPosts(t *testing.T, step string, got, want int) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: expected %d SSL results, got %d", step, want, got)
	}
}

func TestHealthyCertificateIsRecheckedEverySixHours(t *testing.T) {
	t.Parallel()
	h := newSSLHarness(checkedHTTP("a"))
	expectPosts(t, "first run", h.tick(t, 0), 1)
	expectPosts(t, "five minutes later", h.tick(t, 5*time.Minute), 0)
	expectPosts(t, "five hours later", h.tick(t, 5*time.Hour), 0)
	expectPosts(t, "after six hours", h.tick(t, time.Hour), 1)
}

func TestProblemCertificatesKeepTheShortCadence(t *testing.T) {
	t.Parallel()
	invalid := newSSLHarness(checkedHTTP("a"))
	invalid.invalid = true
	expiring := newSSLHarness(checkedHTTP("a"))
	expiring.validFor = 29 * 24 * time.Hour
	for _, h := range []*sslHarness{invalid, expiring} {
		expectPosts(t, "first run", h.tick(t, 0), 1)
		expectPosts(t, "next sweep", h.tick(t, 5*time.Minute), 1)
	}
}

func TestCertificateEnteringTheExpiryWindowIsRecheckedOnTime(t *testing.T) {
	t.Parallel()
	h := newSSLHarness(checkedHTTP("a"))
	h.validFor = sslExpiryWatchWindow + time.Hour
	expectPosts(t, "first run", h.tick(t, 0), 1)
	expectPosts(t, "window reached", h.tick(t, time.Hour), 1)
}

func TestNewMonitoringIsCheckedOnTheNextTick(t *testing.T) {
	t.Parallel()
	h := newSSLHarness(checkedHTTP("a"))
	expectPosts(t, "first run", h.tick(t, 0), 1)
	h.set(checkedHTTP("a"), checkedHTTP("b"))
	posted := h.tick(t, time.Minute)
	expectPosts(t, "one minute later", posted, 1)
}

func TestChangedOrResetMonitoringIsRechecked(t *testing.T) {
	t.Parallel()
	retargeted := checkedHTTP("a")
	retargeted.Target = "https://other.test"
	reset := checkedHTTP("a")
	reset.LastResponseAt = nil

	h := newSSLHarness(checkedHTTP("a"))
	expectPosts(t, "first run", h.tick(t, 0), 1)
	h.set(retargeted)
	expectPosts(t, "new target", h.tick(t, time.Minute), 1)
	h.set(reset)
	expectPosts(t, "results reset", h.tick(t, 5*time.Minute), 1)
}

func TestFailedResponseCheckRechecksTheCertificate(t *testing.T) {
	t.Parallel()
	h := newSSLHarness(checkedHTTP("a"))
	expectPosts(t, "first run", h.tick(t, 0), 1)
	h.down = true
	expectPosts(t, "down", h.tick(t, 5*time.Minute), 1)
}

func TestUndeliveredSSLResultIsSentAgain(t *testing.T) {
	t.Parallel()
	h := newSSLHarness(checkedHTTP("a"))
	h.client.sslPostErr = errors.New("core unavailable")
	expectPosts(t, "failed post", h.tick(t, 0), 1)
	expectPosts(t, "no extra sweep while Core is down", h.tick(t, time.Minute), 0)
	h.client.sslPostErr = nil
	expectPosts(t, "next sweep", h.tick(t, 4*time.Minute), 1)
}

func TestRestartedWorkerChecksEveryCertificate(t *testing.T) {
	t.Parallel()
	h := newSSLHarness(checkedHTTP("a"), checkedHTTP("b"))
	expectPosts(t, "first run", h.tick(t, 0), 2)
	h.restart()
	expectPosts(t, "after restart", h.tick(t, time.Minute), 2)
}

func TestMaintenanceDoesNotCountAsChecked(t *testing.T) {
	t.Parallel()
	paused := checkedHTTP("a")
	paused.MaintenanceActive = true
	h := newSSLHarness(paused)
	expectPosts(t, "in maintenance", h.tick(t, 0), 0)
	h.set(checkedHTTP("a"))
	expectPosts(t, "after maintenance", h.tick(t, 5*time.Minute), 1)
}
