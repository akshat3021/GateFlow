# GateFlow

GateFlow is a lightweight API gateway written in Go, built as a learning and portfolio project.
It routes HTTP requests by path prefix to fixed upstream services or load-balanced pools.

> **Status: Phase 5C local benchmarks verified; CI pending.**
> Phase 5B passed owner Windows checks, real Redis integration and CI #10.
> On the owner’s two-core Pentium laptop, the 15.10-second local proxy run
> completed 34,304 requests with zero failures (2,271 successful RPS; P95 15.59 ms).
> This is loopback test evidence, not a production capacity claim.
> See [PERFORMANCE_REPORT.md](PERFORMANCE_REPORT.md) and [BENCHMARKS.md](BENCHMARKS.md).
> See [ARCHITECTURE.md](ARCHITECTURE.md) and [PROJECT_STATE.md](PROJECT_STATE.md).
> This is a learning gateway; do not expose it to untrusted networks.

## What works today

- JSON configuration with strict validation (unknown fields, `null`, repeated keys, bad URLs, bad
  routes and bad limits are rejected before any port is opened).
- Longest-prefix routing on whole path segments, with optional prefix stripping.
- Reverse proxying with `net/http/httputil.ReverseProxy`: one shared, bounded connection pool;
  per-request deadline; client cancellation propagates to the upstream.
- Request hardening: ambiguous paths rejected (never "cleaned"), request-body size limit with a
  body-buffer budget, header size limit, request trailers refused, forwarding headers replaced,
  hop-by-hop headers removed, `CONNECT` / absolute-form / upgrade requests refused.
- Round-robin and least-connections selection across named pools; active health probes exclude
  unavailable members and restore recovered members.
- Optional route API-key authentication (environment-supplied credentials) and bounded per-client token buckets.
- Optional circuit breakers per named upstream, shared across routes and pools.
- Optional loopback-only Prometheus-format metrics, embedded live dashboard and sanitized completion logs.
- Failure logs carry only a fixed error class and safe metadata, never raw error text.
- Clear failure semantics: 400, 401, 404, 408, 413, 429, 501, 502, 503 (body-buffer capacity, no eligible pool member or open circuit), 504.
- `GET /healthz` liveness endpoint, structured JSON logs, graceful shutdown.
- `mock-upstream`, a small demonstration service for trying it all out.

## Prerequisites

- Go 1.26 or newer, and Git. No Docker, Redis or database required for default in-memory mode. Redis 7+ is optional for the shared-limit demonstration.
- A compatible C compiler only if you want to run the race detector locally (`go test -race`);
  Linux CI always runs it.

## Quick demo (three processes)

Open four terminals in the repository directory.

### Windows (CMD)

```bat
:: Terminal 1 - mock users service
go run .\cmd\mock-upstream -name users -listen 127.0.0.1:9001

:: Terminal 2 - mock products service
go run .\cmd\mock-upstream -name products -listen 127.0.0.1:9002

:: Terminal 3 - the gateway
go run .\cmd\gateflow -config configs\demo.json
```

Terminal 4 (`curl.exe` ships with Windows 10 and 11; in CMD keep the quotes around URLs that
contain `&`):

```bat
curl.exe -i http://127.0.0.1:8080/healthz
curl.exe -i http://127.0.0.1:8080/api/users/42
curl.exe -i http://127.0.0.1:8080/api/products/7
curl.exe -i "http://127.0.0.1:8080/api/users/search?tag=a&tag=b&q=%E2%82%AC"
curl.exe -i -X POST -H "Content-Type: text/plain" -d "hello" http://127.0.0.1:8080/api/products/new
curl.exe -i http://127.0.0.1:8080/nope
curl.exe -i --path-as-is http://127.0.0.1:8080/api/users/../products/1
curl.exe -i "http://127.0.0.1:8080/api/users/slow?delay=5s"
powershell -NoProfile -Command "[IO.File]::WriteAllBytes('%TEMP%\big.bin', (New-Object byte[] 100000))"
curl.exe -i -X POST --data-binary @%TEMP%\big.bin http://127.0.0.1:8080/api/users/upload
```

Then press Ctrl+C in Terminal 2 (products) and run `curl.exe -i http://127.0.0.1:8080/api/products/1`.
These are written for typing at a CMD prompt (single `%`); inside a `.bat` file write `%%` instead.
They have not been executed on Windows by the author of this phase (see PROJECT_STATE.md).

### Linux / macOS

```sh
go run ./cmd/mock-upstream -name users    -listen 127.0.0.1:9001 &
go run ./cmd/mock-upstream -name products -listen 127.0.0.1:9002 &
go run ./cmd/gateflow -config configs/demo.json &

curl -i http://127.0.0.1:8080/healthz
curl -i http://127.0.0.1:8080/api/users/42
curl -i "http://127.0.0.1:8080/api/users/search?tag=a&tag=b"
curl -i -X POST -d "hello" http://127.0.0.1:8080/api/products/new
curl -i --path-as-is http://127.0.0.1:8080/api/users/../products/1      # 400
curl -i "http://127.0.0.1:8080/api/users/slow?delay=5s"                  # 504 after 2s
head -c 100000 /dev/zero | curl -i -X POST --data-binary @- http://127.0.0.1:8080/api/users/upload   # 413
```

### What you should see

| Request | Result |
|---|---|
| `/api/users/42` | `200`, JSON from service `users` with `"path":"/42"` (prefix stripped) |
| `/api/products/7` | `200`, JSON from service `products` |
| query string | forwarded exactly as sent (`"query":"tag=a&tag=b&..."`) |
| `POST` | `"body":"hello"` reaches the upstream |
| `/nope`, `/api/usersabc` | `404`, no upstream contacted |
| `/api/users/../products/1` | `400 bad request: dot segment in path` (not redirected, not cleaned) |
| `?delay=5s` | `504 gateway timeout` after about 2 seconds (`request_timeout` in `demo.json`) |
| 100 000-byte body | `413 request body too large` (limit in `demo.json` is 65 536) |
| products stopped | `502 bad gateway` |
| Ctrl+C on the gateway | in-flight requests finish, then it exits |

The mock upstream understands `?delay=<up to 10s>` and `?status=<200-599>`, reports what it
received (method, escaped path, query, body, and the `X-Forwarded-*` headers GateFlow set) and
never echoes credentials. It is a demonstration service, not a production microservice.

## Configuration

Pass a JSON file with `-config`. Every field is optional. Omit a field to get its default;
writing `null` is an error. A file with no `upstreams` or `routes` is a health-only gateway.
See [`configs/example.json`](configs/example.json) (health only) and
[`configs/demo.json`](configs/demo.json) (two routes).

```json
{
  "server":    { "listen_addr": "127.0.0.1:8080" },
  "proxy":     { "request_timeout": "10s", "max_request_body_bytes": 1048576 },
  "upstreams": [ { "name": "users", "url": "http://127.0.0.1:9001" } ],
  "routes":    [ { "path_prefix": "/api/users", "upstream": "users", "strip_prefix": true } ]
}
```

**`server`**

| Field | Default | Meaning |
|---|---|---|
| `listen_addr` | `127.0.0.1:8080` | `host:port`; host is an IP literal, `localhost` or empty |
| `read_header_timeout` | `5s` | Time allowed to read request headers |
| `read_timeout` | `15s` | Time allowed to read the whole request, body included |
| `write_timeout` | `30s` | Time allowed for everything after the headers were read |
| `idle_timeout` | `1m` | Keep-alive idle limit |
| `shutdown_timeout` | `15s` | Grace period for in-flight requests on shutdown |
| `max_header_bytes` | `65536` | Request header limit, 1024 to 1 MiB (`431` when exceeded) |

**`proxy`** (shared by all routes)

| Field | Default | Meaning |
|---|---|---|
| `dial_timeout` | `3s` | Connecting to an upstream |
| `tls_handshake_timeout` | `5s` | TLS handshake with `https` upstreams |
| `response_header_timeout` | `8s` | Waiting for upstream response headers |
| `request_timeout` | `10s` | Whole upstream exchange, including streaming the response |
| `idle_conn_timeout` | `90s` | Idle pooled upstream connections |
| `max_idle_conns` | `100` | Idle connections kept, all upstreams |
| `max_idle_conns_per_host` | `16` | Idle connections kept per upstream |
| `max_conns_per_host` | `128` | Concurrent connections per upstream |
| `max_request_body_bytes` | `1048576` | Largest accepted request body (maximum 16 MiB) |
| `max_buffered_body_bytes` | `67108864` | Budget for body buffers across all in-flight requests (must be at least the limit above). Logical accounting of the buffers the gateway allocates, **not** a limit on process memory |

With routes configured, `server.read_timeout + proxy.request_timeout` must be less than
`server.write_timeout`; otherwise a slow upstream would drop the connection instead of
producing a `504`, so the configuration is rejected with an explanation.

**`upstreams[]`**: `name` (unique, `A-Za-z0-9._-`, up to 64 characters) and `url`
(`http://host:port` or `https://host:port`; no credentials, path, query or fragment).

**`routes[]`**: `path_prefix` (starts with `/`, segments of `A-Za-z0-9-._~`, no trailing slash,
not `/`, not under `/healthz` or `/_gateflow`), exactly one nonempty `upstream` or
`upstream_pool` (a configured name), and `strip_prefix` (default `false`).

**`upstream_pools[]`**: unique `name`, nonempty list `upstreams` of distinct existing names,
and `algorithm` (`round_robin` or `least_connections`). At most 128 pools and 256 total
memberships. Routes referencing the same pool share its counters.

**`health_check`**: global pooled-backend probe policy.

| Field | Default | Meaning |
|---|---|---|
| `path` | `/healthz` | Absolute unescaped path, no query, dot or empty segments; root allowed |
| `interval` | `2s` | Delay after each completed probe, minimum 100ms |
| `timeout` | `1s` | Whole probe deadline, positive and no greater than interval |

Pooled members start unavailable until a 2xx probe; one failure excludes a member, one success
restores it. No redirects are followed. Each membership has its own worker. Fixed upstream
routes keep their Phase 1 behavior and are not health-gated. No cross-backend retries.

### Load balancing demo

Run the existing two mock upstreams on ports 9001 and 9002, and start GateFlow with
`configs/pool-demo.json` instead of `configs/demo.json`. Wait until both health transitions are
logged. In Windows CMD:

```bat
for /L %i in (1,1,6) do @curl.exe -s http://127.0.0.1:8080/api/rr/42
curl.exe -i http://127.0.0.1:8080/api/lc/42
```

Round robin alternates healthy members. Stop one mock process, wait for its unhealthy
transition, and repeat: only the remaining member should answer. Stop both and wait for
health checks: pooled routes return 503 while gateway `/healthz` remains 200. Restart a
mock, wait for its healthy transition, and repeat to verify recovery. Least connections
counts active proxy exchanges, not TCP sockets; equal counts use rotating tie breaks.

Durations are strings such as `"500ms"` or `"1m"`.

## Behaviour to know about

- `/healthz` reports that the process is alive; it says nothing about upstreams. Unknown paths
  return `404`; other methods on `/healthz` return `405` (`HEAD` works).
- Request bodies are read completely (up to the limit) before anything is sent upstream, so an
  oversized request never causes an upstream side effect. There are no streaming uploads. Each
  body gets one buffer of exactly the reserved size (the declared length, or the full limit for
  chunked bodies) that stays charged to `max_buffered_body_bytes` until the request ends; when
  the budget is full the gateway answers `503`. This budget does not bound the gateway's total
  heap or RSS.
- **Request trailers are not supported**: a request with a `Trailer` header, or carrying trailers
  after a chunked body, gets `400` instead of having them dropped or forwarded.
- Paths are percent-decoded once and rejected with `400` (never cleaned, never redirected) if
  they contain `.` or `..` segments, empty segments, encoded or raw `/` and `\`, `;` (also
  encoded), control characters, invalid UTF-8, raw non-ASCII bytes, malformed escapes, or
  **nested encodings** such as `%252f`. Encoded Unicode (`%E2%82%AC`) and a literal percent
  (`100%25`) are fine. This reduces, but cannot eliminate, differences between the gateway and
  an upstream framework's path handling; see ARCHITECTURE.md section 2.3.
- Go's HTTP transport can transparently retry an idempotent request on a connection the upstream
  had already closed. GateFlow itself never retries.
- Failures are logged as `upstream request failed` / `response copy failed` with a `class`
  (`timeout`, `connect`, `tls`, `malformed_response`, `connection_closed`, `upstream`), the route,
  the upstream name, a standard method and the status. Raw error text, paths, query strings and
  headers are not logged.
- Limitations are listed in [ARCHITECTURE.md](ARCHITECTURE.md) section 13.

## Test

```sh
gofmt -l .           # must print nothing
go vet ./...
go test ./...
go test -race ./...  # requires cgo and a compatible C compiler; CI runs it on Linux
```

## Route access policies (Phase 3A)

Policies are opt-in on the matched route, not inherited from a less-specific route.
Existing configurations remain unchanged. Fields:

- `api_key_envs`: optional nonempty array of up to 32 distinct environment variable names
  (uppercase letters, digits after the first character, underscores). At startup each must
  contain a distinct API key of 16–256 visible ASCII characters, excluding comma.
  Send exactly one `X-API-Key` header. Missing, invalid or duplicate credentials return
  401. Keys are compared as fixed-length hashes and the consumed header is removed from the
  request before forwarding. The gateway reserves and strips `X-API-Key` and its
  underscore aliases on every forwarded route, including public routes.
  Change keys by restarting the gateway. Never put real keys into JSON or commit them.
- `rate_limit`: optional object with required integer fields
  `requests_per_second` (1–10000), `burst` (1–10000) and `max_clients` (1–4096).
  Total bucket capacity across routes is capped at 65536. Authenticated identities are
  configured keys; public identities are TCP peer IP addresses (not forwarded headers).
  Each bucket starts full, refills continuously, and consumes one token per admitted request.
  Rejections return 429 with a whole-second `Retry-After` value. At capacity only a fully
  refilled oldest bucket may be replaced; otherwise a new identity is rejected.
- Authentication and rate limiting run before body buffering and upstream selection.
  Admitted attempts are charged even if the upstream fails; no refunds or retries.
  The liveness endpoint remains independent. Limits are local to this process and reset on
  restart.

`configs/policy-demo.json` illustrates both policies. Set a locally generated random value
in the `GATEFLOW_DEMO_KEY` environment variable before starting GateFlow with that config;
start the mock upstream on port 9001 as in the earlier demo. Without that variable startup
fails. The listener uses cleartext HTTP for loopback development; do not send real credentials
over an untrusted connection. Authentication alone is not a complete abuse-defense strategy.

## Circuit breakers (Phase 3B)

Each upstream may opt into a `circuit_breaker` object with required fields
`failure_threshold` (1–1000 consecutive failures) and `open_timeout` (100ms–1h duration).
Without the object, existing behavior is unchanged. The state is shared for a named upstream
across fixed routes and pools (different names have independent state).

- Closed: admit normal traffic; upstream 5xx responses, transport errors and request deadlines
  before response headers count as failures. Non-5xx final response headers reset the count.
  A client cancellation before headers is neutral. Outcomes are applied in completion order.
- Open: fail fast with 503 for fixed routes; pools skip the member and can select another
  healthy, eligible member. No failed request is replayed.
- Half-open: after cooldown, the next eligible request reserves the sole recovery trial.
  Non-5xx headers close the breaker; failure or an inconclusive trial starts a fresh cooldown.
  Stale completions from an older state cannot change the current state.

Breaker decisions are based on response headers or an error before headers, not on later body
streaming failures. Active health probes remain separate: they do not close or open breakers.
A pool member must pass active health and breaker eligibility. State is local and resets on
restart. The liveness endpoint is unaffected.

For the local mock on port 9001, use `configs/breaker-demo.json`. Two immediate requests to
`/api/breaker/42?status=500` return the upstream's 500; a normal request during the following
15-second cooldown returns 503. A normal request after cooldown is the recovery trial and
should return 200. GateFlow logs only configured upstream name and breaker state on transition.


## Observability and dashboard (Phase 4)

Run a users mock on port 9001 and GateFlow with `configs/observability-demo.json`.
All observability options default to false. Metrics and dashboard require a numeric loopback
listener and reject Host values that are not numeric loopback addresses (use
`127.0.0.1` or `[::1]`, not `localhost`). This reduces DNS-rebinding exposure
but is not authentication. Do not expose these endpoints through another proxy.

```bat
curl.exe -i http://127.0.0.1:8080/api/users/42
curl.exe -i http://127.0.0.1:8080/nope
curl.exe -sS http://127.0.0.1:8080/_gateflow/metrics
```

The scrape includes completed handler outcomes by configured route, cumulative
latency buckets (seconds), active handlers, selected upstream attempts and active
attempts, pool-member health and circuit state. Rate and latency quantiles can be
derived externally from counter deltas and histogram buckets; no percentile is
claimed from a single scrape. Metrics are process-local and reset on restart.
The exact metrics path is excluded from accounting, and access logs omit raw
paths, queries, client addresses, headers, bodies and raw errors. Dashboard work
is embedded in the binary; see below.


### Live traffic dashboard

The observability demo enables `metrics`, `access_log` and `dashboard`.
Start the users mock and gateway as described above; open
[the local dashboard](http://127.0.0.1:8080/_gateflow/dashboard) in your browser.

The dashboard samples a same-origin JSON snapshot every two seconds, keeping up
to 60 intervals in tab memory. It shows lifetime request outcomes, active
requests, interval throughput, interval mean handler duration, a latency bucket
distribution, per-route and per-upstream counters, pool health and circuit states.
Rates and interval latency come from counter deltas, not synthetic data.
Liveness/unmatched handlers count in overall request statistics just as in the
metrics endpoint. Dashboard requests themselves do not enter traffic metrics.
The first sample has no rate; idle intervals have no mean latency. Pausing,
disconnecting or detecting a restart clears the interval baseline.

`observability.dashboard` requires metrics and is disabled by default.
The assets and snapshot are served at exact reserved paths, GET/HEAD only,
and the dashboard rejects nonnumeric/non-loopback Host values. No CDNs,
frontend installation or Node runtime are needed. The admin surface is not
authenticated; never publish it or reverse-proxy it to untrusted networks.

Optional frontend logic tests, with Node installed for development:
```sh
node --test internal/gateway/dashboard/app.test.cjs
```
These test the client calculations and state transitions with a mock DOM;
they are not browser rendering or end-to-end gateway tests.


## Optional shared Redis rate limiting (Phase 5A)

Use a disposable Redis 7+ instance bound to numeric loopback, with
`maxmemory-policy noeviction`. Do not expose Redis or the admin dashboard.
The two supplied configs select Redis for `/api/shared` and use identical
policies and namespace with different listener ports:

```bat
bin\mock-upstream.exe -name users -listen 127.0.0.1:9001
bin\gateflow.exe -config configs\redis-demo.json
bin\gateflow.exe -config configs\redis-demo-second.json
```

Run these in separate terminals. Send a rapid burst across both ports in a
fourth terminal:

```bat
curl.exe -i http://127.0.0.1:8080/api/shared/42 & curl.exe -i http://127.0.0.1:8081/api/shared/42 & curl.exe -i http://127.0.0.1:8080/api/shared/42
```

Within one refill interval from a full bucket, two admissions succeed and
additional requests are limited (429). If Redis becomes unavailable, shared
routes return 503 and never fall back to local quotas; liveness still works.
Redis restarts without preserved state or key eviction reset quotas, so this
is a local engineering demo, not a high-availability or strict durability claim.

To run the real Redis integration test (opt-in, no global Redis mutations):
```bat
set "GATEFLOW_TEST_REDIS_ADDR=127.0.0.1:6379"
go test -race -count=1 -run "^TestRedisSharedQuotaIntegration$" ./internal/gateway
set "GATEFLOW_TEST_REDIS_ADDR="
```

Default routes keep the local token bucket. For shared state, set
`rate_limit.backend` to `redis` and supply the root `redis` object
(address, namespace, bounded timeout). Every instance must use the same Redis
address, namespace, route prefix, rate/burst/cap and API-key environment names
in the same order with equivalent credentials. Policies with different
settings use different quota keys. Shared limiting uses integer-microsecond
virtual refill times and atomic Redis Lua evaluation; see architecture for
limitations. Redis is not required by normal tests or the normal executable.
