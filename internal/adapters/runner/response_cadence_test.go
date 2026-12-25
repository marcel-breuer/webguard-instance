package runner

import (
	"testing"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

func TestResponseDueImmediatelyWhenNoLocationResultExists(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	for _, interval := range []int{60, 300, 600, 900, 1800, 3600} {
		monitoring := monitor.Monitoring{ID: "website", CheckIntervalSeconds: interval}
		if !responseDue(monitoring, now) {
			t.Errorf("expected first response to be due immediately for interval %d seconds", interval)
		}
	}
}

func TestResponseDueUsesLastResponseAndSelectedInterval(t *testing.T) {
	t.Parallel()

	lastResponseAt := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	for _, interval := range []int{60, 300, 600, 900, 1800, 3600} {
		monitoring := monitor.Monitoring{
			ID:                   "website",
			CheckIntervalSeconds: interval,
			LastResponseAt:       &lastResponseAt,
		}
		intervalDuration := time.Duration(interval) * time.Second

		if responseDue(monitoring, lastResponseAt.Add(intervalDuration-responseCadenceSlack-time.Nanosecond)) {
			t.Errorf("interval %d seconds became due before the full selected interval", interval)
		}
		if !responseDue(monitoring, lastResponseAt.Add(intervalDuration-responseCadenceSlack)) {
			t.Errorf("interval %d seconds was not due at the selected interval", interval)
		}
	}
}

func TestResponseCadencePreventsDuplicateStartsPerLocation(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	monitoring := monitor.Monitoring{ID: "website-1", CheckIntervalSeconds: 900}
	cadence := newResponseCadence()

	if !cadence.tryStart(monitoring, "de-1", now) {
		t.Fatal("expected first response check to start immediately")
	}
	if cadence.tryStart(monitoring, "de-1", now) {
		t.Fatal("expected duplicate response check for the same location to be rejected")
	}
	if !cadence.tryStart(monitoring, "us-1", now) {
		t.Fatal("expected a location with no prior response to start independently")
	}
	if cadence.tryStart(monitoring, "de-1", now.Add(15*time.Minute-responseCadenceSlack-time.Nanosecond)) {
		t.Fatal("expected response check before the selected interval to be rejected")
	}
	if !cadence.tryStart(monitoring, "de-1", now.Add(15*time.Minute)) {
		t.Fatal("expected response check at the selected interval")
	}
}

func TestResponseCadencePruneDropsOnlyExpiredStarts(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	cadence := newResponseCadence()
	minute := monitor.Monitoring{ID: "deleted-minute", CheckIntervalSeconds: 60}
	hourly := monitor.Monitoring{ID: "hourly", CheckIntervalSeconds: 3600}
	if !cadence.tryStart(minute, "de-1", now) || !cadence.tryStart(hourly, "de-1", now) {
		t.Fatal("expected both initial starts to be accepted")
	}

	cadence.prune(now.Add(2*time.Minute - time.Nanosecond))
	if len(cadence.starts) != 2 {
		t.Fatalf("expected entries within their retention window to remain, got %d", len(cadence.starts))
	}

	cadence.prune(now.Add(2 * time.Minute))
	if _, ok := cadence.starts["deleted-minute:de-1"]; ok {
		t.Fatal("expected the expired one-minute entry to be pruned")
	}
	if _, ok := cadence.starts["hourly:de-1"]; !ok {
		t.Fatal("expected the hourly entry to survive pruning")
	}
	if cadence.tryStart(hourly, "de-1", now.Add(2*time.Minute)) {
		t.Fatal("expected the retained hourly entry to keep rejecting early starts")
	}

	cadence.prune(now.Add(2 * time.Hour))
	if len(cadence.starts) != 0 {
		t.Fatalf("expected every entry to be pruned after twice its interval, got %d", len(cadence.starts))
	}
}

func TestResponseCheckIntervalKeepsLegacyFiveMinuteDefault(t *testing.T) {
	t.Parallel()

	for _, intervalSeconds := range []int{0, 30, 59} {
		if got := responseCheckInterval(monitor.Monitoring{CheckIntervalSeconds: intervalSeconds}); got != 5*time.Minute {
			t.Errorf("expected legacy 5-minute interval for %d seconds, got %s", intervalSeconds, got)
		}
	}
}

// Ticks are a minute apart, but the list fetch before each dispatch takes a
// slightly different time, so "now" is often a few milliseconds short.
func TestOneMinuteMonitoringRunsOnEveryTickDespiteFetchJitter(t *testing.T) {
	t.Parallel()

	tick := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	cadence := newResponseCadence()
	monitoring := monitor.Monitoring{ID: "website", CheckIntervalSeconds: 60}
	checks := 0
	for i := range 60 {
		jitter := time.Duration((i*37)%101) * time.Millisecond
		now := tick.Add(time.Duration(i)*time.Minute + 2400*time.Millisecond + jitter)
		if cadence.tryStart(monitoring, "de-1", now) {
			checks++
			last := now.Truncate(time.Second)
			monitoring.LastResponseAt = &last
		}
	}
	if checks != 60 {
		t.Fatalf("expected a check on each of 60 ticks, got %d", checks)
	}
}
