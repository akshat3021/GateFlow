# GateFlow performance engineering (Phase 5C)

Status: owner benchmark measurements passed; see [PERFORMANCE_REPORT.md](PERFORMANCE_REPORT.md)
for observed results, raw evidence and limitations. Phase 5C CI #11 green (owner screenshot).

## Workload and measurement contract

All HTTP traffic uses ephemeral loopback sockets in one Go test process.
The upstream returns a short constant body and a controlled node header;
it does not record requests or log each response. No external HTTP targets.
The direct baseline uses the same upstream response and HTTP client as the
gateway scenarios. Keep-alive is enabled; requests are GETs with no body,
HTTP/1.1, no TLS, no API key, access logs disabled. Metrics are enabled only
in the metrics scenario. Gateway upstream idle connections per host are
set to 32 for this harness (default is 16). Pooled modes wait for both
active health probes to succeed and leave them running.

| Mode | What is measured |
|---|---|
| direct | Client to upstream |
| proxy | Client to fixed-route gateway to upstream |
| metrics | Same proxy with metrics enabled |
| memory | Proxy plus in-memory quota admission |
| redis | Proxy plus real local Redis admission (optional) |
| round_robin | Proxy across two healthy upstreams |
| least_connections | Proxy across two healthy upstreams |

The matrix has 1, 4, 16 and 32 concurrent workers, 800 requests per cell
by default (128–8000 configurable). Each worker starts its next request
after the prior response completes. Two unmeasured warm-up requests per
worker precede each cell. Fresh fixtures isolate quotas and counters.
Quota cases use rate and burst 10,000 to measure the allowed path rather
than rate-limit rejection speed. Redis uses a unique expiring key; no
global data is deleted. A timeout or non-200 makes the cell fail, even
if other requests succeed. For a failed deadline cell, scheduled but
canceled requests also count as errors, not successful network traffic.
Round-robin requires near-even distribution; least-connections requires
both nodes used, not a fixed ratio.

Every PERF JSON line reports scheduled attempts, successful HTTP 200
responses with expected body length, status counts, transport/body errors,
successful upstream counts, elapsed time, attempted and successful RPS,
and nearest-rank P50/P95/P99 in milliseconds for successful requests only.
No percentile is meaningful when successes are zero. Pool counts exclude
health probes. Warm-up is excluded from measured sample counts.

Sustained run: fixed proxy, 16 workers, repeated batches on one client
and gateway for at least 15 seconds unless the 65,536-sample cap or failure
intervenes. Actual elapsed time and cap status are reported. The hard
deadline is 45 seconds; each HTTP request has a 3-second timeout.
This is bounded local workload evidence, not a soak or stress-to-failure test.

Go allocation benchmarks report ns/op, B/op and allocs/op for sequential
direct/proxy/metrics HTTP. All client, gateway and upstream goroutines
share a process; allocation figures are NOT gateway-only heap or RSS.
There is no production memory limit or throughput guarantee inferred
from them. Closed-loop results do not measure an open-loop arrival rate
or queueing tails under external offered load. Loopback, WSL Redis,
hardware, Go version, Windows scheduling and concurrent programs matter.
No absolute timing thresholds in CI; normal tests exercise harness accounting.

## Run on Windows CMD

Stop running demo gateway/mock processes to reduce interference.
Redis is optional; no Docker or installation required.

```bat
go version
echo %PROCESSOR_IDENTIFIER%
set "GATEFLOW_PERF=1"
set "GATEFLOW_PERF_REQUESTS=800"
set "GATEFLOW_TEST_REDIS_ADDR="
go test -v -count=2 -run "^TestPerformanceMatrix$" ./internal/gateway > perf-matrix.out 2>&1
type perf-matrix.out
```

For Redis start the already-installed disposable loopback Redis in WSL,
verify PONG, then run only the Redis cells (avoid re-running other cells).
Do not run against a production Redis instance.

```bat
wsl -d Debian redis-cli ping
set "GATEFLOW_TEST_REDIS_ADDR=127.0.0.1:6379"
set "GATEFLOW_PERF_MODE=redis"
go test -v -count=2 -run "^TestPerformanceMatrix$" ./internal/gateway > perf-redis.out 2>&1
type perf-redis.out
set "GATEFLOW_PERF_MODE="
set "GATEFLOW_TEST_REDIS_ADDR="
set "GATEFLOW_PERF_REQUESTS="
set "GATEFLOW_PERF="
```

Run sustained traffic and allocation benchmarks separately:

```bat
set "GATEFLOW_PERF_SUSTAINED=1"
go test -v -count=1 -run "^TestPerformanceSustained$" ./internal/gateway > perf-sustained.out 2>&1
type perf-sustained.out
set "GATEFLOW_PERF_SUSTAINED="
go test -run "^$" -bench "^BenchmarkPerformanceHTTP$" -benchmem -benchtime=1s -count=3 ./internal/gateway > perf-alloc.out 2>&1
type perf-alloc.out
```

The .out files are ignored by Git. Preserve raw outputs for review; do
not commit invented numbers. Run without -race for performance measurement;
run the separate required race suite for correctness.

## Results and acceptance

| Check | Status |
|---|---|
| Phase 5B baseline | PASS: owner Windows tests/race/build; focused four-test suite repeated ten times; both real Redis integrations; owner CI #10 green |
| Phase 5C patch replay and whitespace | PASS |
| Phase 5C Go formatting/vet/test/race/build in implementation workspace | NOT RUN: compiler unavailable |
| Phase 5C owner Windows gofmt/vet/test/race/build/diff | PASS |
| Phase 5C matrix, sustained and allocation measurements | PASS (owner outputs; 79,104 measured matrix/sustained requests, zero failures) |
| Phase 5C CI | PASS (owner screenshot #11, commit 05b2b2c, 1m11s) |

Owner screenshot shows Phase 5B main commit 7ecc1a0, CI #10 duration 1m25s;
individual CI jobs and final manual security smoke were not separately
observed. The measured results and repeated-run ranges are in PERFORMANCE_REPORT.md.
Phase 5C accepted; Phase 6 release candidate verification is tracked in DEPLOYMENT.md.
