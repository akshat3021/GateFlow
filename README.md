# GateFlow — HTTP API Gateway in Go

**A lightweight, configuration-driven gateway and traffic manager with Redis-backed distributed rate limiting.**

Route requests, balance traffic across healthy upstreams, enforce quotas, isolate failures and observe gateway behavior from a live, embedded dashboard.

[![CI](https://github.com/akshat3021/GateFlow/actions/workflows/ci.yml/badge.svg)](https://github.com/akshat3021/GateFlow/actions/workflows/ci.yml)
[![Release: v0.1.0](https://img.shields.io/badge/release-v0.1.0-2ea043)](https://github.com/akshat3021/GateFlow/releases/tag/v0.1.0)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

[Download v0.1.0](https://github.com/akshat3021/GateFlow/releases/tag/v0.1.0) ·
[Quick start](#quick-start) ·
[Architecture](#architecture) ·
[Design decisions](#design-decisions) ·
[Performance](#measured-performance)

## Live observability

![GateFlow traffic overview showing request totals, response success, throughput and handler latency](docs/images/dashboard-traffic.webp)

![GateFlow route-level request counts, upstream attempts and circuit breaker state](docs/images/dashboard-routes.webp)

*Actual interface captures from a local observability demo. The dashboard reports process-local metrics; these captures are not the benchmark results below.*

## What GateFlow does

| Capability | Implementation |
|---|---|
| Routing | Strict JSON configuration, longest-prefix matching, optional path stripping and HTTP reverse proxy |
| Traffic distribution | Concurrent round-robin and least-connections balancing with active health checks |
| Access control | Per-route API-key authentication and bounded in-memory token buckets |
| Shared rate limits | Optional atomic Redis-backed quotas across gateway instances, with fail-closed admission |
| Resilience | Per-upstream circuit breakers, explicit timeouts, bounded request bodies and graceful shutdown |
| Observability | Prometheus-format metrics, structured access logs, latency histograms and embedded live dashboard |

The gateway uses the Go standard library, with Redis as an optional external service. The default demo needs no database, frontend build or container runtime.

## Architecture

```mermaid
flowchart LR
    C[HTTP client] --> R[Route matching]
    R --> P[Auth and quota]
    P --> B[Pool selection / breaker]
    B --> X[HTTP reverse proxy]
    X --> U1[Upstream A]
    X --> U2[Upstream B]
    P -. optional shared quota .-> D[(Redis)]
    X --> M[Bounded traffic metrics]
    M --> UI[Local dashboard]
```

- **Request path:** match the configured route, apply its policies, select an eligible upstream and forward the request.
- **Reliability:** active health probes and circuit breakers reduce traffic to unavailable upstreams.
- **Telemetry:** bounded metric labels and process-local counters feed the dashboard without storing unbounded request history.

See [ARCHITECTURE.md](ARCHITECTURE.md) for the detailed design, concurrency decisions and trade-offs.

## Design decisions

- **Token bucket instead of fixed windows.** Tokens refill continuously at the configured rate, allowing short bursts up to a bounded capacity without a fixed-window reset spike. In-memory buckets use integer credit and a mutex for concurrent admission; the client table is bounded, and a new identity cannot evict a bucket with outstanding quota debt.
- **Circuit breakers per named upstream.** Consecutive upstream 5xx responses or pre-response transport failures can open the circuit. After a cooldown, exactly one half-open trial is admitted across routes and pools sharing that upstream. Success closes the circuit; failure or an inconclusive trial reopens it. Active health checks complement this mechanism. The trade-off is temporarily rejecting traffic to a recovering service.
- **Local versus shared quotas.** In-memory admission is process-local and avoids network calls. For gateways with the same namespace and rate-limit policy, Redis uses an atomic Lua operation and the Redis server clock to share quota state. This adds a remote dependency and a TCP connection per decision. Redis errors fail closed with HTTP 503 rather than allowing quota bypass; exhausted quotas return HTTP 429.
- **Round-robin versus least-connections.** Round-robin distributes requests predictably among eligible upstreams; least-connections prefers the fewest active requests, helping when request durations differ. Both exclude unhealthy or unavailable members; active requests are not automatically replayed to another upstream on failure.
- **Embedded observability.** The dashboard ships with the Go binary, avoiding a separate frontend service. Bounded labels and process-local counters keep metric cardinality controlled, but do not provide durable or cross-instance history.

## Quick start

Download the native Windows or Linux AMD64 archive and its SHA-256 checksum from the [release page](https://github.com/akshat3021/GateFlow/releases/tag/v0.1.0), or run from source with Go 1.26+.

From the repository root, open three terminals:

**Terminal 1 — upstream A**

```sh
go run ./cmd/mock-upstream -name node-a -listen 127.0.0.1:9001
```

**Terminal 2 — upstream B**

```sh
go run ./cmd/mock-upstream -name node-b -listen 127.0.0.1:9002
```

**Terminal 3 — gateway**

```sh
go run ./cmd/gateflow -config configs/release-demo.json
```

After both health checks succeed, issue two requests from another terminal:

```sh
curl http://127.0.0.1:8080/api/demo/42
curl http://127.0.0.1:8080/api/demo/42
```

On Windows CMD, use `curl.exe`. The response identifies the selected mock service; repeated requests alternate between the two healthy nodes.

| Endpoint | Purpose |
|---|---|
| [/_gateflow/dashboard](http://127.0.0.1:8080/_gateflow/dashboard) | Live traffic and reliability dashboard |
| [/_gateflow/metrics](http://127.0.0.1:8080/_gateflow/metrics) | Prometheus-format metrics |
| [/healthz](http://127.0.0.1:8080/healthz) | Gateway liveness, not upstream readiness |

See [USAGE.md](USAGE.md) for authentication, rate limiting, Redis, circuit breaker and configuration examples, or [DEPLOYMENT.md](DEPLOYMENT.md) for packaged binary setup and smoke checks.

## Measured performance

Sustained fixed-route loopback workload, 16 concurrent clients, on a two-core Intel Pentium 3558U laptop (Windows AMD64, Go 1.27.5):

| Metric | Measured result |
|---|---:|
| Successful throughput | **2,271 requests/s** |
| P95 latency | **15.59 ms** |
| P99 latency | 58.67 ms |
| Successful requests | 34,304 |
| Recorded failed requests | 0 |
| Duration | 15.104 s |

Across the separate matrix and sustained workloads, **79,104 measured requests succeeded with zero recorded failures**.

Rate-limiting comparison on the same Windows laptop, with local Redis in WSL (32 concurrent clients, two runs of 800 permitted requests per configuration):

| Admission backend | Median successful requests/s | Median run-level P95 |
|---|---:|---:|
| In-memory | 2,754 | 22.00 ms |
| Redis-backed | 162 | 253.04 ms |

In this fixture, in-memory throughput was about 17× higher. Redis trades local admission speed for shared quota enforcement; its per-decision TCP connection and Lua operation are possible contributors to the measured difference, not separately isolated bottlenecks. The table measures end-to-end HTTP performance, not rate-limiter execution time.

These are controlled local, closed-loop measurements without TLS, not production capacity or reliability guarantees. See the [performance report](PERFORMANCE_REPORT.md) for evidence and limitations, and [benchmark guide](BENCHMARKS.md) for reproducible commands.

## Verification

```sh
gofmt -l .
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go build ./...
```

CI runs on Windows and Linux, with mandatory Linux race detection. Native archives are built and smoke-tested on their matching runners. Redis integration tests are opt-in and require a disposable local Redis instance.

## Documentation

| Document | Contents |
|---|---|
| [ARCHITECTURE.md](ARCHITECTURE.md) | System design and engineering decisions |
| [USAGE.md](USAGE.md) | Configuration, policies and demos |
| [DEPLOYMENT.md](DEPLOYMENT.md) | Binary installation and local operation |
| [PERFORMANCE_REPORT.md](PERFORMANCE_REPORT.md) · [BENCHMARKS.md](BENCHMARKS.md) | Results, raw evidence and reproduction |
| [SECURITY.md](SECURITY.md) | Security boundaries and reporting |
| [CHANGELOG.md](CHANGELOG.md) | Release history |

## Scope and license

GateFlow is a systems-engineering portfolio project, not an audited production API management platform. It binds to loopback by default and does not provide built-in TLS or authenticated remote administration. Do not expose demo services or admin endpoints to untrusted networks.

Released under the [MIT license](LICENSE).
