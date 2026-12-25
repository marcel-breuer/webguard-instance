package runner

import (
	"sync"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

const (
	// sslHealthyRecheckInterval bounds how old a healthy certificate result can
	// get. Core reads the stored result for its daily expiry warnings.
	sslHealthyRecheckInterval = 6 * time.Hour
	// sslExpiryWatchWindow keeps certificates close to expiry on every sweep.
	sslExpiryWatchWindow = 30 * 24 * time.Hour
)

// sslCadence remembers which certificates were recently reported healthy. It is
// in memory only, so a restarted worker checks everything once. The zero value
// is ready to use.
type sslCadence struct {
	mu      sync.Mutex
	entries map[string]sslEntry
}

type sslEntry struct {
	subject string
	next    time.Time
}

// subject identifies what was checked; a changed target is a new certificate.
func sslSubject(monitoring monitor.Monitoring) string {
	return string(monitoring.Type) + "|" + monitoring.Target
}

// unseen reports whether no sweep has listed this monitoring in its current form.
func (c *sslCadence) unseen(monitoring monitor.Monitoring) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[monitoring.ID]
	return !ok || entry.subject != sslSubject(monitoring)
}

// sync adopts a sweep's list: new or changed monitorings become due and entries
// of monitorings that left the list are dropped.
func (c *sslCadence) sync(monitorings []monitor.Monitoring) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entries := make(map[string]sslEntry, len(monitorings))
	for _, monitoring := range monitorings {
		entry := c.entries[monitoring.ID]
		if subject := sslSubject(monitoring); entry.subject != subject {
			entry = sslEntry{subject: subject}
		}
		entries[monitoring.ID] = entry
	}
	c.entries = entries
}

func (c *sslCadence) due(id string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !now.Before(c.entries[id].next)
}

// expire makes the next sweep check this certificate again.
func (c *sslCadence) expire(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[id]; ok {
		entry.next = time.Time{}
		c.entries[id] = entry
	}
}

// delivered postpones the next check of a healthy certificate Core has stored.
// Invalid and soon expiring certificates stay due.
func (c *sslCadence) delivered(payload monitor.SSLResultPayload, now time.Time) {
	if !payload.IsValid || payload.ExpiresAt == nil {
		return
	}
	next := payload.ExpiresAt.Add(-sslExpiryWatchWindow)
	if latest := now.Add(sslHealthyRecheckInterval); next.After(latest) {
		next = latest
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.entries[payload.MonitoringID]; ok {
		entry.next = next
		c.entries[payload.MonitoringID] = entry
	}
}
