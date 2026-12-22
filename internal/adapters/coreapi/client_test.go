package coreapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/application"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func TestGetMonitoringsIncludesHeadersAndQuery(t *testing.T) {
	t.Parallel()

	var gotAPIKey string
	var gotInstanceCode string
	var gotLocation string
	var gotType string

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		gotAPIKey = request.Header.Get("X-API-KEY")
		gotInstanceCode = request.Header.Get("X-INSTANCE-CODE")
		gotLocation = request.URL.Query().Get("location")
		gotType = request.URL.Query().Get("type")

		if request.URL.Path != "/api/instances/monitorings" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}

		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`[{"id":"1","type":"http","target":"https://example.com","timeout":10}]`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	monitorings, err := client.GetMonitorings(context.Background(), "de-1", []monitor.Type{
		monitor.TypeHTTP,
	})
	if err != nil {
		t.Fatalf("GetMonitorings failed: %v", err)
	}

	if gotAPIKey != "secret-key" {
		t.Fatalf("expected api key secret-key, got %q", gotAPIKey)
	}
	if gotInstanceCode != "de-1" {
		t.Fatalf("expected instance code de-1, got %q", gotInstanceCode)
	}
	if gotLocation != "de-1" {
		t.Fatalf("expected location=de-1, got %q", gotLocation)
	}
	if gotType != "http" {
		t.Fatalf("expected type=http, got %q", gotType)
	}
	if len(monitorings) != 1 {
		t.Fatalf("expected 1 monitoring, got %d", len(monitorings))
	}
}

func TestClientRecordsBoundedCoreRequestTelemetry(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	telemetry := application.NewTelemetry()
	client := NewClient(server.URL, "secret-key", "de-1")
	client.SetTelemetry(telemetry)
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil {
		t.Fatal("expected Core request failure")
	}
	metric := telemetry.Snapshot().Core["get_monitorings"]
	if metric.Count != 1 || metric.Errors != 1 || metric.Duration < 0 {
		t.Fatalf("unexpected Core telemetry: %#v", metric)
	}
}

func TestClientUsesConfiguredInstancePath(t *testing.T) {
	t.Parallel()

	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("X-API-KEY") != "secret-key" || request.Header.Get("X-INSTANCE-CODE") != "de-1" {
			t.Fatalf("missing instance authentication headers")
		}
		paths = append(paths, request.URL.Path)
		if request.URL.Path == DefaultInstanceAPIBasePath+"/monitorings" {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`[]`))
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClientWithInstanceAPIPath(server.URL, "secret-key", "de-1", DefaultInstanceAPIBasePath)
	if _, err := client.GetMonitorings(context.Background(), "de-1", nil); err != nil {
		t.Fatalf("GetMonitorings failed: %v", err)
	}
	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{MonitoringID: "1", Status: monitor.StatusUp}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if err := client.PostSSLResult(context.Background(), monitor.SSLResultPayload{MonitoringID: "1", IsValid: true}); err != nil {
		t.Fatalf("PostSSLResult failed: %v", err)
	}
	if err := client.PostDomainResult(context.Background(), monitor.DomainResultPayload{MonitoringID: "1", IsValid: true}); err != nil {
		t.Fatalf("PostDomainResult failed: %v", err)
	}
	expectedPaths := []string{
		DefaultInstanceAPIBasePath + "/monitorings",
		DefaultInstanceAPIBasePath + "/monitoring-responses",
		DefaultInstanceAPIBasePath + "/ssl-results",
		DefaultInstanceAPIBasePath + "/domain-results",
	}
	if !slices.Equal(paths, expectedPaths) {
		t.Fatalf("unexpected instance paths: got %v, want %v", paths, expectedPaths)
	}
}

func TestCallbackResultsSendIdempotencyKeyWithoutChangingPayloadShape(t *testing.T) {
	t.Parallel()

	const idempotencyKey = "6f3a8bb2-8a66-4c84-91db-5166c9c291c5"
	paths := []string{
		"/api/instances/monitoring-responses",
		"/api/instances/ssl-results",
		"/api/instances/domain-results",
	}
	keys := make(map[string]string, len(paths))
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if _, ok := keys[request.URL.Path]; ok {
			t.Fatalf("unexpected duplicate callback path: %s", request.URL.Path)
		}
		keys[request.URL.Path] = request.Header.Get("Idempotency-Key")
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("decode callback payload: %v", err)
		}
		if _, ok := body["idempotency_key"]; ok {
			t.Fatalf("idempotency key must remain a header, got payload %#v", body)
		}
		assertRecentReportedAt(t, body)
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "response-1", IdempotencyKey: idempotencyKey, Status: monitor.StatusUp,
	}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if err := client.PostSSLResult(context.Background(), monitor.SSLResultPayload{
		MonitoringID: "ssl-1", IdempotencyKey: idempotencyKey, IsValid: true,
	}); err != nil {
		t.Fatalf("PostSSLResult failed: %v", err)
	}
	if err := client.PostDomainResult(context.Background(), monitor.DomainResultPayload{
		MonitoringID: "domain-1", IdempotencyKey: idempotencyKey, IsValid: true,
	}); err != nil {
		t.Fatalf("PostDomainResult failed: %v", err)
	}

	for _, path := range paths {
		if keys[path] != idempotencyKey {
			t.Fatalf("expected idempotency key %q on %s, got %q", idempotencyKey, path, keys[path])
		}
	}
}

func TestCallbackResultRetriesRefreshReportedAtWithSameIdempotencyKey(t *testing.T) {
	t.Parallel()

	const idempotencyKey = "39d4e4b3-2b2e-446c-9f79-58f6c7e35099"
	keys := make([]string, 0, 2)
	reportedAt := make([]time.Time, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		keys = append(keys, request.Header.Get("Idempotency-Key"))
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("decode callback payload: %v", err)
		}
		assertRecentReportedAt(t, body)
		value, ok := body["reported_at"].(string)
		if !ok {
			t.Fatalf("reported_at must be a string, got %#v", body["reported_at"])
		}
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatalf("parse reported_at %q: %v", value, err)
		}
		reportedAt = append(reportedAt, parsed)
		if len(keys) == 1 {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "response-1", IdempotencyKey: idempotencyKey, Status: monitor.StatusUp,
	}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if len(keys) != 2 || keys[0] != idempotencyKey || keys[1] != idempotencyKey {
		t.Fatalf("expected two attempts with same idempotency key, got %v", keys)
	}
	if len(reportedAt) != 2 || reportedAt[1].Before(reportedAt[0]) {
		t.Fatalf("retry reported_at must be non-earlier: %v", reportedAt)
	}
}

func assertRecentReportedAt(t *testing.T, body map[string]any) {
	t.Helper()
	value, ok := body["reported_at"].(string)
	if !ok {
		t.Fatalf("reported_at must be present as a string, got %#v", body["reported_at"])
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		t.Fatalf("reported_at must be RFC3339, got %q: %v", value, err)
	}
	if parsed.Location() != time.UTC || !strings.HasSuffix(value, "Z") {
		t.Fatalf("reported_at must be UTC, got %q", value)
	}
	if age := time.Since(parsed); age < 0 || age > time.Minute {
		t.Fatalf("reported_at must be recent, got %q (age %s)", value, age)
	}
}

func TestCallbackResultRetriesReuseIdempotencyKeyAfterServerError(t *testing.T) {
	t.Parallel()

	const idempotencyKey = "39d4e4b3-2b2e-446c-9f79-58f6c7e35099"
	requestCount := 0
	keys := make([]string, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		requestCount++
		keys = append(keys, request.Header.Get("Idempotency-Key"))
		if requestCount == 1 {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "response-1", IdempotencyKey: idempotencyKey, Status: monitor.StatusUp,
	}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if requestCount != 2 || len(keys) != 2 || keys[0] != idempotencyKey || keys[1] != idempotencyKey {
		t.Fatalf("expected two attempts with the same key, got count=%d keys=%v", requestCount, keys)
	}
}

func TestCallbackResultRetriesTransportTimeoutWithTheSameIdempotencyKey(t *testing.T) {
	t.Parallel()

	const idempotencyKey = "39d4e4b3-2b2e-446c-9f79-58f6c7e35099"
	attempts := 0
	keys := make([]string, 0, 2)
	client := NewClient("https://core.example.test", "secret-key", "de-1")
	client.SetHTTPClient(&http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		attempts++
		keys = append(keys, request.Header.Get("Idempotency-Key"))
		if attempts == 1 {
			return nil, context.DeadlineExceeded
		}

		return &http.Response{
			StatusCode: http.StatusNoContent,
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    request,
		}, nil
	})})

	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "response-1", IdempotencyKey: idempotencyKey, Status: monitor.StatusUp,
	}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if attempts != 2 || len(keys) != 2 || keys[0] != idempotencyKey || keys[1] != idempotencyKey {
		t.Fatalf("expected two timeout attempts with the same key, got attempts=%d keys=%v", attempts, keys)
	}
}

func TestCallbackResultDoesNotRetryClientErrors(t *testing.T) {
	t.Parallel()

	requestCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requestCount++
		writer.WriteHeader(http.StatusUnprocessableEntity)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "response-1", IdempotencyKey: "6f3a8bb2-8a66-4c84-91db-5166c9c291c5", Status: monitor.StatusUp,
	})
	if err == nil || requestCount != 1 {
		t.Fatalf("expected one client-error attempt, got err=%v count=%d", err, requestCount)
	}
}

func TestClientRejectsUnsupportedInstancePath(t *testing.T) {
	t.Parallel()

	for _, instanceAPIPath := range []string{"/api/v1/internal/instances", "/api/public"} {
		instanceAPIPath := instanceAPIPath
		t.Run(instanceAPIPath, func(t *testing.T) {
			client := NewClient("https://core.example.test", "secret-key", "de-1")
			if err := client.SetInstanceAPIPath(instanceAPIPath); err == nil {
				t.Fatal("expected non-instance path to be rejected")
			}
			client = NewClientWithInstanceAPIPath("https://core.example.test", "secret-key", "de-1", instanceAPIPath)
			if _, err := client.GetMonitorings(context.Background(), "de-1", nil); err == nil || !strings.Contains(err.Error(), "INSTANCE_API_BASE_PATH") {
				t.Fatalf("expected invalid configured path error, got %v", err)
			}
		})
	}
}

func TestGetMonitoringsWithMultipleTypesFetchesAndMerges(t *testing.T) {
	t.Parallel()

	requestedTypes := make([]string, 0)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("X-INSTANCE-CODE") != "de-1" {
			t.Fatalf("missing/invalid X-INSTANCE-CODE header: %q", request.Header.Get("X-INSTANCE-CODE"))
		}
		if request.URL.Query().Get("location") != "de-1" {
			t.Fatalf("expected location=de-1, got %q", request.URL.Query().Get("location"))
		}

		monitoringType := request.URL.Query().Get("type")
		requestedTypes = append(requestedTypes, monitoringType)

		writer.Header().Set("Content-Type", "application/json")
		switch monitoringType {
		case "http":
			_, _ = writer.Write([]byte(`[{"id":"shared","type":"http","target":"https://example.com","timeout":5},{"id":"http-only","type":"http","target":"https://example.com","timeout":5}]`))
		case "keyword":
			_, _ = writer.Write([]byte(`[{"id":"shared","type":"keyword","target":"https://example.com","timeout":5}]`))
		case "port":
			_, _ = writer.Write([]byte(`[{"id":"port-only","type":"port","target":"example.com","port":443}]`))
		default:
			t.Fatalf("unexpected type query: %q", monitoringType)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	monitorings, err := client.GetMonitorings(context.Background(), "de-1", []monitor.Type{
		monitor.TypeHTTP,
		monitor.TypeKeyword,
		monitor.TypeHTTP,
		monitor.TypePort,
	})
	if err != nil {
		t.Fatalf("GetMonitorings failed: %v", err)
	}

	if len(requestedTypes) != 3 {
		t.Fatalf("expected 3 unique type requests, got %d (%v)", len(requestedTypes), requestedTypes)
	}

	ids := make(map[string]struct{}, len(monitorings))
	for _, item := range monitorings {
		ids[item.ID] = struct{}{}
	}
	if len(ids) != 3 {
		t.Fatalf("expected 3 unique monitorings, got %d (%#v)", len(ids), ids)
	}
	if _, ok := ids["shared"]; !ok {
		t.Fatalf("expected merged result to contain shared id")
	}
	if _, ok := ids["http-only"]; !ok {
		t.Fatalf("expected merged result to contain http-only id")
	}
	if _, ok := ids["port-only"]; !ok {
		t.Fatalf("expected merged result to contain port-only id")
	}
}

func TestGetMonitoringsSupportsStringIDs(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`[{"id":"123","type":"http","target":"https://example.com","timeout":"10"}]`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	monitorings, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err != nil {
		t.Fatalf("GetMonitorings failed: %v", err)
	}
	if len(monitorings) != 1 {
		t.Fatalf("expected 1 monitoring, got %d", len(monitorings))
	}
	if monitorings[0].ID != "123" {
		t.Fatalf("expected id 123, got %s", monitorings[0].ID)
	}
	if monitorings[0].Timeout != 10 {
		t.Fatalf("expected timeout 10, got %d", monitorings[0].Timeout)
	}
}

func TestClaimAndCompleteMonitoringJobsUseLeaseContract(t *testing.T) {
	t.Parallel()

	var claim monitor.ClaimMonitoringJobsRequest
	var completion monitor.CompleteMonitoringJobRequest
	var completionKey string
	var release monitor.ReleaseMonitoringJobRequest
	var extend monitor.ExtendMonitoringJobRequest
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("X-API-KEY") != "secret-key" || request.Header.Get("X-INSTANCE-CODE") != "de-1" {
			t.Fatalf("missing Core authentication headers")
		}
		if request.Method != http.MethodPost {
			t.Fatalf("expected POST, got %s", request.Method)
		}
		switch request.URL.Path {
		case "/api/instances/monitoring-jobs/claim":
			if err := json.NewDecoder(request.Body).Decode(&claim); err != nil {
				t.Fatalf("decode claim: %v", err)
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"jobs":[{"job_id":"job-1","phase":"response","lease_expires_at":"2026-07-26T12:00:00Z","attempt":3,"idempotency_key":"key-1","monitoring":{"id":"42","type":"http","target":"https://example.com","timeout":10}}]}`))
		case "/api/instances/monitoring-jobs/job-1/complete":
			completionKey = request.Header.Get("Idempotency-Key")
			if err := json.NewDecoder(request.Body).Decode(&completion); err != nil {
				t.Fatalf("decode completion: %v", err)
			}
			writer.WriteHeader(http.StatusNoContent)
		case "/api/instances/monitoring-jobs/job-1/release":
			if err := json.NewDecoder(request.Body).Decode(&release); err != nil {
				t.Fatalf("decode release: %v", err)
			}
			writer.WriteHeader(http.StatusNoContent)
		case "/api/instances/monitoring-jobs/job-1/extend":
			if err := json.NewDecoder(request.Body).Decode(&extend); err != nil {
				t.Fatalf("decode extend: %v", err)
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(`{"lease_expires_at":"2026-07-26T12:10:00Z"}`))
		default:
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	jobs, err := client.ClaimMonitoringJobs(context.Background(), monitor.ClaimMonitoringJobsRequest{
		Location:     "de-1",
		InstanceID:   "worker-de-1-a",
		Capabilities: []string{"response", "ssl"},
		Capacity:     2,
		MaxBatchSize: 5,
	})
	if err != nil {
		t.Fatalf("ClaimMonitoringJobs failed: %v", err)
	}
	if claim.InstanceID != "worker-de-1-a" || claim.MaxBatchSize != 5 || len(jobs) != 1 {
		t.Fatalf("unexpected claim exchange: request=%#v jobs=%#v", claim, jobs)
	}
	if jobs[0].ID != "job-1" || jobs[0].Monitoring.ID != "42" || jobs[0].Attempt != 3 {
		t.Fatalf("unexpected claimed job: %#v", jobs[0])
	}

	err = client.CompleteMonitoringJob(context.Background(), "job-1", "key-1", monitor.CompleteMonitoringJobRequest{
		Attempt: 3,
		Result: monitor.JobResult{Response: &monitor.MonitoringResponsePayload{
			MonitoringID: "42", Status: monitor.StatusUp,
		}},
	})
	if err != nil {
		t.Fatalf("CompleteMonitoringJob failed: %v", err)
	}
	if completionKey != "key-1" || completion.Attempt != 3 || completion.Result.Response == nil || completion.Result.Response.MonitoringID != "42" {
		t.Fatalf("unexpected completion exchange: key=%q request=%#v", completionKey, completion)
	}

	err = client.ReleaseMonitoringJob(context.Background(), "job-1", monitor.ReleaseMonitoringJobRequest{Attempt: 3, Reason: "unsupported monitoring job"})
	if err != nil {
		t.Fatalf("ReleaseMonitoringJob failed: %v", err)
	}
	if release.Attempt != 3 || release.Reason != "unsupported monitoring job" {
		t.Fatalf("unexpected release exchange: %#v", release)
	}

	extended, err := client.ExtendMonitoringJob(context.Background(), "job-1", monitor.ExtendMonitoringJobRequest{Attempt: 3})
	if err != nil {
		t.Fatalf("ExtendMonitoringJob failed: %v", err)
	}
	if extend.Attempt != 3 || extended.LeaseExpiresAt.IsZero() {
		t.Fatalf("unexpected extend exchange: request=%#v response=%#v", extend, extended)
	}
}

func TestClaimMonitoringJobsRejectsInvalidWorkerRequest(t *testing.T) {
	t.Parallel()

	client := NewClient("https://core.example.test", "secret-key", "de-1")
	_, err := client.ClaimMonitoringJobs(context.Background(), monitor.ClaimMonitoringJobsRequest{Location: "de-1", Capacity: 1, MaxBatchSize: 1})
	if err == nil || !strings.Contains(err.Error(), "WEBGUARD_INSTANCE_ID") {
		t.Fatalf("expected missing instance id error, got %v", err)
	}
	_, err = client.ClaimMonitoringJobs(context.Background(), monitor.ClaimMonitoringJobsRequest{Location: "de-1", InstanceID: "worker", Capacity: 0, MaxBatchSize: 1})
	if err == nil || !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("expected invalid capacity error, got %v", err)
	}
}

func TestAPIKeyFileIsRereadForCredentialRotation(t *testing.T) {
	t.Parallel()

	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		keys = append(keys, request.Header.Get("X-API-KEY"))
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`[]`))
	}))
	defer server.Close()

	file, err := os.CreateTemp(t.TempDir(), "api-key")
	if err != nil {
		t.Fatalf("create API key file: %v", err)
	}
	keyPath := file.Name()
	if _, err := file.WriteString("first-key\n"); err != nil {
		t.Fatalf("write first API key: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close API key file: %v", err)
	}

	client := NewClient(server.URL, "fallback-key", "de-1")
	client.SetAPIKeyFile(keyPath)
	if _, err := client.GetMonitorings(context.Background(), "de-1", nil); err != nil {
		t.Fatalf("first GetMonitorings failed: %v", err)
	}
	if err := os.WriteFile(keyPath, []byte("rotated-key\n"), 0o600); err != nil {
		t.Fatalf("rotate API key: %v", err)
	}
	if _, err := client.GetMonitorings(context.Background(), "de-1", nil); err != nil {
		t.Fatalf("second GetMonitorings failed: %v", err)
	}
	if len(keys) != 2 || keys[0] != "first-key" || keys[1] != "rotated-key" {
		t.Fatalf("expected each request to use the current secret, got %#v", keys)
	}
}

func TestNewRequestRejectsCredentialsInCoreURL(t *testing.T) {
	t.Parallel()

	client := NewClient("https://user:secret@core.example.test", "api-key", "de-1")
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("expected credential-bearing Core URL to fail without exposing its value, got %v", err)
	}
}

func TestClientDoesNotForwardInstanceKeyAcrossOrigins(t *testing.T) {
	t.Parallel()

	var leakedKey string
	destination := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		leakedKey = request.Header.Get("X-API-KEY")
	}))
	defer destination.Close()

	core := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Redirect(writer, httptest.NewRequest(http.MethodGet, "/", nil), destination.URL+"/redirected", http.StatusTemporaryRedirect)
	}))
	defer core.Close()

	client := NewClient(core.URL, "secret-key", "de-1")
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil {
		t.Fatal("expected cross-origin Core redirect to fail")
	}
	if leakedKey != "" {
		t.Fatalf("instance API key was forwarded to the redirect destination: %q", leakedKey)
	}
}

func TestClaimMonitoringJobsRejectsOversizedResponse(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"jobs":[{},{}]}`))
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	_, err := client.ClaimMonitoringJobs(context.Background(), monitor.ClaimMonitoringJobsRequest{
		Location: "de-1", InstanceID: "worker", Capacity: 1, MaxBatchSize: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "more jobs than") {
		t.Fatalf("expected oversized claim response to be rejected, got %v", err)
	}
}

func TestPostMonitoringResponsePayloadShape(t *testing.T) {
	t.Parallel()

	var gotInstanceCode string
	var body map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/instances/monitoring-responses" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}

		gotInstanceCode = request.Header.Get("X-INSTANCE-CODE")
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID:   "42",
		Status:         monitor.StatusUnknown,
		ResponseTime:   nil,
		HTTPStatusCode: nil,
	})
	if err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}

	if gotInstanceCode != "de-1" {
		t.Fatalf("expected instance code de-1, got %q", gotInstanceCode)
	}
	if body["monitoring_id"] != "42" {
		t.Fatalf("expected monitoring_id=42, got %#v", body["monitoring_id"])
	}
	if body["status"] != "unknown" {
		t.Fatalf("expected status=unknown, got %#v", body["status"])
	}
	if value, ok := body["response_time"]; !ok || value != nil {
		t.Fatalf("expected response_time=null, got %#v", body["response_time"])
	}
	if value, ok := body["http_status_code"]; !ok || value != nil {
		t.Fatalf("expected http_status_code=null, got %#v", body["http_status_code"])
	}
}

func TestPostMonitoringResponsePayloadIncludesHTTPStatusCode(t *testing.T) {
	t.Parallel()

	var body map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/instances/monitoring-responses" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID:   "42",
		Status:         monitor.StatusDown,
		ResponseTime:   nil,
		HTTPStatusCode: intPtr(503),
	})
	if err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}

	if body["http_status_code"] != float64(503) {
		t.Fatalf("expected http_status_code=503, got %#v", body["http_status_code"])
	}
}

func TestPostMonitoringResponsePayloadIncludesExecutedCheckInterval(t *testing.T) {
	t.Parallel()

	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	interval := 900
	client := NewClient(server.URL, "secret-key", "de-1")
	err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID:         "42",
		Status:               monitor.StatusUp,
		CheckIntervalSeconds: &interval,
	})
	if err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if body["check_interval_seconds"] != float64(900) {
		t.Fatalf("expected check_interval_seconds=900, got %#v", body["check_interval_seconds"])
	}
}

func TestPostMonitoringResponsePayloadIncludesRawObservation(t *testing.T) {
	t.Parallel()

	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/instances/monitoring-responses" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	responseTime := 123.45
	statusCode := http.StatusOK
	connected := true
	client := NewClient(server.URL, "secret-key", "de-1")
	err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "42",
		Status:       monitor.StatusUp,
		Observation: &monitor.RawObservation{
			Type:           monitor.TypeHTTP,
			ObservedAt:     time.Date(2026, 8, 2, 8, 0, 0, 0, time.UTC),
			HTTPStatusCode: &statusCode,
			ResponseTime:   &responseTime,
			Connected:      &connected,
		},
	})
	if err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}

	observation, ok := body["observation"].(map[string]any)
	if !ok {
		t.Fatalf("expected observation object, got %#v", body["observation"])
	}
	if observation["type"] != string(monitor.TypeHTTP) {
		t.Fatalf("expected observation type http, got %#v", observation["type"])
	}
	if observation["http_status_code"] != float64(http.StatusOK) {
		t.Fatalf("expected observation http status 200, got %#v", observation["http_status_code"])
	}
	if observation["response_time"] != responseTime {
		t.Fatalf("expected observation response time %v, got %#v", responseTime, observation["response_time"])
	}
}

func TestPostMonitoringResponsePayloadIncludesVitalValuesAndLegacyFields(t *testing.T) {
	t.Parallel()

	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	interval, responseTime, statusCode := 60, 12.5, http.StatusOK
	transportSucceeded := true
	client := NewClient(server.URL, "secret-key", "de-1")
	err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID: "42", Status: monitor.StatusUp, ResponseTime: &responseTime,
		HTTPStatusCode: &statusCode, CheckIntervalSeconds: &interval,
		VitalValues: &monitor.VitalValues{TransportSucceeded: &transportSucceeded},
	})
	if err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if body["status"] != string(monitor.StatusUp) || body["response_time"] != responseTime || body["http_status_code"] != float64(statusCode) || body["check_interval_seconds"] != float64(interval) {
		t.Fatalf("legacy fields missing or changed: %#v", body)
	}
	vitalValues, ok := body["vital_values"].(map[string]any)
	if !ok || vitalValues["transport_succeeded"] != true || len(vitalValues) != 1 {
		t.Fatalf("unexpected vital_values shape: %#v", body["vital_values"])
	}
	if _, exists := body["observation"]; exists {
		t.Fatalf("unexpected observation in payload: %#v", body["observation"])
	}

	body = nil
	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{MonitoringID: "42", Status: monitor.StatusUnknown}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	if _, exists := body["vital_values"]; exists {
		t.Fatalf("expected vital_values omission when empty: %#v", body)
	}
}

func TestPostSSLResultPayloadShape(t *testing.T) {
	t.Parallel()

	var gotInstanceCode string
	var body map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/instances/ssl-results" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}

		gotInstanceCode = request.Header.Get("X-INSTANCE-CODE")
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	now := time.Now().UTC()
	err := client.PostSSLResult(context.Background(), monitor.SSLResultPayload{
		MonitoringID: "10",
		IsValid:      true,
		ExpiresAt:    &now,
		Issuer:       ptr("issuer"),
		IssuedAt:     &now,
	})
	if err != nil {
		t.Fatalf("PostSSLResult failed: %v", err)
	}

	if gotInstanceCode != "de-1" {
		t.Fatalf("expected instance code de-1, got %q", gotInstanceCode)
	}
	if body["monitoring_id"] != "10" {
		t.Fatalf("expected monitoring_id=10, got %#v", body["monitoring_id"])
	}
	if body["is_valid"] != true {
		t.Fatalf("expected is_valid=true, got %#v", body["is_valid"])
	}
	if body["issuer"] != "issuer" {
		t.Fatalf("expected issuer=issuer, got %#v", body["issuer"])
	}
}

func TestPostDomainResultPayloadShape(t *testing.T) {
	t.Parallel()

	var gotInstanceCode string
	var body map[string]any

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/instances/domain-results" {
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}

		gotInstanceCode = request.Header.Get("X-INSTANCE-CODE")
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("failed to decode payload: %v", err)
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	now := time.Date(2026, 4, 24, 12, 0, 0, 0, time.UTC)
	expiresAt := time.Date(2026, 7, 23, 12, 0, 0, 0, time.UTC)
	err := client.PostDomainResult(context.Background(), monitor.DomainResultPayload{
		MonitoringID: "domain-1",
		IsValid:      true,
		ExpiresAt:    &expiresAt,
		Registrar:    ptr("Example Registrar"),
		CheckedAt:    now,
	})
	if err != nil {
		t.Fatalf("PostDomainResult failed: %v", err)
	}

	if gotInstanceCode != "de-1" {
		t.Fatalf("expected instance code de-1, got %q", gotInstanceCode)
	}
	if body["monitoring_id"] != "domain-1" {
		t.Fatalf("expected monitoring_id=domain-1, got %#v", body["monitoring_id"])
	}
	if body["is_valid"] != true {
		t.Fatalf("expected is_valid=true, got %#v", body["is_valid"])
	}
	if body["registrar"] != "Example Registrar" {
		t.Fatalf("expected registrar=Example Registrar, got %#v", body["registrar"])
	}
	if body["expires_at"] != "2026-07-23T12:00:00Z" {
		t.Fatalf("expected expires_at RFC3339, got %#v", body["expires_at"])
	}
	if body["checked_at"] != "2026-04-24T12:00:00Z" {
		t.Fatalf("expected checked_at RFC3339, got %#v", body["checked_at"])
	}
}

func TestGetMonitoringsReturnsStatusError(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusUnauthorized)
		_, _ = writer.Write([]byte("unauthorized"))
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil {
		t.Fatalf("expected error")
	}

	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) {
		t.Fatalf("expected HTTPStatusError, got %T", err)
	}
	if statusErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected status 401, got %d", statusErr.StatusCode)
	}
	if statusErr.Body != "unauthorized" {
		t.Fatalf("expected body unauthorized, got %q", statusErr.Body)
	}
}

func TestGetMonitoringsRejectsOversizedResponse(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte(strings.Repeat("a", maxResponseBodyBytes+1)))
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil {
		t.Fatalf("expected oversized response error")
	}
}

func TestGetMonitoringsWithoutBaseURLFails(t *testing.T) {
	t.Parallel()

	client := NewClient("", "secret", "de-1")
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil {
		t.Fatalf("expected error for empty base URL")
	}
}

func TestGetMonitoringsWithoutLocationFails(t *testing.T) {
	t.Parallel()

	client := NewClient("https://example.com", "secret", "de-1")
	_, err := client.GetMonitorings(context.Background(), "", nil)
	if err == nil {
		t.Fatalf("expected error for empty location")
	}
}

func TestGetMonitoringsWithoutInstanceCodeFails(t *testing.T) {
	t.Parallel()

	client := NewClient("https://example.com", "secret", "")
	_, err := client.GetMonitorings(context.Background(), "de-1", nil)
	if err == nil {
		t.Fatalf("expected error for empty instance code")
	}
}

func TestGetMonitoringsLocationMustMatchInstanceCode(t *testing.T) {
	t.Parallel()

	client := NewClient("https://example.com", "secret", "de-1")
	_, err := client.GetMonitorings(context.Background(), "us-1", nil)
	if err == nil {
		t.Fatalf("expected error for location mismatch")
	}
}

func ptr(value string) *string {
	return &value
}

func intPtr(value int) *int {
	return &value
}

func TestMonitoringResponseRetryKeepsObservationTimeStable(t *testing.T) {
	t.Parallel()

	observedAt := time.Date(2026, 12, 22, 11, 49, 0, 0, time.UTC)
	observed := make([]any, 0, 2)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("decode callback payload: %v", err)
		}
		observation, ok := body["observation"].(map[string]any)
		if !ok {
			t.Fatalf("observation must be an object, got %#v", body["observation"])
		}
		observed = append(observed, observation["observed_at"])
		if len(observed) == 1 {
			writer.WriteHeader(http.StatusBadGateway)
			return
		}
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	if err := client.PostMonitoringResponse(context.Background(), monitor.MonitoringResponsePayload{
		MonitoringID:   "response-1",
		IdempotencyKey: "39d4e4b3-2b2e-446c-9f79-58f6c7e35099",
		Status:         monitor.StatusUp,
		Observation:    &monitor.RawObservation{Type: monitor.TypeHTTP, ObservedAt: observedAt},
	}); err != nil {
		t.Fatalf("PostMonitoringResponse failed: %v", err)
	}
	want := "2026-12-22T11:49:00Z"
	if len(observed) != 2 || observed[0] != want || observed[1] != want {
		t.Fatalf("observed_at must be %s on every attempt, got %v", want, observed)
	}
}

func TestSSLAndDomainCallbacksOmitObservation(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Fatalf("decode callback payload: %v", err)
		}
		if _, ok := body["observation"]; ok {
			t.Fatalf("%s must not carry observation: %#v", request.URL.Path, body)
		}
		assertRecentReportedAt(t, body)
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	client := NewClient(server.URL, "secret-key", "de-1")
	if err := client.PostSSLResult(context.Background(), monitor.SSLResultPayload{MonitoringID: "ssl-1", IsValid: true}); err != nil {
		t.Fatalf("PostSSLResult failed: %v", err)
	}
	if err := client.PostDomainResult(context.Background(), monitor.DomainResultPayload{MonitoringID: "domain-1", IsValid: true}); err != nil {
		t.Fatalf("PostDomainResult failed: %v", err)
	}
}
