# GateFlow performance results — 2026-12-22

## Verdict

Phase 5C local verification and benchmark acceptance: **PASS**. Owner
GitHub Actions screenshot shows CI #11 green, commit 05b2b2c (1m11s). The owner supplied the complete raw outputs.
All 56 matrix cells (7 scenarios × 4 concurrency levels × 2 repeats)
and the sustained workload completed with only HTTP 200 responses:

| Workload | Measured requests | Successful | Errors |
|---|---:|---:|---:|
| Non-Redis matrix | 38,400 | 38,400 | 0 |
| Redis matrix | 6,400 | 6,400 | 0 |
| Sustained proxy | 34,304 | 34,304 | 0 |
| Total | 79,104 | 79,104 | 0 |

Warm-up, health probes and adaptive allocation-benchmark iterations are
excluded from these counts. This is local evidence, not an availability SLA.

## Environment and methodology

Intel Pentium 3558U @ 1.70 GHz; Windows amd64; Go 1.27.5; 2 logical CPUs,
GOMAXPROCS=2. Redis was the owner's local WSL instance. The benchmark uses
ephemeral loopback HTTP/1.1 sockets, a fixed tiny GET response, keep-alive,
one in-process client/gateway/upstream fixture and no access logs. Quota
scenarios measure permitted traffic, not throttling speed. See
[BENCHMARKS.md](BENCHMARKS.md) for workload details and reproducibility.

Two observations per matrix cell are deliberately reported as range and
median (the midpoint of two runs), not the fastest result alone. Latency
columns are medians of the two run-level percentiles, not pooled percentiles.
Some recorded P50s are zero: treat these as below effective measurement
resolution, not literal zero latency. No confidence intervals from n=2.

## Throughput and latency matrix

RPS counts only successful requests; P50/P95/P99 are in milliseconds.

| Scenario | Workers | RPS range | Median RPS | P50 | P95 | P99 |
|---|---:|---:|---:|---:|---:|---:|
| direct | 1 | 1806–2023 | 1915 | 0.00 | 1.29 | 11.55 |
| direct | 4 | 3003–3515 | 3259 | 0.00 | 2.70 | 24.95 |
| direct | 16 | 2036–3538 | 2787 | 0.50 | 36.29 | 84.08 |
| direct | 32 | 3669–4793 | 4231 | 4.22 | 22.83 | 39.59 |
| proxy | 1 | 561–1685 | 1123 | 0.54 | 1.13 | 4.29 |
| proxy | 4 | 1981–4342 | 3161 | 1.00 | 3.53 | 11.44 |
| proxy | 16 | 1787–3489 | 2638 | 5.00 | 17.11 | 36.72 |
| proxy | 32 | 2487–3379 | 2933 | 10.57 | 19.90 | 26.49 |
| metrics | 1 | 1650–1766 | 1708 | 0.54 | 1.09 | 2.60 |
| metrics | 4 | 3138–3767 | 3452 | 1.00 | 3.59 | 5.87 |
| metrics | 16 | 1311–3310 | 2311 | 5.53 | 20.09 | 53.56 |
| metrics | 32 | 2460–2581 | 2520 | 10.94 | 24.20 | 35.20 |
| memory | 1 | 1500–1687 | 1593 | 0.05 | 1.81 | 7.73 |
| memory | 4 | 3043–3564 | 3303 | 0.50 | 3.64 | 10.01 |
| memory | 16 | 2664–2806 | 2735 | 4.23 | 15.99 | 26.13 |
| memory | 32 | 2702–2806 | 2754 | 10.21 | 22.00 | 37.18 |
| round_robin | 1 | 1421–1880 | 1650 | 0.28 | 1.54 | 3.43 |
| round_robin | 4 | 3313–3994 | 3653 | 1.00 | 2.64 | 4.63 |
| round_robin | 16 | 3349–3562 | 3455 | 4.00 | 9.39 | 13.20 |
| round_robin | 32 | 3315–3459 | 3387 | 9.25 | 17.43 | 20.36 |
| least_connections | 1 | 1959–2255 | 2107 | 0.00 | 1.12 | 8.27 |
| least_connections | 4 | 2151–4180 | 3166 | 0.50 | 5.98 | 10.64 |
| least_connections | 16 | 1476–3508 | 2492 | 4.53 | 21.96 | 64.58 |
| least_connections | 32 | 1809–2917 | 2363 | 11.28 | 39.21 | 54.09 |
| redis | 1 | 73–141 | 107 | 7.81 | 23.21 | 52.52 |
| redis | 4 | 97–161 | 129 | 26.81 | 73.09 | 128.63 |
| redis | 16 | 118–134 | 126 | 110.79 | 244.10 | 336.17 |
| redis | 32 | 158–166 | 162 | 190.56 | 253.04 | 276.77 |

## Sustained workload

A single fixed upstream, 16 workers, 15.104408 seconds, 34,304 successful
requests, 0 failures; sample cap not reached.

| Successful RPS | P50 (ms) | P95 (ms) | P99 (ms) |
|---:|---:|---:|---:|
| 2,271.13 | 4.00 | 15.59 | 58.67 |

This is the preferred headline result: a measured 15-second workload, not
an extrapolation from a short burst. One run, not a long-duration soak test.

## Allocation benchmarks

Three sequential repetitions per configuration; median and range.
These figures cover the entire client/gateway/upstream test process.

| Scenario | Median ms/op | Range ms/op | Median B/op | Median allocs/op |
|---|---:|---:|---:|---:|
| direct | 0.234 | 0.225–0.286 | 6,937 | 80 |
| proxy | 0.467 | 0.466–0.479 | 48,031 | 186 |
| metrics | 0.487 | 0.482–0.796 | 48,044 | 186 |

Relative to the direct fixture, the median proxy operation added 0.233019 ms
(99.5% relative increase) and 41,094 B/op. Enabling metrics added 0.020031 ms
(4.3% relative increase versus proxy) and 13 B/op in the observed medians.
The metrics timing range is wide; these are descriptive comparisons, not
precise isolated overhead estimates. B/op is allocation traffic, not live
heap, peak RSS, or a gateway-only memory footprint.

## Load balancing

- Round robin: 400/400 in each of eight cells (3,200/3,200 aggregate).
- Least connections: 3,182/3,218 aggregate (49.72%/50.28% of 6,400).
  Per-cell node-a counts 389–403 of 800, both healthy nodes exercised.
  Identical tiny upstreams do not demonstrate superiority under heterogeneous
  latency; correctness tests separately cover active connection behavior.

## Bottlenecks and trade-offs

- At 32 workers, median memory-admission throughput was about 2,754 RPS
  versus 162 RPS for Redis (~17× difference, ~94.1% lower Redis throughput).
  Median P95s were about 22.00 ms and 253.04 ms respectively.
- Source inspection: Redis admission opens a new bounded TCP connection
  and sends one EVAL per decision. WSL networking, per-decision connection
  setup, Lua execution and scheduling are plausible contributors. This
  benchmark does not isolate them. A future measured optimization could
  compare a bounded connection pool and script caching, while retaining
  deadlines, fail-closed behavior, no unsafe retries and shared quota
  atomicity. Do not claim improvement before re-running the same tests.
- Matrix timings vary considerably across repeats (especially the proxy
  c=1 and several c=4/16 cells); cannot conclude stable rankings from
  individual peak samples or slight differences. The short fixed-count
  workload and saturated two-core shared fixture add variability.
- These tests measure closed-loop local traffic; no open-loop queueing,
  external network, TLS, real application work or production deployment.
  No claim of maximum capacity, production readiness or gateway-only memory.

## Verification evidence

Owner output: patch application, gofmt (no listed files), go vet, full
normal and race test suites, build, git diff --check all passed. The four
benchmark outputs ended PASS. Individual compilation/test timing is
preserved in [verification.txt](benchmarks/2026-12-22/verification.txt).

Raw files: [matrix](benchmarks/2026-12-22/matrix.txt),
[Redis](benchmarks/2026-12-22/redis.txt),
[sustained](benchmarks/2026-12-22/sustained.txt),
[allocation](benchmarks/2026-12-22/alloc.txt).
This evidence update changes documentation only. Phase 5C CI #11 was subsequently reported green; Phase 6 candidate work
may proceed. No Redis optimization was attempted in this update.
