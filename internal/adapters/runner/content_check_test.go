package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/marcel-breuer/webguard-instance/internal/adapters/target"
	"golang.org/x/net/html"

	"github.com/marcel-breuer/webguard-instance/internal/config"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

func TestContentCheckFindsBrokenLinksWithoutForwardingCredentials(t *testing.T) {
	var mu sync.Mutex
	var pageHeaderSeen, leakedHeader bool
	linked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch request.URL.Path {
		case "/page":
			pageHeaderSeen = request.Header.Get("X-Secret") == "private" && request.Header.Get("Authorization") != ""
			_, _ = w.Write([]byte(`<a href="/broken#part">bad</a><a href="/broken">duplicate</a>`))
		case "/broken":
			if request.Header.Get("X-Secret") != "" || request.Header.Get("Authorization") != "" {
				leakedHeader = true
			}
			if request.Method == http.MethodHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer linked.Close()
	service := newTestService(nil, config.Config{AllowPrivateTargets: true}, nil)
	result := service.checkContent(context.Background(), monitor.Monitoring{ID: "content-1", Target: linked.URL + "/page", AuthUsername: "user", AuthPassword: "secret", HTTPHeaders: map[string]any{"X-Secret": "private"}})
	if !result.Succeeded || result.LinksChecked != 1 || len(result.BrokenLinks) != 1 || result.BrokenLinks[0].StatusCode == nil || *result.BrokenLinks[0].StatusCode != 404 {
		t.Fatalf("unexpected result: %#v", result)
	}
	mu.Lock()
	defer mu.Unlock()
	if !pageHeaderSeen {
		t.Fatal("monitoring credentials were not sent to the monitored URL")
	}
	if leakedHeader {
		t.Fatal("monitoring credentials leaked to a linked URL")
	}
}

func TestRunAuxiliaryDispatchesDueEnabledContentChecksOutsideMaintenance(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) { _, _ = w.Write([]byte(`<html>ok</html>`)) }))
	defer page.Close()
	failedPage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer failedPage.Close()
	client := &fakeCoreClient{contentMonitorings: []monitor.Monitoring{
		{ID: "due", Type: monitor.TypeHTTP, Target: page.URL, ContentCheckEnabled: true, ContentCheckDue: true},
		{ID: "fetch-failed", Type: monitor.TypeHTTP, Target: failedPage.URL, ContentCheckEnabled: true, ContentCheckDue: true},
		{ID: "not-due", Type: monitor.TypeHTTP, Target: page.URL, ContentCheckEnabled: true},
		{ID: "maintenance", Type: monitor.TypeHTTP, Target: page.URL, ContentCheckEnabled: true, ContentCheckDue: true, MaintenanceActive: true},
	}}
	service := newTestService(client, config.Config{WebGuardLocation: "test", QueueDefaultWorkers: 1, AllowPrivateTargets: true}, nil)
	if err := service.RunAuxiliary(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(client.postedContent) != 2 {
		t.Fatalf("unexpected content results: %#v", client.postedContent)
	}
	results := make(map[string]bool, len(client.postedContent))
	for _, result := range client.postedContent {
		results[result.MonitoringID] = result.Succeeded
	}
	if !results["due"] || results["fetch-failed"] {
		t.Fatalf("unexpected content success flags: %#v", results)
	}
}

func TestExtractContentURLsFindsMixedAndDeduplicatesFragments(t *testing.T) {
	doc, err := html.Parse(strings.NewReader(`<a href="https://example.test/a#one">1</a><a href="https://example.test/a#two">2</a><form action="http://example.test/post"></form><link rel="stylesheet" href="http://example.test/site.css">`))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://page.test/")
	links, mixed := extractContentURLs(doc, base)
	if len(links) != 1 || strings.Contains(links[0], "#") {
		t.Fatalf("unexpected links: %#v", links)
	}
	if len(mixed) != 2 || mixed[0] != "http://example.test/post" || mixed[1] != "http://example.test/site.css" {
		t.Fatalf("unexpected mixed content: %#v", mixed)
	}
}

func TestExtractContentURLsSkipsMissingAndEmptyAttributes(t *testing.T) {
	doc, err := html.Parse(strings.NewReader(`<a>missing</a><a href="">empty</a><img><img src=" "><form></form><form action=""></form>`))
	if err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse("https://page.test/path")
	links, mixed := extractContentURLs(doc, base)
	if len(links) != 0 || len(mixed) != 0 {
		t.Fatalf("expected empty attributes to be skipped, got links %#v and mixed %#v", links, mixed)
	}
}

func TestContentPageRedirectPolicyAllowsCrossOriginAndStripsMonitoringHeaders(t *testing.T) {
	pageURL, _ := url.Parse("http://page.test/path")
	redirectURL, _ := url.Parse("https://www.page.test/path")
	policy := contentPageRedirectPolicy(pageURL, map[string]string{"X-Monitor": "private"})
	request := &http.Request{URL: redirectURL, Header: http.Header{
		"X-Monitor":     []string{"private"},
		"Authorization": []string{"Basic secret"},
	}}
	if err := policy(request, []*http.Request{{}}); err != nil {
		t.Fatalf("expected cross-origin redirect to be allowed, got %v", err)
	}
	if request.Header.Get("X-Monitor") != "" || request.Header.Get("Authorization") != "" {
		t.Fatalf("monitoring credentials remained on redirected request: %#v", request.Header)
	}
}

func TestContentLinkClientAllowsCrossOriginRedirectsWithinLimit(t *testing.T) {
	client, transport := newHTTPCheckClient(target.EgressPolicy{}, contentRequestTimeout)
	defer transport.CloseIdleConnections()
	request := &http.Request{URL: &url.URL{Scheme: "https", Host: "other.test"}, Header: make(http.Header)}
	if err := client.CheckRedirect(request, []*http.Request{{URL: &url.URL{Scheme: "https", Host: "page.test"}}}); err != nil {
		t.Fatalf("expected link redirect across origins to be allowed, got %v", err)
	}
	if request.Header.Get("Authorization") != "" || request.Header.Get("X-Monitor") != "" {
		t.Fatalf("link redirect request unexpectedly carried monitoring headers: %#v", request.Header)
	}
}
