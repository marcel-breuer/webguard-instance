package runner

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marcel-breuer/webguard-instance/internal/config"
	"github.com/marcel-breuer/webguard-instance/internal/domain/monitor"
)

func assertVitalValues(t *testing.T, got, want *monitor.VitalValues) {
	t.Helper()
	if got == nil || want == nil {
		if got != want {
			t.Fatalf("vital_values = %#v, want %#v", got, want)
		}
		return
	}
	if (got.TransportSucceeded == nil) != (want.TransportSucceeded == nil) || (got.TransportSucceeded != nil && *got.TransportSucceeded != *want.TransportSucceeded) ||
		(got.ConnectionSucceeded == nil) != (want.ConnectionSucceeded == nil) || (got.ConnectionSucceeded != nil && *got.ConnectionSucceeded != *want.ConnectionSucceeded) ||
		(got.FailureReason == nil) != (want.FailureReason == nil) || (got.FailureReason != nil && *got.FailureReason != *want.FailureReason) ||
		!slices.Equal(got.ObservedValues, want.ObservedValues) {
		t.Fatalf("vital_values = %#v, want %#v", got, want)
	}
}

func TestVitalValuesHTTPAndKeyword(t *testing.T) {
	for _, test := range []struct {
		name             string
		typeOf           monitor.Type
		code             int
		body             string
		err              error
		wantStatus       monitor.Status
		want             monitor.VitalValues
		wantResponseTime bool
	}{
		{name: "http up", typeOf: monitor.TypeHTTP, code: http.StatusOK, wantStatus: monitor.StatusUp, want: monitor.VitalValues{TransportSucceeded: boolPointer(true)}, wantResponseTime: true},
		{name: "http non 2xx", typeOf: monitor.TypeHTTP, code: http.StatusServiceUnavailable, wantStatus: monitor.StatusDown, want: monitor.VitalValues{TransportSucceeded: boolPointer(true)}},
		{name: "http transport error", typeOf: monitor.TypeHTTP, err: errors.New("private error"), wantStatus: monitor.StatusDown, want: monitor.VitalValues{TransportSucceeded: boolPointer(false), FailureReason: stringPointer("http_transport_error")}},
		{name: "keyword up", typeOf: monitor.TypeKeyword, code: http.StatusOK, body: "needle", wantStatus: monitor.StatusUp, want: monitor.VitalValues{TransportSucceeded: boolPointer(true)}, wantResponseTime: true},
		{name: "keyword transport error", typeOf: monitor.TypeKeyword, err: errors.New("private error"), wantStatus: monitor.StatusDown, want: monitor.VitalValues{TransportSucceeded: boolPointer(false), FailureReason: stringPointer("http_transport_error")}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newTestService(nil, config.Config{AllowPrivateTargets: true}, log.New(io.Discard, "", 0))
			r.httpChecker = HTTPCheckFunc(func(context.Context, monitor.Monitoring) (int, string, time.Duration, error) {
				return test.code, test.body, time.Millisecond, test.err
			})
			var execution Execution
			if test.typeOf == monitor.TypeHTTP {
				execution = r.executeHTTP(context.Background(), monitor.Monitoring{Type: test.typeOf})
			} else {
				execution = r.executeKeyword(context.Background(), monitor.Monitoring{Type: test.typeOf, Keyword: "needle"})
			}
			if execution.Response.Status != test.wantStatus {
				t.Fatalf("status = %s, want %s", execution.Response.Status, test.wantStatus)
			}
			assertVitalValues(t, execution.Response.VitalValues, &test.want)
			if (execution.Response.ResponseTime != nil) != test.wantResponseTime {
				t.Fatalf("response_time = %v, want present %t", execution.Response.ResponseTime, test.wantResponseTime)
			}
		})
	}
}

func TestVitalValuesPingAndPort(t *testing.T) {
	// This test changes the package ping resolver, so it must not run in parallel.
	stubPingResolver(t, map[string][]netip.Addr{"example.com": {netip.MustParseAddr("93.184.216.34")}})
	r := newTestService(nil, config.Config{AllowPrivateTargets: true}, log.New(io.Discard, "", 0))
	r.pingExecutor = func(context.Context, string, int) ([]byte, error) { return []byte("time=1 ms"), nil }
	ping := r.executePing(context.Background(), monitor.Monitoring{Type: monitor.TypePing, Target: "example.com"})
	assertVitalValues(t, ping.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(true)})
	r.pingExecutor = func(context.Context, string, int) ([]byte, error) { return nil, errors.New("private error") }
	ping = r.executePing(context.Background(), monitor.Monitoring{Type: monitor.TypePing, Target: "8.8.8.8"})
	assertVitalValues(t, ping.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(false), FailureReason: stringPointer("ping_failed")})
	badPing := r.executePing(context.Background(), monitor.Monitoring{Type: monitor.TypePing})
	assertVitalValues(t, badPing.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(false), FailureReason: stringPointer("invalid_target")})
	rejected := r.executePing(context.Background(), monitor.Monitoring{Type: monitor.TypePing, Target: "rebind.example.com"})
	assertVitalValues(t, rejected.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(false), FailureReason: stringPointer("target_rejected")})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	_, port, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	portNumber, _ := strconv.Atoi(port)
	portSuccess := r.executePort(context.Background(), monitor.Monitoring{Type: monitor.TypePort, Target: "127.0.0.1", Port: portNumber})
	assertVitalValues(t, portSuccess.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(true)})
	portFail := r.executePort(context.Background(), monitor.Monitoring{Type: monitor.TypePort, Target: "127.0.0.1", Port: 1})
	assertVitalValues(t, portFail.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(false), FailureReason: stringPointer("connection_failed")})
	invalidPort := r.executePort(context.Background(), monitor.Monitoring{Type: monitor.TypePort, Target: "127.0.0.1"})
	assertVitalValues(t, invalidPort.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(false), FailureReason: stringPointer("invalid_port")})
	invalidTarget := r.executePort(context.Background(), monitor.Monitoring{Type: monitor.TypePort, Port: 80})
	assertVitalValues(t, invalidTarget.Response.VitalValues, &monitor.VitalValues{ConnectionSucceeded: boolPointer(false), FailureReason: stringPointer("invalid_target")})
}

func TestVitalValuesDNSAndLimits(t *testing.T) {
	checker := NewDNSRecordChecker(&staticDNSRecordResolver{values: []string{"192.0.2.1"}}, nil)
	status, _, observation := checker.Observe(context.Background(), monitor.Monitoring{Type: monitor.TypeDNSRecord, Target: "example.com", DNSRecordType: "A", DNSExpectedValues: []string{"192.0.2.1"}})
	if status != monitor.StatusUp {
		t.Fatalf("DNS status = %s", status)
	}
	execution := responseExecutionWithObservation("id", status, nil, nil, &observation)
	assertVitalValues(t, execution.Response.VitalValues, &monitor.VitalValues{ObservedValues: []string{"192.0.2.1"}})
	failed := NewDNSRecordChecker(&staticDNSRecordResolver{err: errors.New("private error")}, nil)
	_, _, observation = failed.Observe(context.Background(), monitor.Monitoring{Type: monitor.TypeDNSRecord, Target: "example.com", DNSRecordType: "A", DNSExpectedValues: []string{"192.0.2.1"}})
	assertVitalValues(t, observation.VitalValues, nil)

	valid := strings.Repeat("a", 1024)
	multibyte := strings.Repeat("a", 1023) + "€"
	got := limitDNSValues([]string{valid, multibyte, strings.Repeat("b", 1025)})
	if got[0] != valid || got[1] != strings.Repeat("a", 1023) || got[2] != strings.Repeat("b", 1024) {
		t.Fatalf("unexpected DNS value limits: lengths %d %d %d", len(got[0]), len(got[1]), len(got[2]))
	}
}
