# GateFlow architecture

Sections marked **[Implemented]** exist and are tested. Sections marked **[Planned]** are design
contracts only; no code for them exists and nothing in the configuration accepts them yet.

## 1. System boundaries [Implemented + Planned]

GateFlow is a single Go process (modular monolith). It sits between clients and operator-defined
upstream HTTP services.

- Inside the boundary: HTTP listener, configuration, routing, authentication, rate limiting,
  load balancing, health checking, circuit breaking, metrics, logging.
- Outside the boundary: upstream services, TLS termination in front of the gateway, any
  orchestrator, and (optionally, later) Redis.

Out of scope for the initial release unless specifically approved: streaming responses,
protocol upgrades (WebSocket), dynamic or hot-reloaded configuration, service discovery, mTLS to
upstreams, and anything requiring a database.

GateFlow is not described as distributed, production-ready or high-performance. Those words need
recorded evidence (multi-instance tests, load benchmarks).

## 2. Implemented architecture (Phase 0) [Implemented]

```text
cmd/gateflow        entry point: flags, wiring, signal handling
internal/config     JSON loading, defaults, validation
internal/server     http.Server, /healthz, bounded graceful shutdown
```

- `main` loads and validates config **before** binding a socket, then listens, then hands the
  listener and a signal-aware context to `server.Serve`.
- `server.Serve` runs `http.Server.Serve` in one goroutine and blocks on either a listener error
  or context cancellation. Shutdown has five distinct stages, and only some are guarantees:

  | Stage | What happens | Guaranteed? |
  |---|---|---|
  | Listener shutdown | `Shutdown` closes the listener first; new connections are refused | Yes |
  | Graceful draining | Idle connections are closed; active requests may finish until `shutdown_timeout` | Best effort, bounded by the deadline |
  | Forced connection closure | At the deadline `Close` closes every remaining connection immediately | Yes, for connections |
  | Cooperative request-context cancellation | Closing a connection cancels that request's `context` | Only stops code that watches `r.Context()` |
  | Joining background goroutines | `Serve` waits for the one goroutine it started | Only for goroutines the gateway owns |

  Go cannot kill a goroutine, and `net/http` does not wait for handler goroutines. A handler that
  ignores its request context keeps running after its connection is closed and after `Serve` has
  returned (a test demonstrates this). Phase 1 proxy code must therefore derive every upstream call
  from `r.Context()`, and future gateway-owned goroutines (health checkers and similar) must be
  joined by their owner before `Serve` returns.
- `Serve` returns `nil` only when the listener stopped because of the shutdown and in-flight
  requests drained before the deadline. A missed deadline, or a listener failure that races with
  cancellation, is returned as an error and never reported as a clean stop.
- Routing uses `http.ServeMux` method patterns: `GET /healthz`. The mux supplies `404` and
  `405` + `Allow`. `/healthz` is liveness only.
- There is no global mutable state and no background worker.

## 3. Configuration policy [Implemented]

- Format: JSON, via `encoding/json` with `DisallowUnknownFields`.
- All fields optional with documented defaults; present fields are validated. Zero or negative
  timeouts are rejected because `net/http` treats zero as "no timeout".
- Durations are Go duration strings (`"5s"`). Numbers are rejected to avoid unit ambiguity.
- Rejected: malformed JSON, unknown fields, trailing JSON values or garbage, any JSON `null`
  (an omitted field takes its default; an explicit `null` is an error, not a request for the
  default), repeated object keys including a repeated `server` object, files over 1 MiB, invalid
  `host:port`, hostnames other than `localhost`/IP literals (no DNS at
  validation time), `read_header_timeout > read_timeout`.
- Field names match case-insensitively (`encoding/json` behaviour), so `LISTEN_ADDR` is the same
  field as `listen_addr`. Repeated-key detection uses the same case-insensitive comparison, so an
  alias cannot hide a repeat.
- Validation problems are reported together. Invalid configuration fails before any listener opens.
- Default bind address is loopback.

Future routing and upstream settings will be added only in the phase that implements them.
Sketch (not accepted today): `routes[]` with `path_prefix`, `upstream_pool`, optional
`strip_prefix`; `upstreams[]` with fixed `url`s; `rate_limit`, `auth`, `circuit_breaker` blocks.

## 4. Request lifecycle [Planned]

```text
reception → validation → route match → authentication → rate limiting
  → eligible upstream selection + reservation → reverse proxy
  → completion accounting → metrics + logging
```

1. **Reception**: `http.Server` with explicit timeouts and a bounded header size.
2. **Validation**: reject malformed requests, over-size bodies (`http.MaxBytesReader`), invalid
   `Host`, dot-segments and encoded separators in paths.
3. **Route match**: see section 5.
4. **Authentication**: API key checked with constant-time comparison; failures never reveal
   whether a key exists.
5. **Rate limiting**: per-identity token bucket (section 8).
6. **Selection and reservation**: balancer picks an eligible upstream and increments its
   in-flight counter in one atomic step (section 6).
7. **Proxy**: `httputil.ReverseProxy` using `Rewrite` (never the legacy `Director`).
8. **Completion accounting**: a single `defer` releases the reservation and records the outcome,
   whatever the exit path.
9. **Metrics and logging**: bounded-cardinality labels; secrets redacted.

## 5. Routing semantics (must be fixed before Phase 1 code) [Planned]

- **Matching**: on the cleaned request path, by whole path segments. Prefix `/api` matches `/api`
  and `/api/x`, never `/apix`. Prefixes start with `/` and have no trailing slash (except root).
- **Overlap**: longest matching prefix wins. Two routes with identical prefixes are a
  configuration error. There is no implicit ordering and no regex.
- **Query strings**: forwarded unchanged.
- **Path rewriting**: off by default (path forwarded as received). `strip_prefix: true` removes
  the matched prefix and guarantees the upstream path starts with `/`. No other rewriting.
- **Reserved paths**: `/healthz` and everything under `/_gateflow/` belong to the gateway. Routes
  that equal or shadow them are rejected at config load.
- **No match**: `404` from the gateway; never forwarded to a default upstream.
- **Method filtering**: optional per route; unsupported method gives `405`.

## 6. Concurrency ownership [Planned]

Each package owns its state and exposes methods, not fields.

| State | Owner | Rule |
|---|---|---|
| Upstream pool, in-flight counters | `balancer` | Selection and reservation happen under one lock or one CAS loop, so two requests cannot both pick the last free slot or skew Least Connections. |
| In-flight counter release | proxy handler | One `defer release()` created at reservation time; runs on success, error, panic and client cancellation. Release is idempotent. |
| Health status | `health` | One goroutine per upstream, started with a context and joined on shutdown. Status stored atomically; the balancer only reads it. |
| Circuit breaker | `breaker` | State machine closed → open → half-open under a mutex. Half-open admits at most N concurrent probes; extra requests fail fast. Transitions are timestamp-driven, with no timer goroutines. |
| Rate-limit buckets | `ratelimit` | Map keyed by identity, sharded or mutex-protected, with a hard cap and idle eviction so memory is bounded under key-churn attacks. |
| Metrics | `metrics` | Atomic counters and fixed bucket histograms; label values drawn from a closed set (route name, status class), never raw paths or client input. |

Rules for all goroutines: owned by a component, started with a `context`, stopped by cancelling
it, and covered by a test that checks it exits.

## 7. Health checks versus circuit breakers [Planned]

- **Active health checks** probe an upstream on a schedule independent of user traffic. They find
  dead upstreams before users do and detect recovery. Probes have their own timeout and are
  cancelled at shutdown.
- **Circuit breakers** are passive: they observe real request outcomes and open when failures
  exceed a threshold, stopping traffic that is failing now. They protect an upstream that still
  answers probes but fails real requests.
- An upstream is eligible only if the active check says healthy **and** its breaker admits the
  request. The two signals are kept separate and combined only at selection time.

## 8. Rate limiting [Planned]

In-memory token bucket, one per identity (API key, else client IP). Refill is computed from
elapsed time on access, with no per-bucket goroutine. The identity map is capped and evicts idle
entries. Client IP comes from the TCP peer unless the peer is a configured trusted proxy
(section 9). Redis-backed shared limiting is an optional capability of Phase 5; the gateway must run
fully without Redis.

## 9. Security model [Planned unless noted]

- **Open proxy / SSRF**: upstream URLs come only from operator configuration and are validated at
  load. Request data (path, query, headers) never selects a destination host. [Principle applies
  from Phase 1 onward.]
- **Forwarded headers**: strip inbound `Forwarded`, `X-Forwarded-*` and `X-Real-IP` unless the
  peer is a trusted proxy; set fresh values from the TCP peer. Remove hop-by-hop headers (the
  default `ReverseProxy` behaviour, verified by tests).
- **Request limits**: bounded header size, body size cap per route, and timeouts at every stage.
- **Secrets**: API keys stored hashed in configuration; never logged; redacted in any dump. No
  credentials in example files. [No secrets exist in Phase 0.]
- **Admin surface**: reserved prefix only, loopback-bound by default, not exposed through routes.
- **Health output**: static body, no host or config data. [Implemented]
- **Loopback default bind**. [Implemented]

## 10. Failure handling [Planned unless noted]

- **Timeouts and cancellation**: every outbound call uses a context derived from the inbound
  request, so client disconnects cancel upstream work. The transport sets dial, TLS-handshake,
  response-header and idle timeouts. Server timeouts are [Implemented].
- **Retries**: none by default. Any future policy must account for method safety/idempotency,
  replayable bodies, remaining deadline and whether response bytes were already sent.
- **Connection reuse**: one shared `http.Transport` per gateway with bounded idle connections per
  host; response bodies are always drained or closed.
- **Upstream errors**: `502` for connection failures, `504` for timeouts, `503` when no upstream is
  eligible or a breaker is open. Upstream error detail is logged, not returned.
- **Graceful shutdown**: stop accepting, drain in-flight requests until `shutdown_timeout`, force
  close the remaining connections, rely on request-context cancellation to stop handlers and
  upstream calls, join gateway-owned goroutines (health checkers), then exit. Stages and their
  guarantees are in section 2. [Listener, draining and forced closure Implemented; the rest
  Planned]

## 11. Trade-offs and decisions

| Decision | Reason | Cost |
|---|---|---|
| Standard-library HTTP and `ReverseProxy` | Fewer dependencies, battle-tested, easy to review | Less built-in routing power; we implement prefix routing ourselves |
| `ReverseProxy.Rewrite` over `Director` | Safer header handling (`Director` lets inbound `X-Forwarded-*` through unless removed) | Requires Go 1.20+ (satisfied) |
| JSON config | No dependency, strict decoding built in | No comments; less pleasant to hand-edit than YAML/TOML |
| Duration strings | Unambiguous units | Slightly more verbose |
| `http.ServeMux` method patterns for Phase 0 | Correct 404/405 for free | Default error bodies are plain text, not JSON |
| Config-validation tied to IP literals | Deterministic, no DNS at load | Operators cannot bind by hostname |
| In-memory rate limiting first | Simple, no infrastructure | Limits are per process only |
| Module path `github.com/akshat3021/GateFlow` | Matches the owner's repository, so `go install` and imports work once pushed | Module paths are case-sensitive; imports must keep the capitalisation |
| Reject `null` and repeated keys with a token-walk pass over the already-validated JSON | `encoding/json` silently keeps defaults for `null` and the last value for repeats; the pass is about 40 lines and needs no dependency | Document is scanned twice (it is capped at 1 MiB) |
| No access logging in Phase 0 | Not required; avoids deciding log fields before routing exists | No per-request logs yet |

## 12. Phase roadmap

This organization is approved by the supervisor and must not be reordered without
supervisor authorization.

| Phase | Scope | Status |
|---|---|---|
| 0 | Architecture, requirements, repository foundation and development environment | Implemented; corrections applied; awaiting final approval |
| 1 | Core HTTP reverse proxy, routing and mock upstream services | Not started |
| 2 | Concurrent load balancing and upstream health management | Not started |
| 3 | Authentication, rate limiting, circuit breakers and reliability policies | Not started |
| 4 | Metrics, logging and monitoring dashboard | Not started |
| 5 | Distributed functionality, concurrency verification, security review, failure simulation and benchmarking | Not started |
| 6 | Deployment, public documentation and release | Not started |
| 7 | Resume integration and interview preparation | Not started |

Each phase needs explicit authorization after supervisor review.
