# GateFlow architecture

Sections marked **[Implemented]** exist and are tested. Sections marked **[Planned]** are design
contracts only; no code for them exists and nothing in the configuration accepts them yet. Status
by phase is in section 12; limitations of what exists today are in section 13.

## 1. System boundaries [Implemented + Planned]

GateFlow is a single Go process (modular monolith). It sits between clients and operator-defined
upstream HTTP services.

- Inside the boundary: HTTP listener, configuration, routing, authentication, rate limiting,
  load balancing, health checking, circuit breaking, metrics, logging.
- Outside the boundary: upstream services, TLS termination in front of the gateway, any
  orchestrator, and optional Redis.

Out of scope for the initial release unless specifically approved: streaming responses,
protocol upgrades (WebSocket), dynamic or hot-reloaded configuration, service discovery, mTLS to
upstreams, and anything requiring a database.

GateFlow is not described as distributed, production-ready or high-performance. Those words need
recorded evidence (multi-instance tests, load benchmarks).

## 2. Implemented architecture (Phases 0-5B) [Phase 5C accepted; Phase 6 candidate]

```text
cmd/gateflow        entry point: flags, wiring, signal handling
cmd/mock-upstream   demonstration upstream (not part of the gateway)
internal/config     JSON loading, defaults, validation, upstream URL rules
internal/server     http.Server, timeouts, bounded graceful shutdown
internal/gateway    request-target validation, routing, body policy, ReverseProxy, pool selection and health workers
```

`main` loads and validates config, builds the gateway (no sockets), then listens, starts health workers with a signal-aware context, then hands the
listener and that context to `server.Serve`; after `Serve` returns it calls
`gateway.Close`. Invalid configuration therefore never opens a port. There is no global mutable
state; the gateway's route table, transport and proxies are built once and are read-only.

### 2.1 Request lifecycle

```text
net/http parses the request
  -> gateway.ServeHTTP
     1. origin-form check: CONNECT, absolute-form and "*" targets      -> 400
     2. request-target validation (path and query)                      -> 400
     3. reserved paths: /healthz (GET/HEAD) answered; /_gateflow/* 404
     4. route match (longest whole-segment prefix)                      -> 404, no upstream contact
     5. protocol-upgrade check                                          -> 501
     5a. optional matched-route authentication / rate limiting -> 401 / 429
     6. body policy: 413 / 503 / 408 / 400 before any upstream contact
     7. pooled route: choose healthy member + reserve slot -> 503 if none
     8. request deadline (proxy.request_timeout)
     9. ReverseProxy.Rewrite -> shared Transport -> selected or fixed upstream
    10. response streamed back; failures before the first byte -> 502 / 504
    11. deferred release of reservation and body budget
```

`gateway.ServeHTTP` does its own dispatch instead of using `http.ServeMux` on purpose. The mux
answers unclean paths (`//`, `.`, `..`) with a `301` redirect to the cleaned path, which is exactly
the silent normalization the gateway must not do. Rejected requests get `400`; no redirect is ever
issued, and no upstream is contacted.

### 2.2 Routing semantics

- **Match unit**: whole path segments, compared after percent-decoding each segment exactly once.
  `/api/users` matches `/api/users`, `/api/users/` and `/api/users/42`, never `/api/usersabc`.
  `%75` is `u`, so `/api/%75sers/1` also matches (it is the same path under RFC 3986).
- **Case**: matching is case-sensitive.
- **Overlap**: longest prefix wins. The route list is sorted once at startup (segment count
  descending, then prefix text), so the result never depends on configuration order. Duplicate
  prefixes are rejected at load. Prefix matching is a linear scan over the sorted routes, and it
  is cheap: it stops at the first match and compares at most the segments of each route, so it
  costs at most R x min(S, longest route) segment comparisons (R routes, S request segments),
  and allocates nothing. It does not dominate the cost of a request, because **path parsing does
  allocation and work proportional to the path**: validating and decoding the request target
  takes O(L) time for a path of L bytes and allocates O(L) space, namely the raw and decoded
  segment slices and strings (O(S) slice headers plus O(L) bytes). No trie is used because R is
  small and a scan is easier to verify.
- **No match**: `404` from the gateway; there is no default upstream and no root catch-all route
  (a `/` prefix is rejected at load).
- **Reserved**: `/healthz` and everything under `/_gateflow` belong to the gateway. Config
  validation rejects routes that equal or sit under either. `/healthz/x` is a 404, never proxied.
- **Prefix stripping**: off by default. With `strip_prefix: true` the matched segments are removed
  and the upstream path starts with `/`: `/api/users` -> `/`, `/api/users/42` -> `/42`.
- **Query**: forwarded byte for byte (order, repeated keys, percent-encoding, a trailing `?`).
- **Upstream base paths** are not supported; upstream URLs are origins (`http://host:port`).

### 2.3 Request-target validation (RawPath and escaped paths)

The gateway validates `r.RequestURI`, the bytes the client actually sent, not Go's parsed
`r.URL.Path`, and forwards those same bytes. For the upstream it sets `URL.Path` to the decoded path
and `URL.RawPath` to the client's raw path, so `URL.EscapedPath()` returns the original encoding.
Valid escapes such as `%20`, `%C3%A9`, `%E2%82%AC` and `%25` arrive unchanged.

Each path segment is percent-decoded **exactly once**, then checked. A request is rejected with
`400` (never cleaned, never forwarded) when:

| Check | Rejected input | Why |
|---|---|---|
| Raw characters | raw `\`, `;`, space, `#`, `\|`, `[`, `]`, non-ASCII bytes, malformed escapes (`%zz`, `%2`, lone `%`) | Must be percent-encoded to be unambiguous |
| Empty segments | `//`, `/a//b`, `/a//` | Some servers merge slashes, others do not |
| Dot segments, also encoded | `.` / `..`, `%2e`, `%2E%2e`, `.%2e` | Resolved differently by different parties |
| Encoded delimiters after decoding | `%2f`, `%5c` (separators), `%3b` (`;`) | The same characters are rejected whether raw or encoded |
| Invalid UTF-8 after decoding | `%FF`, `%80`, truncated `%E2%82`, surrogates, overlong `%C0%AF` / `%C1%9C` / `%E0%80%AF` | Overlong forms are classic encodings of `/` and `\`; decoders disagree on what to do with invalid bytes |
| Control characters after decoding | C0, DEL and C1 (`%00`, `%0a`, `%7f`, `%C2%85`) | Injection and truncation |
| Nested percent-encoding | any decoded segment that still contains a well-formed `%XX` (`%252f`, `%255c`, `%252e%252e`, `%25252f`, `%2541`, `%25%32%66`) | A second decoder would turn it into a separator, a dot segment or another prohibited character; rejecting every remaining escape covers any nesting depth |

**Literal percent signs stay supported** when the decoded text does not form an escape:
`100%25` (decodes to `100%`), `%25`, `50%25off` are accepted and forwarded as sent. `50%25ab` and
`%2541` are rejected, because their decoded form (`50%ab`, `%41`) is itself a valid escape. A
legitimate value that looks like an escape after one decode therefore cannot be sent in a path
segment; it must be sent in the query or a body.

Accepted by design: encoded Unicode (`%E2%82%AC`, `%F0%9F%98%80`, CJK), and encoded `?` and `#`
(`a%3Fb%23c`), which are ordinary data once encoded. Route matching sees only the decoded,
checked segments, so `/api/%75sers/1` matches `/api/users` (same path under RFC 3986) while
`/api/%2575sers/1` is a `400` rather than a second-decode match.

Queries are opaque: they are not decoded, and are rejected only for `;`, malformed escapes, control
or non-ASCII bytes and `#`, which are the inputs on which `ReverseProxy` would silently drop or
re-encode (and reorder) a query. A well-formed query is forwarded byte for byte.

**Residual differences.** This policy narrows how far the gateway and an upstream can disagree
about a path; it does not remove every difference, and nothing here is a promise about how a
particular upstream framework behaves. Not covered:

- Unicode normalization: an upstream that applies NFKC or similar could map a valid, accepted
  character such as U+FF0F (fullwidth solidus) to `/`, and an upstream that case-folds may treat
  `/API` and `/api` alike while the gateway's routing is case-sensitive.
- File-system semantics: Windows-style trailing dot or space stripping (`...`, `a.`), reserved
  device names, and Unicode-aware file systems are accepted by the gateway as ordinary segments.
- Frameworks that decode before splitting the query (`%3F`, `%23` becoming query or fragment
  delimiters) or that decode `+` in paths.
- Trailing-slash and empty-final-segment handling (`/a` versus `/a/`), which differ between
  frameworks; the gateway forwards both exactly as received.
- Upstreams that decode more than once for other reasons; the gateway only rejects the nested
  encodings it can see in the decoded segment.
- Anything an upstream does with the *query* string.

Operators should treat upstream path handling as a separate security boundary and keep upstreams
reachable only through the gateway.

### 2.4 ReverseProxy and the `Rewrite` decisions

One `httputil.ReverseProxy` exists per route, all sharing one `http.Transport`. Only `Rewrite` is
used, never `Director`. Facts verified in the Go source:

- With `Rewrite`, Go removes hop-by-hop headers (including those named by `Connection`) before
  calling it, and strips only `Forwarded` and `X-Forwarded-For/Host/Proto`. It does **not** add
  `X-Forwarded-For`, and it passes other `X-Forwarded-*` headers and `X-Real-IP` through.
- `Rewrite` here: sets scheme and host from the route's upstream (never from the request); sets
  `Out.Host` to the upstream host so the upstream sees its own name; sets the path and query as in
  2.2/2.3; removes every `Forwarded`, `X-Real-IP` and `X-Forwarded-*` header, comparing names with
  `_` read as `-` (frameworks treat `X_Forwarded_For` as `X-Forwarded-For`); removes `Expect` (the
  body is already read); then sets `X-Forwarded-For` to the TCP peer IP and `X-Forwarded-Proto` to
  `http` or `https`. `X-Forwarded-Host` and `Forwarded` are not generated, because the only
  source for them is the client-controlled `Host` header.
- Credentials (`Authorization`, `Cookie`) are ordinary end-to-end headers and are forwarded; they
  are never logged.
- Upstream redirects are not followed. A `3xx` and its `Location` reach the client unchanged, so a
  `Location` that names an internal address is not rewritten.
- Responses are streamed; upstream `4xx`/`5xx` are forwarded as is.

### 2.5 Transport reuse, limits and automatic retries

One `http.Transport` is built at startup. It sets: dial timeout, TLS handshake timeout, response
header timeout, idle connection timeout, `MaxIdleConns`, `MaxIdleConnsPerHost`, `MaxConnsPerHost`,
`MaxResponseHeaderBytes` (256 KiB, constant). It has `Proxy` unset (environment proxy variables
are ignored), `ForceAttemptHTTP2` off (upstream traffic is HTTP/1.1), `DisableCompression` on
(the gateway neither adds `Accept-Encoding` nor decodes bodies), and TLS 1.2 minimum with normal
certificate verification (there is no option to skip it). `Gateway.Close` calls
`CloseIdleConnections`; in-flight requests end through their own contexts.

GateFlow adds no application-level retries. Go's transport has its own behaviour, so it is **not**
true that every request is transmitted exactly once: on a *reused* idle connection that the
upstream had already closed, the transport transparently retries when nothing had been written, or
when the request is idempotent (GET, HEAD, OPTIONS, TRACE, or has an `Idempotency-Key` header) and
the connection failed before any response byte, provided the request has no body or a replayable
one. The gateway sets no `GetBody`, so requests carrying a body are not replayed. An idempotent
request can therefore, rarely, reach an upstream twice.

### 2.6 Timeout model

| Setting | Covers |
|---|---|
| `server.read_header_timeout` | reading request headers |
| `server.read_timeout` | reading the whole request including the body; bounds a slow-body client (gateway answers `408`) |
| `proxy.dial_timeout`, `proxy.tls_handshake_timeout` | connection setup to the upstream |
| `proxy.response_header_timeout` | waiting for upstream response headers after the request was sent |
| `proxy.request_timeout` | the whole upstream exchange (dial, write, headers **and streaming the response body**), derived from `r.Context()`; starts after the request body is buffered |
| `server.write_timeout` | net/http's deadline for everything after the headers were read: body read + upstream exchange + writing the response |

Because the write deadline spans the upstream exchange, a `504` can only be delivered if
`read_timeout + request_timeout < write_timeout`. Config validation enforces this whenever routes
are configured (health-only configs are exempt, so Phase 0 files keep working). When
`request_timeout` expires after response bytes were sent, the status cannot change: the gateway
aborts the connection and the client sees a truncated response. `request_timeout` is also the
longest a download can take.

### 2.7 Request-body policy

Bodies are **buffered in memory before anything is sent upstream**. This is a deliberate Phase 1
trade-off: an oversized body gets `413` with no upstream side effect, at the cost of latency and
memory, and without streaming uploads.

- `Content-Length` above `proxy.max_request_body_bytes` (default 1 MiB, hard ceiling 16 MiB):
  `413` immediately, before the body is read.
- Chunked or unknown length: read directly into the reserved buffer through `http.MaxBytesReader`; exceeding the limit gives `413`. A genuine EOF terminates an unknown-length body; underlying truncation or framing errors are not treated as successful EOF. The final regression tests for this distinction await execution on a compatible Go toolchain.
- Truncated or stalled bodies: `400` or `408`; nothing is forwarded.
- Accepted bodies are sent upstream with a plain `Content-Length`, never chunked.
- **Request trailers are not supported and are rejected with `400`.** The body is re-sent with a
  fixed `Content-Length`, which cannot carry trailers, so they could only be dropped silently or
  forwarded. Forwarding is unsafe because some frameworks merge trailers into headers, which
  would let a client smuggle `X-Forwarded-For` or `X-Real-IP` past the header scrub; dropping
  would hide data the client meant to send. A request is refused if it has a `Trailer` header
  (declared trailers, with or without a body) or if any trailer is present once a chunked body
  has been read (Go merges undeclared trailers into `r.Trailer` as well). As defence in depth the
  outbound request's `Trailer` is also cleared. Upstream **response** trailers are handled by
  `ReverseProxy` as usual; GateFlow neither modifies nor tests that.

**Body-buffer budget (logical accounting, not a heap bound).** Each buffered body is allocated
once, at exactly the size reserved from the budget: the declared `Content-Length`, or the full
`max_request_body_bytes` when the length is unknown (chunked). There is no growth and no second
buffer, so the bytes charged equal the capacity allocated, and the reservation stays charged until
the request finishes, success, error or cancellation alike. If the reservation does not fit in
`proxy.max_buffered_body_bytes` (default 64 MiB) the request gets `503` with `Retry-After: 1`;
this is a real capacity condition, not an upstream-health judgement. Requests without a body use
no budget.

What the budget does **not** bound: the process heap or RSS. It does not count per-request
overhead (headers, request structures, the `MaxBytesReader` and a one-byte probe), connection
buffers, upstream response buffering, other goroutines, or memory that was released but not yet
garbage-collected (a buffer is released when the handler returns, which can precede its
collection, and the transport may touch the body briefly after an early upstream response). An
unknown-length body always costs a full `max_request_body_bytes` reservation and allocation, even
if the body is tiny; with the defaults that is at most 64 chunked requests in flight. If streaming
were chosen instead, the upstream could receive partial data before an overflow was noticed;
GateFlow does not do that.

### 2.8 Failure mapping

| Situation | Response |
|---|---|
| Malformed or unsafe request target, proxy request form | `400` |
| No matching route, reserved path | `404`, no upstream contact |
| Body over limit | `413` |
| Body stalled past the server read timeout | `408` |
| Body buffer budget exhausted | `503` + `Retry-After` |
| No healthy member in a pool | `503` (fixed body, no upstream contact for this request) |
| Protocol upgrade requested (WebSocket, h2c) | `501` |
| Upstream refused or dropped the connection, bad TLS, bad response head | `502` |
| Upstream or dial/TLS/header timeout, or `request_timeout` expired | `504` |
| Client went away or connection force-closed | no response; request context cancelled; upstream request cancelled |
| Upstream answered with any status | forwarded unchanged |
| Failure after the first response byte | connection aborted; status not replaced |

**Error and log confidentiality.** Gateway-generated bodies are fixed phrases that contain no
upstream address, error text or request data. Raw transport error strings are **never logged
or returned**, because they can contain upstream-controlled bytes (a malformed status line is
quoted back inside the error) as well as addresses. Each failure is mapped to one fixed class
and the log line carries only controlled metadata:

| Field | Source |
|---|---|
| `route`, `upstream` | validated configuration (restricted character sets) |
| `method` | the request method if it is a standard one, otherwise `OTHER` (client-controlled) |
| `status` | the status the gateway sent, or the committed upstream status for copy failures |
| `class` | `timeout`, `connect`, `tls`, `malformed_response`, `connection_closed`, `upstream` |

Messages: `upstream request failed` (before the first response byte), `response copy failed`
(after the status was committed, so the connection is aborted; the body is wrapped so these are
logged too), `client canceled request` / `client canceled response`. Classification may inspect
the error text to choose a class but never emits it. `ReverseProxy.ErrorLog` is set to
`io.Discard` because its messages embed raw error text. Paths, query strings and headers
(credentials, cookies, `Authorization`) are never logged.

Limits of this guarantee: the classes are heuristic (a few use substring matching, so upstream
bytes can influence *which* class is chosen, never the text logged); the standard `net/http.Server`
error log still reports its own server-side messages (for example malformed *client* requests)
through the structured logger; and operators who log at the proxy or OS level see whatever those
layers record.

### 2.9 Shutdown

`server.Serve` runs `http.Server.Serve` in one goroutine and blocks on either a listener error or
context cancellation. Shutdown has five distinct stages, and only some are guarantees:

| Stage | What happens | Guaranteed? |
|---|---|---|
| Listener shutdown | `Shutdown` closes the listener first; new connections are refused | Yes |
| Graceful draining | Idle connections are closed; active requests may finish until `shutdown_timeout` | Best effort, bounded by the deadline |
| Forced connection closure | At the deadline `Close` closes every remaining connection immediately | Yes, for connections |
| Cooperative request-context cancellation | Closing a connection cancels that request's `context`, which cancels the upstream request | Only stops code that watches `r.Context()`; the proxy does |
| Joining background goroutines | `Serve` waits for the one goroutine it started | Only for goroutines the gateway owns |

Go cannot kill a goroutine, and `net/http` does not wait for handler goroutines. Proxy work is
derived from `r.Context()`, so a forced close cancels in-flight upstream requests (a test
demonstrates this). `Serve` returns `nil` only when the listener stopped because of the shutdown
and in-flight requests drained before the deadline; a missed deadline, or a listener failure that
races with cancellation, is returned as an error. Health workers observe the signal context, and `gateway.Close` cancels and joins them
after `Serve` returns, before process exit.

## 3. Configuration policy [Implemented]

- Format: JSON, via `encoding/json` with `DisallowUnknownFields`, plus a token-walk pass.
- Every field is optional with a documented default; present fields are validated. Absent
  `upstreams` and `routes` mean no proxying (health endpoint only): Phase 0 files still work.
- Durations are Go duration strings (`"5s"`). Numbers are rejected to avoid unit ambiguity.
- Rejected: malformed JSON, unknown fields, trailing JSON values or garbage, any JSON `null`
  (omit a field to get its default), repeated object keys including inside array elements, files
  over 1 MiB, invalid `host:port`, hostnames other than `localhost`/IP literals in `listen_addr`
  (no DNS at validation time), `read_header_timeout > read_timeout`.
- Field names match case-insensitively (`encoding/json` behaviour), so `LISTEN_ADDR` is the same
  field as `listen_addr`. Repeated-key detection uses the same case-insensitive comparison.
- Routing rules: upstream names are unique, 1-64 characters from `A-Za-z0-9._-`; upstream URLs
  are `http` or `https` origins with no credentials, fragment, query string or base path (errors
  never echo the URL, so a mistyped password cannot reach logs); route prefixes are unique,
  start with `/`, use only `A-Za-z0-9-._~` segments, have no empty, dot or percent-encoded
  segments, are not `/`, and do not equal or sit under `/healthz` or `/_gateflow`; every route
  names an existing upstream or named pool.
- Numeric limits are range-checked (see README), `max_idle_conns_per_host` may not exceed
  `max_idle_conns` or `max_conns_per_host`, `max_buffered_body_bytes >= max_request_body_bytes`,
  and with routes present `read_timeout + request_timeout < write_timeout`. The last rule is
  evaluated as `request_timeout >= write_timeout - read_timeout` on already-positive values, so it
  cannot overflow `int64`; a sum-based check would wrap negative for durations near the maximum
  and wrongly accept them (boundary tests cover this).
- All problems are reported together with their JSON path (`routes[1].upstream: ...`). Invalid
  configuration fails before any listener opens.
- Default bind address is loopback.

Phase 1 schema deviates from the illustrative contract in one respect: proxy limits live in a
separate top-level `proxy` block (they are shared by all routes, not listener settings), and
`max_header_bytes` is in `server`. Names `upstreams[].name/url` and
`routes[].path_prefix/upstream/strip_prefix` are as proposed.

## 4. Remaining request lifecycle [Partially implemented]

The implemented lifecycle is in section 2.1. Later phases insert into it:

```text
... route match -> authentication -> rate limiting
  -> eligible upstream selection + reservation -> reverse proxy
  -> completion accounting -> metrics + logging
```

1. **Authentication** (Phase 3A): API key checked with constant-time comparison; failures never
   reveal whether a key exists.
2. **Rate limiting** (Phase 3A): per-identity token bucket (section 8).
3. **Selection and reservation** (Phase 2): balancer picks an eligible upstream and increments
   its in-flight counter in one atomic step (section 6). Implemented for pooled routes; fixed
   routes preserve their original semantics.
4. **Completion accounting** (Phase 2/4): a single `defer` releases the reservation whatever the exit path. Outcome accounting is implemented when enabled.
5. **Metrics and logging** (Phase 4A): optional bounded-cardinality labels and allow-listed fields.

## 5. Routing evolution [Planned]

Per-route method filtering (`405` for unsupported methods), a root catch-all route and upstream
base paths were deferred from Phase 1 and need explicit approval and their own tests.

## 6. Concurrency ownership [Partially implemented]

Each package owns its state and exposes methods, not fields.

| State | Owner | Rule |
|---|---|---|
| Upstream pool, in-flight counters | `gateway.pool` | Selection and reservation happen under one lock; all routes using the same pool see the same counters. |
| In-flight counter release | proxy handler | One `defer release()` created at reservation time; runs on success, error, panic and client cancellation. Release is idempotent. |
| Health status | `gateway.pool` and gateway workers | One goroutine per pool membership, started with a context and joined on shutdown. Status is protected by the selection lock. |
| Circuit breaker | `gateway.breaker` | One mutex-protected state per opted-in upstream name, shared across routes and pools. One request reserves half-open; generation guards stale completions. |
| Rate-limit buckets | `ratelimit` | Map keyed by identity, sharded or mutex-protected, with a hard cap and idle eviction so memory is bounded under key-churn attacks. |
| Metrics | `internal/gateway/metrics.go` | Synchronized counters and fixed bucket histograms; label values drawn from configuration or fixed outcomes, never raw paths or client input. |

Rules for all goroutines: owned by a component, started with a `context`, stopped by cancelling
it, and covered by a test that checks it exits.

## 7. Load balancing and health checks [Phase 2 verified]

- A route names one fixed upstream or a configured pool. Pool membership and proxy targets
  are immutable; routes referencing one pool share its health, cursor and active counters.
  The same upstream in multiple pools has independent state. Fixed routes are not health-gated.
- Round robin scans from a rotating cursor until it finds a healthy member. Least connections
  scans eligible members for the lowest number of active proxy exchanges, rotating ties.
  Both are O(M) time and O(1) extra selection space for a pool of M members. Selection and
  increment share one mutex, including health transitions. Release is idempotent and deferred
  immediately, so normal response, error, cancellation or panic unwinds the reservation.
  Body buffering happens before reservation, and response copying is counted until it returns.
- Active probes use a separate, non-reusing transport with the configured deadline, no
  redirects, no forwarded headers and no user-controlled destination or path. Only 2xx response
  headers are required (the body is closed without draining). All members start ineligible.
  A failure immediately removes a member and a success restores it. Existing exchanges
  are not terminated when health changes. One worker per membership probes immediately, then
  waits the configured interval after each result. Up to 256 memberships are allowed.
- Health is necessarily stale between probes; selection may still encounter a failed member
  and return 502 or 504. All-ineligible pools yield 503, independent of process liveness.
  No gateway-level retry or reselection of failed requests is performed.
- Circuit breakers (Phase 3B) observe request outcomes separately from health (section 7.1).
  Weighted selection, health thresholds and passive health are not in this phase.

### 7.1 Upstream circuit breakers [Phase 3B verified]

A named upstream optionally declares `circuit_breaker.failure_threshold` and
`open_timeout`. All fixed routes and pooled memberships with that name share one state;
different names do not share state. Active health is independent and only controls pooled
eligibility. The lock order is pool then breaker; breaker completion never acquires a pool
lock. Selection uses a hint and then atomic breaker admission; a raced-out member is skipped
for this selection. Least Connections and Round Robin retain their existing accounting.

Closed counts consecutive pre-header transport failures, request deadlines and upstream
5xx response headers, in completion order. Non-5xx final headers reset the count. Client
cancellation before headers is neutral. Reaching the threshold opens the circuit for its
configured duration. Open circuits reject traffic; after expiry the first eligible request
reserves the single half-open trial. Successful headers close the circuit; failed or
inconclusive trials reopen it for a fresh cooldown. Generations invalidate completions from
older states. Proxy hooks resolve attempts before forwarding headers, and a deferred neutral
completion handles cancellation or panic. The trial covers the exchange through response
headers, not streaming the entire body; later response-copy failures are logged but do not
affect the breaker. No timer goroutines or cross-backend retries are introduced.

A circuit-open fixed route returns 503. A pool returns 503 when no healthy, breaker-eligible
member can be reserved. Original 5xx/502/504 responses remain unchanged for admitted requests.
No health probe can override a breaker or count as a trial.

## 8. Rate limiting [Phase 3A verified]

Each matched route may opt into a process-local token bucket per identity (authenticated key
index, else canonical TCP peer IP). A configured key is scoped to one route's quota. Forwarded
headers never participate. Policy is not inherited across prefixes. Refill is computed under one
mutex from monotonic elapsed time, using integer credit (one token = one billion units).
Map entries and LRU order are bounded; at capacity only a fully refilled oldest entry may be
evicted, otherwise a new identity gets 429. No timer workers, no per-client cleanup goroutines,
and no token refunds. The aggregate configured capacity is bounded at 65536. Rate limiting
runs before request-body buffering and pool reservation. The default limiter is not shared across processes and does not bound
connection counts or authentication attempts. Phase 5A adds an optional Redis
mode (section 16); trusted-proxy mode remains planned.

## 9. Security model

**Implemented (Phases 1–3B; Phase 3B verified):**

- **Open proxy / SSRF**: upstream URLs come only from operator configuration, are validated at
  load, and are fixed per route. Nothing in a request (path, query, headers, `Host`, absolute-form
  target) selects a scheme, host or port. `CONNECT`, absolute-form and asterisk-form targets are
  rejected, and protocol upgrades are refused. Trusted-operator boundary: anyone who can edit the
  configuration can point the gateway at any address, including private and loopback ones, which
  is legitimate for an internal gateway. This does **not** prevent every form of SSRF: DNS names
  are resolved at each dial (whoever controls that DNS can change the target), redirects from an
  upstream are returned to the client (they could reveal internal addresses) and the gateway
  applies no allow or deny list to resolved IPs.
- **Forwarded headers**: client-supplied `Forwarded`, every `X-Forwarded-*`, `X-Real-IP` (and
  their underscore spellings) are removed; `X-Forwarded-For` and `X-Forwarded-Proto` are generated
  from the TCP connection. No trusted-proxy mode exists yet, so behind another proxy the gateway
  reports that proxy's address. Other vendor identity headers (`X-Client-IP`, `True-Client-IP`,
  `CF-Connecting-IP`, ...) are not touched and must not be trusted by upstreams.
- **Hop-by-hop headers**: removed in both directions, including those named by `Connection`.
- **Request limits**: bounded header size (`431` from net/http), bounded body size with a
  logical body-buffer budget (not a heap bound, see 2.7), timeouts at every stage, bounded
  upstream response headers, request trailers refused.
- **Path safety**: section 2.3. It narrows gateway/upstream disagreement; it does not prove that
  every upstream reads a path the same way (see "Residual differences").
- **Error and log safety**: section 2.8; no raw transport error text is logged or returned.
- **Health output**: static body, no host or config data. [Implemented]
- **Loopback default bind**; the demo mock upstream also binds to loopback. [Implemented]

- **Route authentication**: optional allow-list of environment variable names, resolved before
  the listener opens. Store only SHA-256 digests in policy state; compare every digest using
  fixed-length constant-time comparisons. Invalid, missing and ambiguous header values return
  the same 401. The accepted credential header is consumed before proxying; no raw credentials
  are included in policy error responses. Keys should be generated randomly and supplied via
  the environment. Restart to rotate. This is not a password hashing scheme or TLS substitute.

**Planned:**
- **Admin surface**: reserved prefix only, loopback-bound by default, not exposed through routes.
- **Trusted proxies**: an explicit list of peers whose forwarding headers may be honoured.

## 10. Failure handling

Implemented (details in sections 2.4-2.9): context propagation so client disconnects and forced
closes cancel upstream work; explicit transport and request timeouts; no application retries;
one shared proxy transport with bounded connection pools and a separate health transport; `502`/`504`/`413`/`408` mapping with fixed bodies.

Current and planned:

- **Retries**: none by default. Any future policy must account for method safety/idempotency,
  replayable bodies, remaining deadline and whether response bytes were already sent, and must
  be documented against Go's own transport retries (section 2.5).
- **`503`** when no pooled member is eligible (Phase 2) or body-buffer capacity is exhausted.
  Open breakers and occupied half-open trials are also ineligible (Phase 3B).
- **Graceful shutdown**: stop accepting, drain in-flight requests until `shutdown_timeout`, force
  close the remaining connections, rely on request-context cancellation to stop handlers and
  upstream calls, join gateway-owned goroutines (health checkers), then exit. Stages and their
  guarantees are in section 2. Health worker cancellation and joining are implemented;
  handler goroutines are not joined by net/http.

## 11. Trade-offs and decisions

| Decision | Reason | Cost |
|---|---|---|
| Standard-library HTTP and `ReverseProxy` | Fewer dependencies, battle-tested, easy to review | Less built-in routing power; we implement prefix routing ourselves |
| `ReverseProxy.Rewrite` over `Director` | Safer header handling (`Director` lets inbound `X-Forwarded-*` through unless removed) | Requires Go 1.20+ (satisfied) |
| JSON config | No dependency, strict decoding built in | No comments; less pleasant to hand-edit than YAML/TOML |
| Duration strings | Unambiguous units | Slightly more verbose |
| Own dispatch instead of `http.ServeMux` (Phase 1) | The mux redirects unclean paths; the gateway must reject them | `/healthz` method handling, 404 and 405 are written by hand (bodies stay plain text, matching Phase 0) |
| Buffer request bodies before proxying, one exact-size allocation per body | `413` with no upstream side effect; charged bytes equal allocated capacity | Latency and memory; a chunked request always costs the full limit; the budget is logical accounting, not a heap bound; no streaming uploads |
| Reject request trailers | Cannot be re-sent with a fixed `Content-Length`; forwarding invites header smuggling, dropping hides data | Clients that send trailers get `400` |
| Log only a fixed class, never error text | Upstream-controlled bytes cannot reach logs | Less diagnostic detail; the upstream name and class identify the failing hop |
| Reject (not normalize) ambiguous paths and queries | The gateway never forwards a path it had to repair, and removes the best-known sources of gateway/upstream disagreement | Residual differences remain (2.3); some legitimate but unusual URLs (`;`, nested escapes, invalid UTF-8) get `400` |
| Match on decoded segments, forward raw bytes | `%75sers` and `users` are one path to gateway and upstream | The raw prefix text need not equal the configured prefix |
| Replace, never trust, forwarding headers; no `X-Forwarded-Host` | Client-controlled values never reach upstreams as identity | Behind another proxy the real client IP is lost until trusted-proxy support exists |
| One shared transport, `Proxy` unset, compression untouched | Pool reuse, no surprise proxies, transparent bodies | No HTTP/2 to upstreams |
| Configured upstream host as outbound `Host` | Virtual hosts and TLS SNI follow the route, not the client | Upstreams cannot see the client's `Host` |
| `501` for upgrade requests | They are valid but unsupported; `400` would blame the client | Not a status the brief listed; documented here |
| Config-validation tied to IP literals | Deterministic, no DNS at load | Operators cannot bind by hostname |
| In-memory rate limiting first | Simple, no infrastructure | Limits are per process only |
| Module path `github.com/akshat3021/GateFlow` | Matches the owner's repository, so `go install` and imports work once pushed | Module paths are case-sensitive; imports must keep the capitalisation |
| Reject `null` and repeated keys with a token-walk pass over the already-validated JSON | `encoding/json` silently keeps defaults for `null` and the last value for repeats; the pass is about 40 lines and needs no dependency | Document is scanned twice (it is capped at 1 MiB) |
| Opt-in completion logs and metrics | No extra traffic accounting by default | Metrics require loopback listener |

## 12. Phase roadmap

This organization is approved by the supervisor and must not be reordered without
supervisor authorization.

| Phase | Scope | Status |
|---|---|---|
| 0 | Architecture, requirements, repository foundation and development environment | Approved; owner pushed it to GitHub (owner-reported CI #1 success) |
| 1 | Core HTTP reverse proxy, routing and mock upstream services | Verified on owner Windows and GitHub Actions CI #3 |
| 2 | Concurrent load balancing and upstream health management | Owner Windows tests, manual tests and CI #4 passed |
| 3 | Authentication, rate limiting, circuit breakers and reliability policies | 3A verified on Windows and CI #5; 3B Windows checks, manual breaker demo and CI #6 green (owner evidence) |
| 4 | Metrics, logging and monitoring dashboard | 4A approved (Windows tests, manual checks and CI #7 owner evidence); 4B Windows tests and CI #8 green; dashboard traffic demonstrated |
| 5 | Distributed functionality, concurrency verification, security review, failure simulation and benchmarking | 5A verified on Windows, real Redis demo and CI #9; 5B verified on owner Windows and CI #10; 5C local checks, measurements and CI #11 passed |
| 6 | Deployment, public documentation and release | Candidate packaging and smoke checks; publication pending |
| 7 | Resume integration and interview preparation | Not started |

Each phase needs explicit authorization after supervisor review.

## 13. Known limitations (Phase 5B)

- Pool health is sampled, not instantaneous. No cross-backend retries, passive health or weighted selection.
- No root catch-all route, no per-route method filtering, no upstream base paths.
- Request bodies are buffered (default limit 1 MiB); there are no streaming uploads. Response
  bodies stream but are cut off at `request_timeout`. The body-buffer budget is logical
  accounting and does not bound heap or RSS (2.7).
- Request trailers are rejected with `400`.
- Path validation reduces, but cannot eliminate, differences from upstream path handling (2.3).
- Log classes are heuristic; raw errors are deliberately not available in logs.
- No WebSocket or other upgrades; upstream traffic is HTTP/1.1.
- The listener is plain HTTP; TLS termination belongs in front of the gateway for now.
- Metrics, default rate limits and breaker state are local to one process; no trusted proxies. Dashboard has only browser-local recent interval history.
- Breakers observe header outcomes, not failures after response streaming starts. No application retries.
- Only the listed forwarding headers are scrubbed; `X-Forwarded-Host` is not generated.
- `OPTIONS *` is answered by `net/http` itself and never forwarded.
- Phase 5C local performance measurements: see PERFORMANCE_REPORT.md; no production capacity claim.


## 14. Phase 4A observability contract

`observability.metrics` and `observability.access_log` are independent opt-ins.
Metrics require a numeric loopback listener and limit configuration to 256 routes
and 256 named upstreams. `GET /_gateflow/metrics` (exact target, no query) is
reserved; numeric loopback Host required (403 otherwise), HEAD is allowed and
other methods receive 405. No traffic passes
through to an upstream on this path. All other reserved targets stay rejected.
The endpoint is unauthenticated: a local proxy can expose it unintentionally.
Keep it local. Access logs can be enabled independently on non-loopback listeners.

- Counters count completed handler invocations, including liveness and rejected
  requests. Requests rejected by net/http before handler entry are not counted.
  Labels are configured prefixes, `/healthz` or `unmatched`, and one of
  `2xx`, `3xx`, `4xx`, `5xx`, `other`, `aborted`. A panic is counted as
  aborted even if a status was committed. These are handler outcomes, not
  proof that every response byte reached the client.
- The latency histogram is cumulative, measuring handler duration including
  buffering, admission and forwarding. Fixed buckets: 5, 10, 25, 50, 100,
  500 ms, 1 s, 5 s, and +Inf, with sum and count. Scrapes do not reset values.
- Upstream attempts begin after successful selection/admission and count the
  final gateway outcome, not raw upstream status. Pool health gauges report
  each membership (initially false); circuit-state gauges are one-hot by
  configured upstream. A cooldown-expired open circuit stays open until a
  trial actually acquires it. Health and breaker snapshots may be from
  slightly different instants than the traffic snapshot.
- The response writer observes final status and preserves informational
  responses and ResponseController flushing; it does not buffer response
  bodies. Upgrades remain unsupported. Deferred completion accounting
  preserves panic propagation. Raw client data is not logged or used for labels.
- A mutex protects fixed statistics; scrapes clone the traffic snapshot
  before rendering. Health and breaker states are read under their own locks,
  never while holding the statistics lock. No workers, storage or dependencies
  are introduced. Access log output is synchronous and can add latency;
  load/performance impact is not measured yet.
- Metrics have no persistence or cross-process aggregation. Distributed state
  and benchmarks remain future checkpoints.


## 15. Phase 4B local monitoring dashboard

The opt-in `observability.dashboard` requires `observability.metrics` and hence
the numeric loopback listener. The gateway embeds three static files using Go
embed. Exact reserved targets `/_gateflow/dashboard`, `/_gateflow/dashboard.css`,
`/_gateflow/dashboard.js` and `/_gateflow/snapshot` are intercepted before traffic
accounting; GET and HEAD only. Non-loopback/nonnumeric Host values get 403.
All responses have no-store and restrictive CSP headers. This is still
an unauthenticated local admin surface, not designed for remote deployment.

The JSON snapshot uses the same synchronized traffic copy as Prometheus.
It includes configured names, fixed outcomes, counts, duration sum and
cumulative buckets, in-flight gauges, process start and sample timestamps,
and separately locked pool/ breaker state. No upstream destinations,
request bodies, keys or client paths are included. No new counters, workers,
persistence or dependency are introduced. Health and breaker state are
sampled separately from traffic and are not a globally atomic snapshot.

The browser uses a single non-overlapping fetch with a five-second deadline
and a two-second delay after completion. On disconnect it marks retained
lifetime data stale, clears the rate baseline/history, and retries.
Pause stops polling; resume obtains a fresh baseline. Restart detection
uses the process-start timestamp. There are at most 60 points in tab memory.
Rates use completed-counter deltas over elapsed server sample time; interval
mean latency uses duration-sum delta divided by completed-count delta.
The first sample and empty interval do not invent a latency. The overview
includes all handler routes (including health and unmatched). Histogram
rendering subtracts adjacent cumulative buckets. Text fields use textContent;
there is no external chart library or remote scripts.
The dashboard does not expose control operations, configuration editing,
live request contents or historical analytics beyond the tab window.


## 16. Phase 5A shared rate limiting

Only rate-limit admission is shared. Route/auth configuration, connection pools,
health, circuit breakers, counters and dashboard history remain process-local.
Each configured Redis route derives a versioned key from namespace, route
prefix, rate, burst, client cap and ordered API-key environment names. Same
configuration must be installed on both gateways. Changing configuration or
namespace creates a different quota; changing key values with identical names
and order retains the slot quota. Never mix incompatible deployments.

A single sorted set stores pseudonymous identity hashes as members, with
integer-microsecond virtual full-refill deadlines as scores. Hashing IP
addresses is not anonymization. The script reads Redis TIME, removes fully
refilled buckets, checks capacity, and admits a request only if adding its
token interval stays within burst debt. Interval is ceil(1e6/rate) microseconds
(conservatively rounded). Redis executes the script atomically, preventing
two gateways from admitting the same available token. On denial there is no
new debt. At most max_clients outstanding identities per route; a new identity
cannot evict an unrefilled bucket. Expiration is after the latest full-refill
deadline plus one second. The script performs bounded work (max 4096 entries
per route) and uses one key. Server time is wall time; major clock adjustments
may alter refill behavior. Redis loss, eviction or unpreserved restart can
reset quotas. Use noeviction and an isolated dedicated local instance.

Redis is optional, numeric loopback only and requires an operator-supplied
namespace and timeout <= 2s. The read + Redis admission + proxy duration
must remain below the server write timeout. Redis 7+ standalone is targeted;
no auth/TLS/remote endpoints, replication or cluster support. The narrow
standard-library RESP2 client uses a new connection per admission, bounded
to 32 concurrent decisions per gateway, a context-derived I/O deadline and
a bounded expected integer response. There is no retry or queuing: timeout,
store error, malformed reply or local saturation returns 503 before any
upstream work. A timed-out command might already have spent a token; no
refund or retry. Rate exhaustion returns 429 with Retry-After. Memory-only
routes do not consult Redis. This trades connection setup overhead for a
small dependency-free local demo; performance must be measured in 5C.
No new production infrastructure is required by default.

Reference: https://redis.io/docs/latest/develop/interact/programmability/eval-intro/


## 17. Phase 5B security and concurrency verification

Metrics and dashboard assets/snapshot now share the numeric loopback Host
boundary, in addition to the listener restriction. This mitigates browser
DNS rebinding through unexpected Host values; it is not a substitute for
authentication or network isolation. Exact admin requests, including denied
ones, do not enter data-plane traffic accounting.

The gateway reserves `X-API-Key` for its own authentication. Outbound rewriting
strips that name and underscore aliases even on public routes; upstream-owned
`Authorization` is unchanged. Operators using the same header for upstream
credentials must migrate before upgrading.

Tests exercise the admin Host boundary on real HTTP, public credential removal,
concurrent auth/quota/metrics accounting, Redis slot exhaustion and cancellation,
and opt-in concurrent shared quotas against a disposable Redis server.
No new dependencies or performance claims. See [PHASE5B_REVIEW.md](docs/dev/PHASE5B_REVIEW.md).


## 18. Phase 5C performance engineering

No runtime dependency or data-plane behavior changes. The Go test harness
runs an ephemeral loopback upstream, gateway and client in one process.
A closed-loop matrix compares direct HTTP, proxy, metrics, memory/Redis
admission, and both balancing algorithms at four concurrency levels.
Successful and failed requests are counted separately; latency percentiles
use successful complete responses. Redis is explicitly opt-in and uses a
unique expiring namespace. Warm-up is excluded from measurement.

The separate bounded sustained workload and standard Go allocation
benchmarks complement the matrix. All allocation figures cover the entire
in-process fixture, not gateway-only RSS. See BENCHMARKS.md for commands,
measurement limitations and the acceptance protocol.

## 19. Phase 6 release and deployment boundary

The first proposed release is v0.1.0 under MIT. CI packages Windows and
Linux AMD64 binaries with CGO disabled, source commit/build information,
allowlisted configs and SHA-256 sidecars. Artifacts are smoke-tested from
the ZIP on native runners and uploaded as candidate artifacts only; GitHub
Release publication and repository visibility remain owner decisions.
The release demo uses loopback with an embedded dashboard and two mock
upstreams. No public hosted deployment, TLS termination, remote metrics
or Redis HA is introduced. See DEPLOYMENT.md.
