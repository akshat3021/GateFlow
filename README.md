# GateFlow

A lightweight, configuration-driven HTTP API gateway and traffic manager
written in Go using the standard library. Built to explore systems engineering:
routing, concurrency, load balancing, resilience, security and observability.

[![CI](https://github.com/akshat3021/GateFlow/actions/workflows/ci.yml/badge.svg)](https://github.com/akshat3021/GateFlow/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

## Capabilities

- Strict JSON configuration, longest-prefix routing and reverse proxying.
- Round-robin and least-connections pools with active health checks.
- Per-route API-key authentication and bounded token buckets.
- Optional Redis-backed atomic shared quotas across local gateway instances.
- Per-upstream circuit breakers, request deadlines and graceful shutdown.
- Bounded request bodies, sanitized forwarding headers and reserved local admin routes.
- Prometheus-format metrics, structured access logs and an embedded live dashboard.

## Architecture

```mermaid
flowchart LR
    C[HTTP client] --> R[Route matching]
    R --> P[Auth and quota]
    P --> B[Pool selection / breaker]
    B --> X[HTTP reverse proxy]
    X --> U1[Upstream A]
    X --> U2[Upstream B]
    P -. optional shared quota .-> D[(Local Redis)]
    X --> M[Bounded traffic metrics]
    M --> UI[Local dashboard]
```

GateFlow binds to loopback by default. Redis is optional; the default
demonstration requires only Go or the packaged binaries.

## Run locally

With Go 1.26 or newer, start the following in three terminals from the
repository root (works on Windows CMD and Unix shells):

```sh
go run ./cmd/mock-upstream -name node-a -listen 127.0.0.1:9001
```

```sh
go run ./cmd/mock-upstream -name node-b -listen 127.0.0.1:9002
```

```sh
go run ./cmd/gateflow -config configs/release-demo.json
```

After both health checks succeed, send traffic to
`http://127.0.0.1:8080/api/demo/42`. Repeat the request to observe the
two upstreams alternate. Open [the local dashboard](http://127.0.0.1:8080/_gateflow/dashboard)
and [raw metrics](http://127.0.0.1:8080/_gateflow/metrics).
Liveness is at `/healthz`; it does not assert upstream readiness.

See [DEPLOYMENT.md](DEPLOYMENT.md) for binary packages, smoke checks,
operational notes and safe local deployment. See [USAGE.md](USAGE.md)
for detailed configuration and the authentication, Redis and breaker demos.

## Measured performance

On the owner's two-core Intel Pentium 3558U laptop (Windows amd64, Go 1.27.5),
the fixed-route loopback workload at 16 workers completed:

| Metric | Measured result |
|---|---:|
| Duration | 15.104 s |
| Successful requests | 34,304 |
| Failed requests | 0 |
| Successful throughput | 2,271 RPS |
| P95 / P99 latency | 15.59 / 58.67 ms |

Across the separate matrix and sustained workloads, 79,104 measured requests
succeeded. These are local closed-loop test results, not production capacity
or service-level guarantees. Redis admission was substantially slower than
in-memory admission on the test setup; the trade-off is documented.

Read [PERFORMANCE_REPORT.md](PERFORMANCE_REPORT.md) for raw evidence,
repeated-run ranges and limitations, and [BENCHMARKS.md](BENCHMARKS.md) to reproduce.

## Engineering verification

```sh
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
go build ./...
```

CI runs on Windows and Linux (race detection mandatory on Linux).
The opt-in Redis integration requires a disposable local instance;
benchmark timing is not a CI threshold. Native release candidates
are packaged and smoke-tested on the matching CI runner.

[Architecture and design decisions](ARCHITECTURE.md) ·
[Security policy](SECURITY.md) · [Changelog](CHANGELOG.md) · [MIT license](LICENSE)

GateFlow is a learning and portfolio gateway. It is not an audited,
internet-facing API management product and has no built-in TLS or
authenticated remote administration. Do not expose demo services or
admin endpoints to untrusted networks.
