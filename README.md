# GateFlow

**A lightweight HTTP API gateway and traffic manager built in Go.**

Route requests, balance traffic across healthy upstreams, enforce quotas, isolate failures and observe gateway behavior from a live, embedded dashboard.

[![CI](https://github.com/akshat3021/GateFlow/actions/workflows/ci.yml/badge.svg)](https://github.com/akshat3021/GateFlow/actions/workflows/ci.yml)
[![Release: v0.1.0](https://img.shields.io/badge/release-v0.1.0-2ea043)](https://github.com/akshat3021/GateFlow/releases/tag/v0.1.0)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

[Download v0.1.0](https://github.com/akshat3021/GateFlow/releases/tag/v0.1.0) ·
[Quick start](#quick-start) ·
[Architecture](#architecture) ·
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

Across the separate matrix and sustained workloads, **79,104 measured requests succeeded with zero recorded failures**. Redis admission was substantially slower than in-memory admission on the tested Windows/WSL setup.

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
