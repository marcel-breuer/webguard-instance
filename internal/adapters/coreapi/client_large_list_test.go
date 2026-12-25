package coreapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

func serveList(t *testing.T, items int) *Client {
	t.Helper()
	entries := make([]string, items)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"id":"%d","type":"http","target":"https://example.test/%s"}`, i, strings.Repeat("x", 760))
	}
	body := "[" + strings.Join(entries, ",") + "]"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return NewClient(server.URL, "key", "de-1")
}

func TestGetMonitoringsAcceptsListsOverFourMiB(t *testing.T) {
	for _, items := range []int{10000, 30000} {
		client := serveList(t, items)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		start := time.Now()
		monitorings, err := client.GetMonitorings(context.Background(), "de-1", nil)
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		if err != nil || len(monitorings) != items {
			t.Fatalf("expected %d monitorings, got %d: %v", items, len(monitorings), err)
		}
		t.Logf("items=%d duration=%s allocated=%dMB", items, elapsed, (after.TotalAlloc-before.TotalAlloc)>>20)
	}
}

func TestGetMonitoringsStillBoundsTheList(t *testing.T) {
	t.Parallel()

	client := serveList(t, 45000)
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected the size limit error, got %v", err)
	}
}
