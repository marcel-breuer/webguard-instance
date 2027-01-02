package monitor

import (
	"encoding/json"
	"testing"
	"time"
)

func TestMonitoringUnmarshalWithNumericID(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": 42,
		"type": "http",
		"target": "https://example.com",
		"timeout": 10,
		"maintenance_active": false
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}

	if monitoring.ID != "42" {
		t.Fatalf("expected id 42, got %s", monitoring.ID)
	}
}

func TestMonitoringUnmarshalWithStringID(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": "42",
		"type": "http",
		"target": "https://example.com",
		"timeout": "10",
		"port": "443",
		"maintenance_active": "true"
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}

	if monitoring.ID != "42" {
		t.Fatalf("expected id 42, got %s", monitoring.ID)
	}
	if monitoring.Timeout != 10 {
		t.Fatalf("expected timeout 10, got %d", monitoring.Timeout)
	}
	if monitoring.Port != 443 {
		t.Fatalf("expected port 443, got %d", monitoring.Port)
	}
	if !monitoring.MaintenanceActive {
		t.Fatalf("expected maintenance_active=true")
	}
}

func TestMonitoringUnmarshalResponseAssertions(t *testing.T) {
	t.Parallel()
	var monitoring Monitoring
	if err := json.Unmarshal([]byte(`{"id":"m1","type":"http","response_assertions":[{"source":"json","path":"data.items.0.ok","operator":"equals","value":"true"},{"source":"header","path":"X-Mode","operator":"exists"}]}`), &monitoring); err != nil {
		t.Fatalf("unmarshal response assertions: %v", err)
	}
	if len(monitoring.ResponseAssertions) != 2 || string(monitoring.ResponseAssertions[0].Value) != `"true"` {
		t.Fatalf("unexpected response assertions: %#v", monitoring.ResponseAssertions)
	}
}

func TestMonitoringUnmarshalKeepsInvalidResponseAssertions(t *testing.T) {
	t.Parallel()
	var monitoring Monitoring
	if err := json.Unmarshal([]byte(`{"id":"m1","type":"http","response_assertions":[{"source":"body","path":"x","operator":"unknown","value":42}]}`), &monitoring); err != nil {
		t.Fatalf("invalid assertion must not reject monitoring: %v", err)
	}
	if len(monitoring.ResponseAssertions) != 1 || monitoring.ResponseAssertions[0].Source != "body" || string(monitoring.ResponseAssertions[0].Value) != "42" {
		t.Fatalf("unexpected response assertions: %#v", monitoring.ResponseAssertions)
	}
}

func TestMonitoringUnmarshalContentCheckFlags(t *testing.T) {
	var monitoring Monitoring
	if err := json.Unmarshal([]byte(`{"id":"m1","type":"http","content_check_enabled":true,"content_check_due":true}`), &monitoring); err != nil {
		t.Fatal(err)
	}
	if !monitoring.ContentCheckEnabled || !monitoring.ContentCheckDue {
		t.Fatalf("content check flags were not parsed: %#v", monitoring)
	}
}

func TestMonitoringUnmarshalCheckIntervalSeconds(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id":"monitoring-1",
		"type":"http",
		"target":"https://example.com",
		"timeout":10,
		"check_interval_seconds":900
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if monitoring.CheckIntervalSeconds != 900 {
		t.Fatalf("expected 900 seconds, got %d", monitoring.CheckIntervalSeconds)
	}
}

func TestMonitoringUnmarshalLocationLastResponseAt(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id":"monitoring-1",
		"type":"http",
		"target":"https://example.com",
		"check_interval_seconds":60,
		"last_response_at":"2026-08-20T12:00:00.123456Z"
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if monitoring.LastResponseAt == nil {
		t.Fatal("expected last_response_at to be parsed")
	}
	if got, want := monitoring.LastResponseAt.Format(time.RFC3339Nano), "2026-08-20T12:00:00.123456Z"; got != want {
		t.Fatalf("expected last_response_at %q, got %q", want, got)
	}
}

func TestMonitoringUnmarshalRejectsNegativeCheckIntervalSeconds(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id":"monitoring-1",
		"type":"http",
		"target":"https://example.com",
		"timeout":10,
		"check_interval_seconds":-1
	}`), &monitoring)
	if err == nil {
		t.Fatal("expected negative check_interval_seconds to be rejected")
	}
}

func TestMonitoringUnmarshalPreferredLocationFallback(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": "42",
		"type": "http",
		"preferred_location": "de-1",
		"target": "https://example.com",
		"timeout": 10,
		"maintenance_active": false
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}

	if monitoring.PreferredLocation != "de-1" {
		t.Fatalf("expected preferred_location de-1, got %q", monitoring.PreferredLocation)
	}
	if monitoring.PreferredLocations != nil {
		t.Fatalf("expected preferred_locations to be nil for legacy payload, got %#v", monitoring.PreferredLocations)
	}
}

func TestMonitoringUnmarshalPreferredLocations(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": "42",
		"type": "http",
		"preferred_location": "de-1",
		"preferred_locations": ["de-1", "us-1"],
		"target": "https://example.com",
		"timeout": 10,
		"maintenance_active": false
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}

	if monitoring.PreferredLocation != "de-1" {
		t.Fatalf("expected preferred_location de-1, got %q", monitoring.PreferredLocation)
	}
	if len(monitoring.PreferredLocations) != 2 || monitoring.PreferredLocations[0] != "de-1" || monitoring.PreferredLocations[1] != "us-1" {
		t.Fatalf("unexpected preferred_locations: %#v", monitoring.PreferredLocations)
	}
}

func TestMonitoringUnmarshalWithInvalidID(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": {"nested": true},
		"type": "http",
		"target": "https://example.com"
	}`), &monitoring)
	if err == nil {
		t.Fatalf("expected error for invalid id")
	}
}

func TestMonitoringUnmarshalHeartbeatMonitoring(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": "hb-42",
		"type": "heartbeat",
		"target": "scheduler:nightly-job",
		"heartbeat_interval_minutes": "15",
		"heartbeat_grace_minutes": 5,
		"heartbeat_last_ping_at": "2026-04-18T10:15:00Z",
		"maintenance_active": false
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}

	if monitoring.Type != TypeHeartbeat {
		t.Fatalf("expected type heartbeat, got %s", monitoring.Type)
	}
	if monitoring.HeartbeatIntervalMinutes == nil || *monitoring.HeartbeatIntervalMinutes != 15 {
		t.Fatalf("expected heartbeat_interval_minutes=15, got %#v", monitoring.HeartbeatIntervalMinutes)
	}
	if monitoring.HeartbeatGraceMinutes == nil || *monitoring.HeartbeatGraceMinutes != 5 {
		t.Fatalf("expected heartbeat_grace_minutes=5, got %#v", monitoring.HeartbeatGraceMinutes)
	}
	expectedLastPingAt := time.Date(2026, 4, 18, 10, 15, 0, 0, time.UTC)
	if monitoring.HeartbeatLastPingAt == nil || !monitoring.HeartbeatLastPingAt.Equal(expectedLastPingAt) {
		t.Fatalf("expected heartbeat_last_ping_at=%s, got %#v", expectedLastPingAt, monitoring.HeartbeatLastPingAt)
	}
}

func TestMonitoringUnmarshalDNSRecordMonitoring(t *testing.T) {
	t.Parallel()

	var monitoring Monitoring
	err := json.Unmarshal([]byte(`{
		"id": "dns-42",
		"type": "dns_record",
		"target": "example.com",
		"dns_record_type": "A",
		"dns_expected_values": ["192.0.2.10", "192.0.2.11"],
		"timeout": 5,
		"maintenance_active": false
	}`), &monitoring)
	if err != nil {
		t.Fatalf("unexpected unmarshal error: %v", err)
	}

	if monitoring.Type != TypeDNSRecord {
		t.Fatalf("expected type dns_record, got %s", monitoring.Type)
	}
	if monitoring.DNSRecordType != "A" {
		t.Fatalf("expected dns_record_type A, got %q", monitoring.DNSRecordType)
	}
	if len(monitoring.DNSExpectedValues) != 2 || monitoring.DNSExpectedValues[0] != "192.0.2.10" || monitoring.DNSExpectedValues[1] != "192.0.2.11" {
		t.Fatalf("unexpected dns_expected_values: %#v", monitoring.DNSExpectedValues)
	}
}
