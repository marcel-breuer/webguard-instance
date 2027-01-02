# WebGuard Instance

[![CI](https://github.com/marcel-breuer/webguard-instance/actions/workflows/ci.yml/badge.svg)](https://github.com/marcel-breuer/webguard-instance/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

The check worker for [WebGuard](https://github.com/marcel-breuer/webguard). It fetches due monitoring jobs from WebGuard Core, runs the uptime, SSL, and domain checks from its own location, and reports the results back.

Run one instance per location. WebGuard Core compares the results from all locations before it declares an outage.

> [!NOTE]
> The worker needs a running WebGuard Core. It has no user interface or database of its own.

## Quick start

You need Docker with the Compose plugin, and an instance code and API key from WebGuard Core.

```bash
git clone https://github.com/marcel-breuer/webguard-instance.git
cd webguard-instance
cp .env.example .env
```

Set these values in `.env`:

| Variable | Description |
| --- | --- |
| `WEBGUARD_LOCATION` | Instance code of this location |
| `WEBGUARD_CORE_API_URL` | URL of WebGuard Core |
| `WEBGUARD_CORE_API_KEY` or `WEBGUARD_CORE_API_KEY_FILE` | API key, or the path to a file that contains it |

Start the worker and check that it is ready:

```bash
docker compose -f compose.yml up -d --build
curl http://localhost:8080/readyz
```

To run the checks once, use `docker compose -f compose.yml run --rm webguard-instance monitoring`. For deployment and rollback, see the [production runbook](PRODUCTION_RUNBOOK.md).

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `WEBGUARD_INSTANCE_API_BASE_PATH` | `/api/instances` | Core route family; no other path is accepted |
| `QUEUE_DEFAULT_WORKERS` | `3` | Number of workers, 1 to 64 |
| `RUN_MAX_CONCURRENCY` | `QUEUE_DEFAULT_WORKERS` | Upper limit across all check types, 1 to 64 |
| `WEBGUARD_ALLOW_PRIVATE_TARGETS` | `false` | Allow checks of private, loopback, and link-local targets |
| `SHUTDOWN_DRAIN_TIMEOUT_SECONDS` | `10` | Time to finish active work after `SIGTERM` |
| `PORT` | `8080` | HTTP port for health checks and metrics |

Job leases coordinate several workers at one location. They are off by default and require a Core version that supports the [job lease protocol](JOB_LEASE_PROTOCOL.md).

| Variable | Default | Description |
| --- | --- | --- |
| `WEBGUARD_JOB_LEASES_ENABLED` | `false` | Use leases issued by Core instead of polling |
| `WEBGUARD_JOB_LEASES_DUAL_WRITE` | `false` | Also post to the legacy result endpoints during a staged rollout |
| `WEBGUARD_INSTANCE_ID` | none | Stable worker identity, required with leases |
| `WEBGUARD_JOB_LEASE_MAX_BATCH` | `QUEUE_DEFAULT_WORKERS` | Jobs per claim, at most 256 and limited to available workers |

[`.env.example`](.env.example) contains all defaults.

## How checks are scheduled

- The worker polls Core every minute.
- HTTP and keyword checks run at the interval selected in WebGuard: 1, 5, 10, 15, 30, or 60 minutes. Each location is timed separately, based on its last result. The default is 15 minutes.
- A new monitoring runs on the next poll.
- SSL and domain checks run every five minutes. Healthy certificates are checked again after six hours. Certificates that are new, changed, invalid, failing, or expire within 30 days stay on the five-minute cycle.
- Enabled HTTP content checks run on the five-minute auxiliary sweep when Core marks `content_check_due`; each check examines the monitored page, checks up to 100 links, and reports mixed content.

With job leases enabled, Core decides which jobs are due.

## Monitoring the worker

| Endpoint | Purpose |
| --- | --- |
| `GET /livez` | The process is running. Used by the Docker health check. |
| `GET /readyz` | Returns `200` when the Core configuration is complete and the worker is not shutting down, otherwise `503`. |
| `GET /metrics` | Prometheus metrics for runs, checks, leases, Core requests, goroutines, and heap usage. Labels never contain targets, credentials, or IDs. |

On `SIGTERM`, the worker stops taking new work, finishes active checks or gives up their leases within the drain timeout, and then exits.

## Security

- The API key is sent only in the `X-API-KEY` header and never logged. Neither are error response bodies from Core.
- Core URLs that contain credentials and cross-origin redirects are rejected. Use HTTPS outside trusted local networks.
- To rotate the key without a restart, mount `WEBGUARD_CORE_API_KEY_FILE` and replace the file atomically. The file is read for every request and takes precedence over `WEBGUARD_CORE_API_KEY`.
- By default, checks cannot reach loopback, private, link-local, shared, documentation, benchmarking, reserved, or NAT64 addresses. Enable private targets only if this worker should monitor an internal network.
- Checks are limited to 60 seconds, 1 MiB request bodies, 64 headers with 32 KiB in total, and 2 MiB response bodies.

## Retries and idempotency

Every executed job has one UUID v4 key. The worker sends it as the `Idempotency-Key` header and reuses it for retries after transport errors and `5xx` responses. The key is not part of the JSON payload and contains no target or credential data.

For leased jobs, the worker uses the key issued by Core for both the result and the lease completion. It releases jobs with a missing or invalid key without running them, and renews active leases before they expire. If a renewal fails, the check is cancelled so that another worker can retry it. The worker keeps no local lease database; after a restart, Core makes unfinished jobs available again once their leases expire.

## Technical documentation

- [Architecture](ARCHITECTURE.md): package boundaries and dependency rule
- [Instance API contract](https://github.com/marcel-breuer/webguard/blob/main/docs/integrations/webguard-instance-api.md), maintained in WebGuard Core
- [Monitoring observation contract](MONITORING_OBSERVATION_CONTRACT.md): raw data for derived health
- [Job lease protocol](JOB_LEASE_PROTOCOL.md): contract and rollout for several workers

## Development

```bash
./start-dev.sh        # start the development stack and open a shell
go test ./...
go test -race ./...
go vet ./...
```

Stop the stack with `docker compose -f compose.yml -f docker-compose.override.yml down`. Images for `main` and `v*` tags are published to `ghcr.io/marcel-breuer/webguard-instance`.

Contributions are welcome. Please keep pull requests focused and add tests for changed behavior.

## License

[MIT](LICENSE)
