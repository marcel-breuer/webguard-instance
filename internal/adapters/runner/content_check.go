package runner

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"

	"github.com/marcel-breuer/webguard-instance/internal/adapters/target"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

const (
	contentPageLimit      = 2 << 20
	contentLinkLimit      = 100
	contentResultLimit    = 50
	contentConcurrency    = 5
	contentRequestTimeout = 10 * time.Second
)

func (r *MonitoringService) checkContent(ctx context.Context, monitoring monitor.Monitoring) monitor.ContentResultPayload {
	result := monitor.ContentResultPayload{MonitoringID: monitoring.ID, CheckedAt: r.now().UTC(), BrokenLinks: []monitor.BrokenLink{}, MixedContent: []string{}}
	pageURL, err := target.HTTPURL(monitoring.Target, r.egressPolicy())
	if err != nil {
		return result
	}
	client, transport := newHTTPCheckClient(r.egressPolicy(), contentRequestTimeout)
	defer transport.CloseIdleConnections()
	pageCtx, cancel := context.WithTimeout(ctx, contentRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(pageCtx, http.MethodGet, pageURL.String(), nil)
	if err != nil {
		return result
	}
	requestHeaders := make(map[string]string)
	if headers, ok := monitoring.HTTPHeaders.(map[string]any); ok {
		for name, value := range headers {
			if text, ok := value.(string); ok {
				requestHeaders[name] = text
			}
		}
	} else if headers, ok := monitoring.HTTPHeaders.(map[string]string); ok {
		for name, value := range headers {
			requestHeaders[name] = value
		}
	}
	if len(requestHeaders) > fixedHTTPMaxRequestHeaders || headerBytes(requestHeaders) > fixedHTTPMaxRequestHeaderBytes {
		return result
	}
	for name, value := range requestHeaders {
		request.Header.Set(name, value)
	}
	if monitoring.AuthUsername != "" || monitoring.AuthPassword != "" {
		request.SetBasicAuth(monitoring.AuthUsername, monitoring.AuthPassword)
	}
	client.CheckRedirect = contentPageRedirectPolicy(pageURL, requestHeaders)
	response, err := client.Do(request)
	if err != nil {
		return result
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, contentPageLimit+1))
	if err != nil || len(body) > contentPageLimit || response.StatusCode >= http.StatusBadRequest {
		return result
	}
	result.Succeeded = true
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		result.Succeeded = false
		return result
	}
	links, mixed := extractContentURLs(doc, response.Request.URL)
	result.MixedContent = mixed
	result.LinksChecked = len(links)
	linkClient, linkTransport := newHTTPCheckClient(r.egressPolicy(), contentRequestTimeout)
	defer linkTransport.CloseIdleConnections()
	result.BrokenLinks = checkContentLinks(ctx, linkClient, links)
	return result
}

func contentPageRedirectPolicy(pageURL *url.URL, requestHeaders map[string]string) func(*http.Request, []*http.Request) error {
	return func(request *http.Request, via []*http.Request) error {
		if len(via) >= fixedHTTPMaxRedirects {
			return fmt.Errorf("stopped after %d redirects", fixedHTTPMaxRedirects)
		}
		if request.URL.Scheme+"://"+request.URL.Host != pageURL.Scheme+"://"+pageURL.Host {
			for name := range requestHeaders {
				request.Header.Del(name)
			}
			request.Header.Del("Authorization")
		}
		return nil
	}
}

func extractContentURLs(doc *html.Node, base *url.URL) ([]string, []string) {
	links := make([]string, 0, contentLinkLimit)
	linkSeen := make(map[string]struct{})
	mixed := make([]string, 0, contentResultLimit)
	mixedSeen := make(map[string]struct{})
	add := func(raw string, linkCheck, mixedEligible bool) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		resolved := base.ResolveReference(u)
		if resolved.Scheme != "http" && resolved.Scheme != "https" {
			return
		}
		if mixedEligible && base.Scheme == "https" && resolved.Scheme == "http" {
			resolved.Fragment = ""
			value := resolved.String()
			if len(value) <= 2048 {
				if _, ok := mixedSeen[value]; !ok && len(mixed) < contentResultLimit {
					mixedSeen[value] = struct{}{}
					mixed = append(mixed, value)
				}
			}
		}
		if linkCheck {
			resolved.Fragment = ""
			value := resolved.String()
			if len(value) <= 2048 {
				if _, ok := linkSeen[value]; !ok && len(links) < contentLinkLimit {
					linkSeen[value] = struct{}{}
					links = append(links, value)
				}
			}
		}
	}
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.ElementNode {
			attrs := make(map[string]string, len(node.Attr))
			for _, a := range node.Attr {
				attrs[strings.ToLower(a.Key)] = a.Val
			}
			switch strings.ToLower(node.Data) {
			case "a":
				add(attrs["href"], true, false)
			case "img", "script", "iframe", "audio", "video", "source":
				add(attrs["src"], false, true)
			case "link":
				relStylesheet := false
				for _, rel := range strings.Fields(strings.ToLower(attrs["rel"])) {
					if rel == "stylesheet" {
						relStylesheet = true
						break
					}
				}
				if relStylesheet {
					add(attrs["href"], false, true)
				}
			case "form":
				add(attrs["action"], false, true)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
	}
	walk(doc)
	return links, mixed
}

func checkContentLinks(ctx context.Context, client *http.Client, links []string) []monitor.BrokenLink {
	results := make([]monitor.BrokenLink, 0, contentResultLimit)
	jobs := make(chan string)
	var mu sync.Mutex
	var workers sync.WaitGroup
	for i := 0; i < contentConcurrency; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for link := range jobs {
				broken := checkContentLink(ctx, client, link)
				if broken != nil {
					mu.Lock()
					if len(results) < contentResultLimit {
						results = append(results, *broken)
					}
					mu.Unlock()
				}
			}
		}()
	}
	for _, link := range links {
		jobs <- link
	}
	close(jobs)
	workers.Wait()
	return results
}

func checkContentLink(ctx context.Context, client *http.Client, link string) *monitor.BrokenLink {
	check := func(method string) (*http.Response, error) {
		requestCtx, cancel := context.WithTimeout(ctx, contentRequestTimeout)
		defer cancel()
		request, err := http.NewRequestWithContext(requestCtx, method, link, nil)
		if err != nil {
			return nil, err
		}
		return client.Do(request)
	}
	response, err := check(http.MethodHead)
	if err != nil {
		return &monitor.BrokenLink{URL: link}
	}
	if response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusMethodNotAllowed || response.StatusCode == http.StatusNotImplemented {
		response.Body.Close()
		response, err = check(http.MethodGet)
		if err != nil {
			return &monitor.BrokenLink{URL: link}
		}
	}
	defer response.Body.Close()
	code := response.StatusCode
	if code >= http.StatusBadRequest && code != http.StatusUnauthorized && code != http.StatusForbidden && code != http.StatusTooManyRequests {
		return &monitor.BrokenLink{URL: link, StatusCode: &code}
	}
	return nil
}
