# Monitoring observation contract

This document defines the additive scanner-to-Core payload used by issue #42.
It applies to `POST /api/instances/monitoring-responses`.

## Compatibility

Every response keeps the existing `monitoring_id`, `status`, `response_time`,
and `http_status_code` fields. Core versions that only read those fields can
continue to process the callback. New workers additionally send `observation`
and the Core-compatible `vital_values` evidence for HTTP, keyword, ping, port,
and DNS checks.

The authenticated instance route family, `X-INSTANCE-CODE`, `X-API-KEY`, and
the existing bounded retry and idempotency behavior are unchanged.

## Payload

```json
{
  "monitoring_id": "monitoring-1",
  "status": "up",
  "response_time": 42.5,
  "http_status_code": 200,
  "vital_values": {"transport_succeeded": true},
  "observation": {
    "type": "http",
    "observed_at": "2026-08-02T08:00:00Z",
    "http_status_code": 200,
    "response_time": 42.5
  }
}
```

`observation` is omitted for maintenance/legacy-only payload construction. The
worker never includes an underlying transport error message; it sends a stable
failure category instead.

The observation fields are:

| Field | Meaning |
| --- | --- |
| `type` | Monitoring type that produced the observation. |
| `observed_at` | UTC timestamp at which the check started. |
| `http_status_code` | HTTP status received by an HTTP or keyword check. |
| `response_time` | Elapsed milliseconds only when a response or connection was obtained. It is omitted for failed requests. |
| `transport_error` | Stable category such as `http_transport_error`, `ping_failed`, `connection_failed`, or `dns_lookup_failed`. |
| `connected` | Whether ping or TCP-port connection succeeded. |
| `keyword_matched` | Whether a keyword check found its configured keyword. The keyword itself is never relayed. |
| `dns_record_type` | DNS record type queried. |
| `dns_expected_values` | Normalized configured DNS values. |
| `dns_observed_values` | Normalized values returned by the resolver. |
| `dns_matched` | Whether observed DNS values matched the configured values. |
| `metadata` | Small type-specific values that are safe to expose, currently the TCP port. |

`vital_values` contains only evidence applicable to the check: HTTP and
keyword checks send `transport_succeeded`, ping and port checks send
`connection_succeeded`, and DNS checks send `observed_values`. Failed
transports also send a stable `failure_reason` category; raw error text is
never included. DNS values are limited to 1024 bytes each to match Core's
validation contract.

Core can derive `up`, `down`, and `unknown` from these observations while
evaluating latency independently for reachable HTTP and keyword checks.

## Response assertions

HTTP and keyword monitoring resources may include a nullable
`response_assertions` array with at most 10 entries. Each entry has
`source` (`json` or `header`), `path` (up to 255 characters), an operator
(`equals`, `not_equals`, `contains`, `exists`, `not_exists`, `greater_than`,
or `less_than`), and a string or null `value` of at most 1024 characters.
`value` is required except for `exists` and `not_exists`. Missing or empty
arrays preserve the existing check behavior.

JSON paths use dot notation; numeric path segments index arrays. Scalar
numbers, booleans, and null compare using their JSON text. Numeric comparison
operators fail for non-numeric values. `contains` checks a substring for a
string and element equality for an array. Header names are case-insensitive,
and repeated values are joined with `, `. A non-JSON response fails every JSON
assertion, including `not_exists`.

When assertions are configured, `observation.assertions_passed` reports the
combined result. A failure also includes `observation.failed_assertion`, the
zero-based index of the first failed entry. Response values are never included
in the observation or logs.
