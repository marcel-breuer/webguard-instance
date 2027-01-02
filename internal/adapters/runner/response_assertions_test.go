package runner

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marcel-breuer/webguard-instance/internal/config"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

func assertion(source, path, operator, value string) monitor.ResponseAssertion {
	return monitor.ResponseAssertion{Source: source, Path: path, Operator: operator, Value: json.RawMessage(value)}
}

func TestEvaluateResponseAssertions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		assertions []monitor.ResponseAssertion
		body       string
		headers    http.Header
		passed     bool
		failed     int
	}{
		{name: "json array numeric segment", assertions: []monitor.ResponseAssertion{assertion("json", "data.items.0.status", "equals", `"ready"`)}, body: `{"data":{"items":[{"status":"ready"}]}}`, passed: true, failed: -1},
		{name: "json scalar and null text", assertions: []monitor.ResponseAssertion{assertion("json", "number", "greater_than", `"9"`), assertion("json", "enabled", "equals", `"true"`), assertion("json", "missingValue", "equals", `"null"`)}, body: `{"number":10,"enabled":true,"missingValue":null}`, passed: true, failed: -1},
		{name: "explicit null value", assertions: []monitor.ResponseAssertion{assertion("json", "value", "equals", `null`)}, body: `{"value":null}`, passed: true, failed: -1},
		{name: "array contains element equality", assertions: []monitor.ResponseAssertion{assertion("json", "items", "contains", `"two"`)}, body: `{"items":["one","two"]}`, passed: true, failed: -1},
		{name: "string contains substring", assertions: []monitor.ResponseAssertion{assertion("json", "message", "contains", `"ell"`)}, body: `{"message":"hello"}`, passed: true, failed: -1},
		{name: "numeric operator accepts numeric string", assertions: []monitor.ResponseAssertion{assertion("json", "number", "less_than", `"5"`)}, body: `{"number":"3"}`, passed: true, failed: -1},
		{name: "numeric string and header values", assertions: []monitor.ResponseAssertion{assertion("json", "number", "greater_than", `"99"`), assertion("header", "X-RateLimit-Remaining", "greater_than", `"99"`)}, body: `{"number":"100"}`, headers: http.Header{"X-RateLimit-Remaining": {"100"}}, passed: true, failed: -1},
		{name: "precise large number comparison", assertions: []monitor.ResponseAssertion{assertion("json", "number", "greater_than", `"9007199254740992"`)}, body: `{"number":9007199254740993}`, passed: true, failed: -1},
		{name: "rejects non-finite numeric text", assertions: []monitor.ResponseAssertion{assertion("header", "X-Number", "greater_than", `"0"`)}, headers: http.Header{"X-Number": {"NaN"}}, failed: 0},
		{name: "rejects infinity numeric text", assertions: []monitor.ResponseAssertion{assertion("header", "X-Number", "less_than", `"1"`)}, headers: http.Header{"X-Number": {"Inf"}}, failed: 0},
		{name: "rejects oversized exponent", assertions: []monitor.ResponseAssertion{assertion("json", "number", "greater_than", `"1"`)}, body: `{"number":1e1000000000}`, failed: 0},
		{name: "unknown source fails evaluation", assertions: []monitor.ResponseAssertion{assertion("body", "value", "equals", `"x"`)}, body: `{"value":"x"}`, failed: 0},
		{name: "unknown operator fails evaluation", assertions: []monitor.ResponseAssertion{assertion("json", "value", "matches", `"x"`)}, body: `{"value":"x"}`, failed: 0},
		{name: "non-string assertion value fails evaluation", assertions: []monitor.ResponseAssertion{{Source: "json", Path: "value", Operator: "equals", Value: json.RawMessage(`42`)}}, body: `{"value":"42"}`, failed: 0},
		{name: "header name insensitive and values joined", assertions: []monitor.ResponseAssertion{assertion("header", "x-check", "equals", `"one, two"`)}, headers: http.Header{"X-Check": {"one", "two"}}, passed: true, failed: -1},
		{name: "non JSON fails not exists", assertions: []monitor.ResponseAssertion{assertion("json", "missing", "not_exists", "")}, body: "plain text", failed: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			passed, failed := evaluateResponseAssertions(tc.assertions, tc.body, tc.headers)
			if passed != tc.passed || failed != tc.failed {
				t.Fatalf("got passed=%t failed=%d, want passed=%t failed=%d", passed, failed, tc.passed, tc.failed)
			}
		})
	}
}

func TestEvaluateResponseAssertionsLimitsEvaluationToTen(t *testing.T) {
	t.Parallel()
	assertions := make([]monitor.ResponseAssertion, 10, 11)
	for index := range assertions {
		assertions[index] = assertion("json", "value", "equals", `"ok"`)
	}
	assertions = append(assertions, assertion("invalid", "value", "equals", `"ok"`))
	if passed, failed := evaluateResponseAssertions(assertions, `{"value":"ok"}`, nil); !passed || failed != -1 {
		t.Fatalf("got passed=%t failed=%d, want passed=true failed=-1", passed, failed)
	}
}

func TestObserveHTTPMonitoringReportsAssertionResultWithoutResponseValues(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Add("X-Check", "first")
		writer.Header().Add("X-Check", "second")
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"status":"wrong","secret":"do-not-send"}`)
	}))
	defer server.Close()

	r := newTestService(nil, config.Config{AllowPrivateTargets: true}, log.New(io.Discard, "", 0))
	status, _, _, observation := r.observeHTTPMonitoring(context.Background(), monitor.Monitoring{
		Type: monitor.TypeHTTP, Target: server.URL, Timeout: 2, HTTPMethod: monitor.HTTPMethodGet,
		ResponseAssertions: []monitor.ResponseAssertion{
			assertion("header", "x-check", "equals", `"first, second"`),
			assertion("json", "status", "equals", `"ready"`),
		},
	})
	if status != monitor.StatusDown || observation.AssertionsPassed == nil || *observation.AssertionsPassed || observation.FailedAssertion == nil || *observation.FailedAssertion != 1 {
		t.Fatalf("unexpected assertion result: status=%s observation=%+v", status, observation)
	}
	encoded, err := json.Marshal(observation)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) == "" || containsAny(string(encoded), "do-not-send", "wrong", "first, second") {
		t.Fatalf("observation leaked response values: %s", encoded)
	}
}

func containsAny(value string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(value, needle) {
			return true
		}
	}
	return false
}
