package coreapi

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

// Every new connection is a TLS handshake with Core, so concurrent workers must
// get their connections back from the idle pool.
func TestConcurrentCallbacksReuseConnections(t *testing.T) {
	t.Parallel()

	var opened atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(5 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.Start()
	defer server.Close()

	const workers, postsPerWorker = 32, 30
	client := NewClient(server.URL, "key", "de-1")
	var group sync.WaitGroup
	for range workers {
		group.Add(1)
		go func() {
			defer group.Done()
			for range postsPerWorker {
				if err := client.PostSSLResult(context.Background(), monitor.SSLResultPayload{MonitoringID: "a"}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	group.Wait()

	t.Logf("opened %d connections for %d posts", opened.Load(), workers*postsPerWorker)
	if opened.Load() > 2*workers {
		t.Fatalf("expected connections to be reused, opened %d", opened.Load())
	}
}

func TestCallbackSucceedsAfterCoreDropsIdleConnections(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()

	client := NewClient(server.URL, "key", "de-1")
	for range 3 {
		if err := client.PostSSLResult(context.Background(), monitor.SSLResultPayload{MonitoringID: "a", IdempotencyKey: "k"}); err != nil {
			t.Fatal(err)
		}
		server.CloseClientConnections()
	}
}
