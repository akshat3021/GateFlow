# PROJECT_STATE

**Status: `PHASE_3B_LOCALLY_VERIFIED_AWAITING_CI`**

**Next permitted action:** verify Phase 2 on Windows and CI, then review. Do not start Phase 3.

## Phase 2 implementation candidate — 2026-12-20

Baseline: the owner's Phase 1 final-r2 source archive. Owner-provided terminal output confirms
gofmt, vet, normal tests, race tests and build passed on Windows/amd64 (Go 1.27.5, GCC 14.2.0).
Manual tests demonstrated 200 health, users and products, prefix stripping, POST body forwarding,
404, 502 during unavailable backend and 504 during delay. The latest GitHub Actions screenshot
shows CI #3 green on main (duration 1m27s); individual job logs were not inspected.

Phase 2 adds strict pool configuration, round robin, least connections with rotating ties,
atomic selection plus reservation, idempotent release, cancellable active health checking,
503 on no eligible member and recovery. Existing routes, demo and proxy behavior remain.
The probe policy is global, and health/counters are scoped to a named pool membership;
initial health is unknown and excluded. No retries, breakers, rate limits or metrics.

Added tests cover validation, concurrent reservation and release, HTTP routing across shared
pools, health failure and recovery, no healthy member, liveness, client cancellation, no
cross-backend retries, redirects and cancellation/join of probe workers.

Verification in this environment:

| Check | Result |
|---|---|
| gofmt -l . | NOT RUN (gofmt not installed) |
| go vet ./... | NOT RUN (Go compiler unavailable) |
| go test -count=1 ./... | NOT RUN (Go compiler unavailable) |
| go test -race -count=1 ./... | NOT RUN (Go compiler unavailable) |
| go build ./... | NOT RUN (Go compiler unavailable) |
| Windows smoke test and GitHub Actions | NOT RUN for Phase 2 |

The executable named go on PATH is unrelated: `go version` prints "Go: Unknown option: version".
The other attempted Go commands likewise reject their subcommand. Formatting may need gofmt
on the owner's machine. This is a source candidate, not an accepted phase. Nothing was pushed.

---

## Historical record: previous Phase 1 verification notes

**Status: `PHASE_1_FINAL_FIX_AWAITING_WINDOWS_VERIFICATION`**

**Next permitted action: run the Phase 1 regression and full suite on a compatible Go toolchain, then verify the Windows demonstration and CI. Phase 2 is not authorized until those gates pass.**

## Windows verification follow-up — 2026-12-19

Owner-reported on Windows/amd64 with Go 1.27.5 and GCC 14.2.0:

- gofmt -l .: no output (PASS).
- go vet ./...: no output (PASS).
- go build ./...: no output (PASS).
- go test -count=1 ./...: gateway, server and mock-upstream packages PASS;
  config FAIL in TestCheckStrictWalksNestedValues/truncated_array_surfaces_the_error.
- go test -race -count=1 ./...: same package results and same config assertion failure.
- GCC target x86_64-w64-mingw32, libsynchronization.a resolved and CGO_ENABLED=1.
  The Windows race detector executed; no race reports were supplied.

The strict parser correctly rejects the truncated array. The test incorrectly assumes the
standard-library error must contain "EOF"; this Go version returned "unexpected end of JSON input".
The test now separately checks that both truncated inputs return a non-nil error, retaining exact
message checks for GateFlow-defined null and duplicate-field errors. No production Go source changed.

**Current candidate:** gateflow-phase1-final-r2.zip. The revised assertion has not yet been
executed. Full Windows rerun, manual smoke test and Phase 1 CI are still pending. Phase 2 remains
unauthorized. Earlier evidence below applies to the preceding revision.

## Implementation handover — 2026-12-19

ChatGPT has taken over GateFlow implementation from Claude Code at the owner's request. The source
baseline is the reviewed Phase 1 archive. No unrelated implementation changes, dependencies,
remote changes or pushes were made.

### Final regression correction

The previous `readBody` used `io.ReadFull` and accepted `io.ErrUnexpectedEOF` for
unknown-length requests. A clean short request and an underlying framing/truncation error
could therefore be confused. The corrected reader reads directly into the already reserved
buffer, accepts only a genuine EOF as a clean end, propagates any other terminal error
(including errors returned with bytes), and probes unknown-length bodies that fill the buffer.
One-byte overflow detection and capacity accounting are preserved. A bounded no-progress
guard prevents spinning if a reader repeatedly returns zero bytes and no error.

Added `internal/gateway/body_regression_test.go` with focused unit and raw-TCP integration
tests for short and exact-limit reads, errors accompanying final bytes, incomplete chunked
requests, bad chunk framing, no upstream side effects, reservation release and a valid control.

### Verification of this revision

| Check | Result |
|---|---|
| Source inspection and diff against reviewed archive | PASS |
| Fresh source archive integrity | PASS (ZIP integrity and contents checked) |
| Go toolchain availability | FAIL: `go version` prints `Go: Unknown option: version`; no gofmt/compiler found |
| Formatting, vet, unit/integration tests, race, build, module checks | NOT RUN — no compatible Go toolchain |
| Regression reproduction or mutation execution | NOT RUN — source analysis and tests only |
| Windows manual demo and GitHub Actions | NOT RUN for this revision |

The historical results below apply only to earlier revisions; they are not evidence
that this change builds, passes tests, or has passed CI. In particular the new test
functions have not yet been run. The owner should use the installed Windows Go toolchain
and the unchanged GitHub CI workflow to verify this candidate.

---

## Historical record: Claude's reviewed Phase 1 delivery (preserved)

# PROJECT_STATE

**Status: `PHASE_1_AWAITING_FINAL_APPROVAL`**

**Next permitted action: supervisor final approval of Phase 1. Do not start Phase 2 until it is authorized.**

## Current phase

Phase 1 (core HTTP reverse proxy, routing and mock upstream services), after the supervisor's
conditional approval and five targeted corrections. The core proxy, routing, configuration
structure and transport architecture were preserved unchanged. Nothing has been pushed.

## What kind of evidence this file contains

| Kind | Meaning here |
|---|---|
| **Executed tests** | Run in the Linux sandbox described below, output quoted |
| **Manual smoke tests** | Real processes (`gateflow`, `mock-upstream`, a malformed-upstream script) driven with `curl` and raw sockets, Linux only |
| **Source inspection** | Go standard-library source read in the sandbox (`net/http/transfer.go`, `httputil/reverseproxy.go`) to establish behaviour; no claim beyond what was read |
| **Cross-compilation** | `GOOS=windows`/`darwin`/`linux arm64` builds only; nothing was executed on those platforms |
| **Windows execution** | **NOT RUN.** Nothing from Phase 1 has run on Windows |
| **GitHub Actions** | **NOT RUN** for Phase 1. The only CI fact is the owner-reported Phase 0 run #1 (success, about 1m43s), unchanged and not observed by the author. The workflow file was not modified |

## Corrections applied

| # | Correction | Result |
|---|---|---|
| 1 | Request-target validation | Decoded `;` rejected; invalid UTF-8 rejected (including overlong `%C0%AF`); C1 controls rejected; every nested encoding rejected by refusing any decoded segment that still contains a well-formed `%XX`. Encoded Unicode, `%25`-style literal percents (`100%25`, `50%25off`) and encoded `?`/`#` still work. Longest-prefix matching and `RawPath` behaviour unchanged. |
| 2 | Allocation-aware body limits | One exact-size allocation per body (declared length, or the full limit for unknown length); the charge equals the allocated capacity and stays until the request ends. `io.ReadAll` growth and transient double buffers are gone. Request trailers are explicitly rejected with `400`. |
| 3 | Safe error logging | No raw transport error text is logged. Failures map to fixed classes; `ReverseProxy.ErrorLog` is discarded; response-copy failures are logged through a wrapped body; the method is allow-listed. |
| 4 | Overflow-safe timeout validation | `read + request < write` is evaluated as `request >= write - read` on positive values. |
| 5 | Documentation accuracy | README, ARCHITECTURE and this file corrected (details below). The Phase 0-7 roadmap is unchanged. |

### Baseline captured before the fixes (executed probe, since deleted)

- **Paths accepted and forwarded**: `%3B`, `..%3B`, `%FF`, `%C0%AF`, `%252f`, `%252e%252e`, `%2541`.
- **Trailers**: a chunked request with a declared or undeclared `X-Forwarded-For` trailer did **not**
  leak the trailer to the upstream (the transport drops trailers for fixed-length bodies); that was
  implicit behaviour, now an explicit `400`. Source inspection: Go merges every trailer, declared
  or not, into `r.Trailer` once the body has been read.
- **Logs**: a malformed upstream status line or HTTP version put the marker `SECRET-MARKER-123`
  verbatim into the structured log.
- **Config**: read `2562047h`, request `2562047h`, write `2562047h47m16s` with a route was **accepted**
  (the sum wrapped negative).

### Correction details

1. **Path policy** (`internal/gateway/route.go`): segments are decoded once; checks and rationale
   are tabulated in ARCHITECTURE.md 2.3. Decision on a literal percent: supported when the decoded
   text does not form an escape; `%2541` and `50%25ab` are rejected as ambiguous. Residual
   differences that depend on the upstream (Unicode normalization, file-system semantics, decoders
   that split queries after decoding, trailing-slash handling, anything done with the query) are
   documented, with no claim of universal protection.
2. **Body accounting** (`internal/gateway/gateway.go`): `readBody` allocates `make([]byte, reserved)`
   once, reads with `io.ReadFull` and, for unknown length, probes one byte to detect overflow.
   Declared trailers (`Trailer` header, or `r.Trailer` populated) are refused before reading;
   undeclared ones are refused after the body is read. Outbound `Trailer` is also cleared. The
   budget is documented as logical accounting of the gateway's own body buffers; it does **not**
   bound heap or RSS, and does not count per-request overhead, connection buffers, response
   buffering or buffers released but not yet collected.
3. **Logging** (`internal/gateway/proxy.go`): classes `timeout`, `connect`, `tls`,
   `malformed_response`, `connection_closed`, `upstream`; log fields limited to `route`,
   `upstream`, `method`, `status`, `class` (plus `time`, `level`, `msg`). Classification may read
   error text to choose a class but never emits it. The 502/504 mapping, cancellation handling
   (`ErrAbortHandler`) and post-header behaviour are unchanged.
4. **Timeouts** (`internal/config/config.go`): subtraction-based check with boundary tests down to
   one nanosecond and at the `int64` limit; the budget tracker's `tryReserve` was also made
   overflow-safe. Health-only configurations remain exempt.
5. **Docs**: absolute claims about gateway/upstream path agreement replaced; body "memory bound"
   wording replaced by logical-budget terminology; routing complexity restated (prefix matching
   versus O(L) time and space for path parsing; the earlier "O(1) extra space" was wrong because
   parsing allocates segment slices); log-confidentiality guarantee stated with its limits;
   trailer behaviour documented.

## Verification (current, after corrections)

Environment: Linux sandbox (Ubuntu 24.04.5, linux/amd64, 1 visible core), Go 1.26.8 from the Ubuntu
archive, gcc 13.3.0, `CGO_ENABLED=1`. **Not** the owner's Windows machine, not Go 1.27.

| Command | Result | Notes |
|---|---|---|
| `gofmt -l .` | PASS | no output |
| `go vet ./...` | PASS | |
| `go test -count=1 ./...` | PASS | 93 top-level tests, 142 subtests |
| `go test -race -count=1 ./...` | PASS | |
| `go test -race -count=20 ./internal/...` | PASS | |
| `go test -cover ./...` | PASS | config 99.5%, gateway 98.0%, server 100.0%, mock-upstream 68.4%, `cmd/gateflow` 0.0% (no tests) |
| `go mod verify` / `go mod tidy -diff` | PASS | no dependencies, no `go.sum` |
| `go build ./...` | PASS | |
| Cross-compile `windows/amd64`, `darwin/arm64`, `linux/arm64` | PASS | build only |
| Manual smoke tests | PASS | Linux only, details below |
| Mutation checks | PASS | 10 of 10 caught (after redoing 4 that did not compile) |
| `go test` on Windows / Go 1.27 | NOT RUN | |
| GitHub Actions for Phase 1 | NOT RUN | |

```text
$ go test -count=1 ./...
?   	github.com/akshat3021/GateFlow/cmd/gateflow	[no test files]
ok  	github.com/akshat3021/GateFlow/cmd/mock-upstream	0.761s
ok  	github.com/akshat3021/GateFlow/internal/config	0.010s
ok  	github.com/akshat3021/GateFlow/internal/gateway	2.419s
ok  	github.com/akshat3021/GateFlow/internal/server	0.749s

$ go test -race -count=1 ./...
?   	github.com/akshat3021/GateFlow/cmd/gateflow	[no test files]
ok  	github.com/akshat3021/GateFlow/cmd/mock-upstream	1.785s
ok  	github.com/akshat3021/GateFlow/internal/config	1.040s
ok  	github.com/akshat3021/GateFlow/internal/gateway	4.657s
ok  	github.com/akshat3021/GateFlow/internal/server	1.785s

$ go test -race -count=20 ./internal/...
ok  	github.com/akshat3021/GateFlow/internal/config	1.522s
ok  	github.com/akshat3021/GateFlow/internal/gateway	66.412s
ok  	github.com/akshat3021/GateFlow/internal/server	16.061s

$ go test -cover ./...
	github.com/akshat3021/GateFlow/cmd/gateflow		coverage: 0.0% of statements
ok  	github.com/akshat3021/GateFlow/cmd/mock-upstream	0.768s	coverage: 68.4% of statements
ok  	github.com/akshat3021/GateFlow/internal/config	0.011s	coverage: 99.5% of statements
ok  	github.com/akshat3021/GateFlow/internal/gateway	2.445s	coverage: 98.0% of statements
ok  	github.com/akshat3021/GateFlow/internal/server	0.753s	coverage: 100.0% of statements
```

Top-level tests per package: config 22, gateway 55, server 10, mock-upstream 6. Uncovered gateway
lines: the post-limit probe error branch in `readBody`, a `RemoteAddr` parse failure, the
"client canceled response" log branch, and a defensive decode error that earlier validation makes
unreachable.

### Regression tests added (all executed, all passing)

- **Paths** (`route_test.go`, `gateway_test.go`): table cases for decoded `;`, invalid UTF-8
  (overlong, truncated, surrogate, out-of-range, Latin-1), nested encodings at one to three
  levels (including `%25%32%66`), C1 controls, and accepted Unicode and literal-percent forms;
  HTTP tests assert `400`, no redirect and **zero upstream hits** for every rejected target, and
  byte-for-byte delivery of accepted ones.
- **Body accounting**: `readBody` allocates exactly `declared` or `limit` bytes (`cap` asserted)
  and returns bodies unchanged; the budget shows the full capacity charged for an unknown-length
  request and the declared size for a fixed one, both **while the upstream still holds the
  request**; 20 simultaneous small bodies arrive intact; exhaustion returns `503` + `Retry-After`
  for fixed and unknown-length requests and nothing reaches the upstream; recovery succeeds; the
  reservation is released after errors and client disconnects mid-body.
- **Trailers**: eight smuggling variants (declared, undeclared, underscore spelling, empty chunked
  body, `Trailer` header on fixed-length and bodiless requests) return `400` and never reach the
  upstream; plain bodies are unaffected and the upstream sees only the gateway's own
  `X-Forwarded-For`.
- **Logging**: malformed status line, HTTP version and junk status line carrying the marker give
  `502 bad gateway`, class `malformed_response`, no marker in the body or log; a structural check
  asserts every log line has only allow-listed fields; the error handler and body tracker are fed
  errors that contain the marker; `ReverseProxy.ErrorLog` is asserted to be `io.Discard`; copy
  failures are logged as `response copy failed` with the committed status; a table covers all
  classes; the client-controlled method is logged as `OTHER`; an untrusted certificate is class
  `tls`.
- **Timeouts**: 15 boundary and overflow cases plus the health-only exemption.

### Mutation checks (each made specific tests fail, then was restored)

Allowing decoded `;`; skipping UTF-8 validation; skipping the nested-escape check; allowing C1
controls; allocating with growth headroom; ignoring declared trailers; ignoring undeclared
trailers; logging the raw error; restoring a real `ReverseProxy.ErrorLog`; restoring the
sum-based timeout check. (Four first attempts failed to compile and were redone as compilable
mutations; they are not counted until they ran.)

### Manual smoke tests (real processes, Linux)

Started: `mock -name users -listen 127.0.0.1:9001`, `mock -name products -listen 127.0.0.1:9002`,
a malformed-upstream script on 9003, `gateflow -config configs/demo.json` (:8080) and a second
`gateflow` with a 1000-byte body budget (:8081). Evidence was read from upstream and gateway logs.

- Demo repeated: health 200; users `/42` and products `/7` routed and stripped; query preserved;
  POST body forwarded; `/nope` 404; slow upstream **504 after 2.0 s**; stopped upstream **502**
  with `class":"connect"` while the other upstream still answered.
- **Rejected paths**: 11 targets (`%3B`, `..%3B`, `%FF`, `%C0%AF`, `%E9`, `%252f`,
  `%252e%252e`, `%2541`, `%2575`, `%2f`, `%C2%85`) all `400`; the users upstream log had the same
  line count before and after (5 and 5).
- **Accepted paths** arrived unchanged: `%E2%82%AC`, `%F0%9F%98%80`, `100%25`, `50%25off`,
  `a%3Fb%23c`, `john%20doe`.
- **Trailers**: declared and undeclared both `400`; a no-trailer control returned `200`.
- **Bodies**: fixed 100 000 bytes `413`, chunked 100 000 bytes `413`, 60 000 bytes `200`.
- **Budget**: while a 1000-byte body held the whole budget a small POST got `503` with
  `Retry-After: 1`, a bodiless GET still got `200`, the held request then finished `200`, and the
  same POST succeeded afterwards.
- **Log safety**: a malformed upstream replying with `SECRET-MARKER-123` gave `502 bad gateway`;
  the log line was `{"msg":"upstream request failed","route":"/bad","upstream":"bad","method":"GET","status":502,"class":"malformed_response"}`;
  marker occurrences in the log: 0; secrets in the log: 0.
- **Shutdown**: SIGTERM with a 1.5 s request in flight: new connections refused during the drain,
  the request finished `200` after 1.50 s, exit code 0, `shutdown started` then `shutdown
  complete`. Both gateway instances exited 0.
- All temporary processes were confirmed gone via their PIDs.

Test-authoring defects found and fixed along the way (none were product bugs): a cleanup that
deadlocked because it ran after `stub.Close()` (LIFO order), an `x509.HostnameError` built without a
certificate, test inputs whose arithmetic did not match their names, and a dead assertion block.

## Remaining limitations and risks

- Nothing from Phase 1 has run on Windows, on Go 1.27 or on GitHub Actions. The Windows CMD
  commands in the README are unexecuted.
- Path validation reduces but does not eliminate gateway/upstream differences (ARCHITECTURE.md
  2.3, "Residual differences"). Upstreams should only be reachable through the gateway.
- The body budget is logical accounting, not a heap or RSS bound. An unknown-length (chunked)
  request always costs a full `max_request_body_bytes` reservation and allocation.
- Request trailers are rejected, so clients that send them receive `400`. Upstream response
  trailers are left to `ReverseProxy` and are not tested.
- Error classes are heuristic (some use substring matching); raw errors are deliberately not
  available for debugging.
- `request_timeout` still caps response streaming; there is no streaming upload, no trusted-proxy
  mode, no access log, metrics, TLS on the listener or authentication, and no benchmark.
- `cmd/gateflow` has no automated tests (smoke-tested only). Gateway coverage is 98.0%.
- Handler goroutines are not joined at shutdown (ARCHITECTURE.md 2.9); on Windows only Ctrl+C is
  delivered, not `SIGTERM`.
- The roadmap remains Phase 0-7 as approved; Phase 2 is not started.

## Git status

Branch `main` in the sandbox; the corrections are one new local commit on top of the Phase 1
commit. No remote is configured and nothing was pushed. The author is a placeholder identity.
Delivery archive: `gateflow-phase1-reviewed.zip` (built with `git archive`).

---

## Historical record: Phase 1 initial delivery (before review; kept verbatim apart from heading levels)

These results describe the first Phase 1 delivery. Some statements were corrected by the review
above (for example the "O(1) extra space" remark and the budget's memory wording); they are kept
unaltered as history.

**Status at that time: `PHASE_1_AWAITING_SUPERVISOR_REVIEW`** (superseded by the review section above)

**Next permitted action at that time: supervisor review of Phase 1.** (Superseded.)

### Current phase

Phase 1: core HTTP reverse proxy, routing and mock upstream services. Implemented and verified
in the sandbox described below; nothing has been pushed.

### Owner-provided checkpoint (not observed by the author of this phase)

These facts were supplied in the Phase 1 authorization and are recorded as reported:

- Phase 0 (corrected) was approved by the supervisor, integrated by the owner and pushed to
  https://github.com/akshat3021/GateFlow, branch `main`, initial owner commit `a7ba9c4`.
- GitHub Actions CI #1 for that push succeeded in about 1 minute 43 seconds. This is
  **owner-provided evidence**; the author did not see the run. It covers Phase 0 only.
- Owner's local Windows environment: Go 1.27.5, project at `F:\GateFlow`; module minimum Go 1.26.
- The owner was told to confirm a local build and smoke test of Phase 0 before Phase 1. **No
  local verification record was provided to the author, and none is claimed here.**
- Local race detection on the owner's machine remains deferred (MinGW 6.3.0); it runs on Linux CI.

The sandbox repository was initialised from the reviewed archive and has its own commit hashes.
It had no differences from the approved Phase 0 source at the start of this phase (baseline:
clean tree, all Phase 0 tests passing, including `-race`).

### Phase 1 scope delivered

- **Configuration** (`internal/config`): `proxy`, `upstreams`, `routes` and `server.max_header_bytes`,
  with strict validation and defaults. Phase 0 health-only files still load unchanged.
- **Gateway** (`internal/gateway`): own dispatch (not `http.ServeMux`), request-target validation,
  `/healthz`, whole-segment longest-prefix routing with optional prefix stripping, upgrade refusal,
  bounded body buffering with an aggregate memory budget, request deadline, one
  `httputil.ReverseProxy` per route (using `Rewrite`) over one shared bounded `http.Transport`,
  forwarded-header replacement, hop-by-hop removal, 400/404/408/413/501/502/503/504 mapping.
- **Server** (`internal/server`): now serves any `http.Handler`; applies `max_header_bytes`. All
  Phase 0 shutdown behaviour and tests are unchanged.
- **Entry point** (`cmd/gateflow`): builds the gateway before binding; closes it after shutdown.
- **Mock upstream** (`cmd/mock-upstream`): demonstration service with `?delay=` (max 10 s) and
  `?status=` controls; loopback by default; does not echo credentials.
- **Configs**: `configs/example.json` (health only, unchanged), `configs/demo.json` (two routes).
- **Docs**: README (Windows CMD and Linux demo), ARCHITECTURE (implemented design, timeout model,
  body policy, transport retry behaviour, security boundaries, limitations), this file.

Not implemented (not authorized): load balancing, active health checks, authentication, rate
limiting, circuit breakers, retries, metrics, access logs, Redis, dashboard, Docker, TLS on the
listener, per-route method filtering, root catch-all routes, upstream base paths.

### Verification (current)

Environment: Linux sandbox (Ubuntu 24.04.5, linux/amd64, 1 visible core), Go 1.26.8 from the
Ubuntu archive, gcc 13.3.0, `CGO_ENABLED=1`. This is **not** the owner's Windows machine.

| Check | Result | Notes |
|---|---|---|
| `gofmt -l .` | PASS | no output |
| `go vet ./...` | PASS | |
| `go test -count=1 ./...` | PASS | 79 top-level tests, 128 subtests |
| `go test -race -count=1 ./...` | PASS | |
| `go test -race -count=20 ./internal/...` | PASS | no flakes |
| `go test -cover ./...` | PASS | config 99.5%, gateway 99.0%, server 100%, mock-upstream 68.4%, `cmd/gateflow` 0% (no tests) |
| `go mod verify` / `go mod tidy -diff` | PASS | no dependencies, no `go.sum` |
| `go build ./...` | PASS | |
| Cross-compile `windows/amd64`, `darwin/arm64`, `linux/arm64` | PASS | build only; **nothing was executed on Windows** |
| Manual smoke test, three real processes | PASS | Linux only; details below |
| Mutation checks | PASS | all 8 mutations caught; details below |
| `go test` on Windows or on Go 1.27 | NOT RUN | |
| Local race detection on the owner's machine | NOT RUN | deferred by decision |
| GitHub Actions for Phase 1 changes | NOT RUN | nothing pushed; workflow file unchanged |
| `actionlint` | NOT RUN | not available |

```text
$ go test -count=1 ./...
?   	github.com/akshat3021/GateFlow/cmd/gateflow	[no test files]
ok  	github.com/akshat3021/GateFlow/cmd/mock-upstream	0.765s
ok  	github.com/akshat3021/GateFlow/internal/config	0.011s
ok  	github.com/akshat3021/GateFlow/internal/gateway	2.452s
ok  	github.com/akshat3021/GateFlow/internal/server	0.747s

$ go test -race -count=1 ./...
?   	github.com/akshat3021/GateFlow/cmd/gateflow	[no test files]
ok  	github.com/akshat3021/GateFlow/cmd/mock-upstream	1.793s
ok  	github.com/akshat3021/GateFlow/internal/config	1.044s
ok  	github.com/akshat3021/GateFlow/internal/gateway	4.400s
ok  	github.com/akshat3021/GateFlow/internal/server	1.768s

$ go test -race -count=20 ./internal/...
ok  	github.com/akshat3021/GateFlow/internal/config	1.674s
ok  	github.com/akshat3021/GateFlow/internal/gateway	64.685s
ok  	github.com/akshat3021/GateFlow/internal/server	16.016s
```

Tests per package (top-level): config 20, gateway 43, server 10, mock-upstream 6.

**What the tests cover** (all use real sockets, `httptest` upstreams and ephemeral ports):
configuration (valid/invalid URLs, names, prefixes, reserved paths, limits, timeout budget, nulls
and repeated keys inside arrays, Phase 0 compatibility, no credential echo); routing (segment
boundaries, longest prefix independent of config order, stripping, escaped paths, query
preservation); request-target rejection table (dot segments, encoded separators, controls, `;`,
non-ASCII, bad escapes, bad queries) asserting `400`, no redirect and zero upstream hits; proxy
forms (CONNECT, absolute-form, trap server never contacted); upgrades; forwarded-header and
hop-by-hop handling in both directions; outbound `Host`; transparent compression; fixed-length,
chunked, exact-limit, incomplete and stalled bodies; the body budget (503, release on every path);
502 with no leakage and a log-safety check for secrets; 504 by request deadline and by header
timeout; no stranded upstream connections after timeouts; client cancellation reaching the
upstream; errors after headers; HTTPS upstream with certificate verification; 64-way concurrent
routing; connection reuse and release on `Close`; transport settings; graceful and forced
shutdown driven through the real `server.Serve`.

**Mutation checks** (each made specific tests fail, then was restored): not scrubbing forwarded
headers; forwarding the client `Host`; skipping the `Content-Length` check; never releasing the
body budget; allowing upgrades; accepting dot segments; accepting encoded slashes; passing queries
unchecked.

**Manual smoke test** (real binaries; `gateflow -config configs/demo.json`, `mock-upstream
-name users -listen 127.0.0.1:9001`, `mock-upstream -name products -listen 127.0.0.1:9002`;
requests with `curl`; upstream logs read directly):

1. `GET /healthz` -> `200`, `{"status":"ok"}`.
2. `GET /api/users/42` -> `200`, service `users`, upstream `path":"/42"`, `host":"127.0.0.1:9001"`.
3. `GET /api/products/7` -> `200`, service `products`.
4. Stripping: `/api/users` -> `/`, `/api/users/` -> `/`, `/api/users/42` -> `/42`, `/api/products/a/b/` -> `/a/b/`.
5. Query `b=2&a=1&a=3&q=%E2%82%AC+x&flag` arrived byte for byte.
6. `POST` body `hello from curl` arrived (`body_bytes":15`). Client-supplied `X-Forwarded-For: 6.6.6.6`
   and `X-Real-IP` were replaced: upstream saw `x_forwarded_for=127.0.0.1`, `x_forwarded_proto=http`.
7. `/nope`, `/api/usersabc`, `/_gateflow/admin` -> `404`; `/api/users/../products/1` and
   `/api/users/%2e%2e/x` -> `400 bad request: dot segment in path`; the upstream log shows no
   trace of them.
8. Products killed: `/api/products/1` -> `502 bad gateway`; users unaffected. The gateway log
   showed `class":"connect"` with no query or credentials.
9. `?delay=5s` with `request_timeout` 2 s -> `504` after 2.001 s; the upstream logged the
   cancellation. `?delay=700ms` -> `200` after 0.70 s. Upstream `503` and `404` were forwarded
   unchanged.
10. 100 000-byte body (limit 65 536), fixed length and chunked -> `413`; the users upstream log
    contained no `POST`. A 60 000-byte body -> `200`.
11. Graceful shutdown, `SIGTERM` and `SIGINT` each with a 1.5 s request in flight: new connections
    were refused during the drain, the request finished `200` after 1.50 s, the gateway exited
    with code 0 and logged `shutdown started` then `shutdown complete`.

Process hygiene: all temporary processes were stopped and a process listing confirmed none remained.

**Flaw found in my own smoke evidence, and corrected.** The first shutdown demonstration used
`wait` on a PID that was not a child of the script, so it returned immediately and the log was read
before the drain finished (it showed only `shutdown started`). That run was discarded; step 11 above
is from a rerun with GateFlow as a direct child, which gives a real exit code. Separately, the
earlier "unsafe paths never reached upstream" check was done by reading upstream logs, not by
`ss` (not installed).

### Architectural decisions and deviations

- **Own dispatch, not `http.ServeMux`**: the mux redirects unclean paths; the gateway rejects them.
  `/healthz` 404/405/HEAD behaviour was kept and its tests moved from `server` to `gateway`
  (same assertions); `server.New` now takes the handler.
- **Config schema** follows the proposed contract with one change: shared proxy limits are a
  separate `proxy` block and `max_header_bytes` is under `server`. A rule requiring
  `response_header_timeout <= request_timeout` was tried and removed: it only added friction.
- **Body buffering** (not streaming) so `413` precedes any upstream side effect; bounded by a
  per-request limit and an aggregate budget; `503` is returned only when that budget is exhausted.
- **`501` for protocol upgrades**: a valid but unsupported request, so `400` would blame the client.
  Not in the brief's status list; documented.
- **No `X-Forwarded-Host` / `Forwarded`**: their only source is the client-controlled `Host` header.
- **Timeout invariant** `read_timeout + request_timeout < write_timeout` enforced when routes
  exist, so a `504` can actually be delivered.
- **`OPTIONS *`** is answered by `net/http` before any handler; it is never forwarded. Tested as
  such rather than claimed as rejected.

### Security review summary

Controls and their tests are in ARCHITECTURE.md sections 2.3, 2.4, 2.7, 2.8 and 9. Key points:
destinations are fixed by validated operator configuration; no request data selects a host;
CONNECT/absolute-form/upgrades refused; ambiguous paths and queries rejected rather than
normalized; forwarding headers replaced; hop-by-hop headers removed; body, header, response-header
and memory limits; fixed error bodies; secrets never logged. Residual risks: DNS rebinding of
configured names, upstream `Location` headers pass through unrewritten, no IP allow/deny list,
other vendor identity headers are not stripped, no TLS on the listener, no authentication or rate
limiting (Phase 3), and Go's transport may retry an idempotent request on a stale reused
connection. The gateway has not been security-reviewed by anyone other than its author.

### Outstanding limitations and risks

- Nothing from Phase 1 has run on GitHub Actions, on Windows, or on Go 1.27.
- The Windows CMD demonstration commands in the README were written but **not executed on Windows**.
- `cmd/gateflow` has no automated tests (covered by the manual smoke test).
- Request bodies are buffered; the default 64 MiB budget and 1 MiB limit are untuned guesses.
- `request_timeout` also caps response streaming; long downloads are truncated at the deadline.
- Behind another reverse proxy the gateway reports that proxy as the client (no trusted-proxy mode).
- Paths using `;`, raw non-ASCII or other unusual forms are rejected even if an upstream would accept them.
- No benchmarks exist; nothing here supports performance or scalability claims.
- Handler goroutines are still not joined at shutdown (see ARCHITECTURE.md 2.9).
- Phase 0 limitations that still apply: Windows only delivers Ctrl+C (not `SIGTERM`); a second
  Ctrl+C during shutdown does nothing; field names are case-insensitive.

### Git status

Branch `main` in the sandbox; Phase 1 is committed locally as one commit on top of the Phase 0
commits. No remote is configured and nothing was pushed. The author is a placeholder identity.
The delivery archive is `gateflow-phase1.zip` (built with `git archive`).

---

## Historical record: Phase 0 (kept verbatim apart from heading levels)


**Status at that time: `PHASE_0_AWAITING_FINAL_APPROVAL`** (superseded; the supervisor later approved Phase 0)

**Next permitted action at that time: supervisor final approval of Phase 0.** (Superseded.)

### Phase at that time

Phase 0 (architecture, requirements, repository foundation and development environment),
reviewed once and corrected. Nothing has been pushed to GitHub.

### Owner environment (as reported by the owner; not independently verified)

| Item | Value |
|---|---|
| GitHub repository | https://github.com/akshat3021/GateFlow |
| Local repository / branch | `F:\GateFlow`, `main` |
| Go | 1.27.5 windows/amd64, installed in `F:\go` |
| GOPATH / GOCACHE / GOMODCACHE | `F:\GoWorkspace` / `F:\GoCache` / `F:\GoWorkspace\pkg\mod` |
| GCC | MinGW 6.3.0 (mingw32); `libsynchronization.a` unavailable |

Decision: the owner does not need to upgrade GCC. Local race detection is deferred to a
compatible Linux environment and GitHub Actions. The race detector is therefore **NOT RUN on the
owner's machine**; on Linux CI it is a mandatory step.

### Corrections applied (supervisor review)

| # | Correction | Result |
|---|---|---|
| 1 | Module identity | `go.mod` and all imports now use `github.com/akshat3021/GateFlow`; current docs updated. |
| 2 | Strict configuration | Explicit `null`, repeated keys (including a repeated `server` object) and case-insensitive aliases of a repeated key are rejected, with field-path errors. Omitted fields still take defaults; unknown-field, size-limit and trailing-data checks are unchanged. Both reported cases are now rejected and covered by regression tests. |
| 3 | Approved roadmap | Phases 0-7 restored exactly as approved in `ARCHITECTURE.md` section 12; conflicting wording removed. |
| 4 | Shutdown semantics | Documentation corrected (see below). A real defect was found and fixed: a listener failure racing with cancellation could be reported as a clean `nil` shutdown. |
| 5 | CI | Actions pinned to verified commit SHAs, version selection verified against setup-go source, `check-latest: true` and `cache: false` added. See CI section. |

Details:

- **Strict config.** A token-walk pass (`checkStrict`, about 40 lines) runs after the strict decode.
  Keys are compared with `strings.EqualFold`, which matches how `encoding/json` resolves field
  names. This made the earlier pointer-to-pointer `null` workaround redundant, so `Config.Server`
  is a plain value again (small, deliberate simplification). Case-insensitive field names remain
  accepted (stdlib behaviour) and are documented; repeating a field in any case is an error.
- **Shutdown.** The previous comment and `ARCHITECTURE.md` implied that no goroutine outlives
  `Serve`. That is only true for the goroutine `Serve` itself starts. `net/http` does not join
  handler goroutines and Go cannot kill them; closing a connection only cancels the request
  context, which stops handlers that watch it. Docs now separate listener shutdown, graceful
  draining, forced connection closure, cooperative context cancellation and joining of owned
  goroutines. `Serve` now inspects the serve goroutine's result after shutdown and returns any
  error other than `http.ErrServerClosed`. The logic moved into a small `shutdown` method so the
  race is testable deterministically.

### Implemented functionality

- `cmd/gateflow`: `-config <file>`, config loaded and validated before any listener, JSON logs to
  stderr, `SIGINT`/`SIGTERM` handling.
- `internal/config`: strict JSON config (defaults, validation, all problems reported together).
- `internal/server`: `http.Server` with explicit timeouts, `GET /healthz`, bounded shutdown with
  forced close at the deadline, listener-error propagation.
- GitHub Actions workflow (written, never executed on GitHub).
- README, AGENTS, CLAUDE (imports AGENTS), ARCHITECTURE, this file.

Not implemented (by design): proxying, routing, load balancing, health checking, rate limiting,
circuit breakers, authentication, metrics, access logs.

### Verification (Phase 0, after the supervisor corrections)

Run in the Linux sandbox described below, from the repository root.

| Check | Result | Notes |
|---|---|---|
| `gofmt -l .` | PASS | no output |
| `go vet ./...` | PASS | |
| `go test -count=1 ./...` | PASS | 24 top-level tests, 78 including subtests |
| `go test -race -count=1 ./...` | PASS | cgo and gcc available in the sandbox |
| `go test -race -count=30 ./internal/...` | PASS | repeated run to look for flakiness |
| `go mod verify` | PASS | `all modules verified` |
| `go mod tidy -diff` | PASS | no output; no dependencies, no `go.sum` |
| `go build ./...` | PASS | |
| Coverage (`-cover`) | config 98.9%, server 100% | `cmd/gateflow` has no tests |
| Cross-compile `GOOS=windows` and `darwin` | PASS | build only; binaries not executed |
| Manual smoke test (below) | PASS | Linux only |
| Mutation checks (below) | PASS | new tests fail when the fixes are removed |
| `go test` on Go 1.27 / on Windows | NOT RUN | sandbox has Go 1.26.8, Linux only |
| Local race detection on the owner's machine | NOT RUN | deferred by decision (MinGW 6.3.0) |
| `actionlint` / any workflow linter | NOT RUN | not available in the sandbox |
| GitHub Actions workflow execution | NOT RUN | never executed on GitHub |

```text
$ go test -count=1 ./...
?   	github.com/akshat3021/GateFlow/cmd/gateflow	[no test files]
ok  	github.com/akshat3021/GateFlow/internal/config	0.006s
ok  	github.com/akshat3021/GateFlow/internal/server	0.229s

$ go test -race -count=1 ./...
?   	github.com/akshat3021/GateFlow/cmd/gateflow	[no test files]
ok  	github.com/akshat3021/GateFlow/internal/config	1.028s
ok  	github.com/akshat3021/GateFlow/internal/server	1.415s

$ go test -race -count=30 ./internal/...
ok  	github.com/akshat3021/GateFlow/internal/config	1.466s
ok  	github.com/akshat3021/GateFlow/internal/server	13.127s
```

**Regression tests added**

- Config: `listen_addr: null` (and other fields, nested and after valid fields); repeated key with
  the invalid value first and second; repeated timeout key; repeated `server` object (empty and
  populated); upper-case, mixed-case and Unicode-folded aliases (`"\u017Ferver"` folds to `server`);
  a lone case alias is accepted and lands on the right field; omitted versus `null`;
  `checkStrict` on arrays, nested paths, sibling objects and truncated input.
- Server: listener failure pending at shutdown is reported; `http.ErrServerClosed` is clean;
  forced close cancels the request context; forced close ends the connection but not a handler
  that ignores its context (the handler outlives `Serve`).

**Mutation checks.** With `checkStrict` disabled, 15 config test cases fail. With the serve-error
check disabled, `TestShutdownReportsPendingListenerFailure` fails. Both were restored afterwards.

**Smoke test** (built binary, `configs/example.json`, Linux):

- `GET /healthz` returns `200`, `application/json`, body `{"status":"ok"}`.
- `GET /nope` returns `404`; `POST /healthz` returns `405` with `Allow: GET, HEAD`; `HEAD` returns `200`.
- `null` `listen_addr`, repeated `listen_addr`, repeated `server`, case-alias repeat, unknown
  field, zero timeout and trailing data each exit 1 with a field-specific message.
- Invalid configs fail before any bind attempt. Verified by occupying `127.0.0.1:18081` first:
  the invalid configs still produced config errors, while a valid config on the same port
  produced `bind: address already in use`.
- Second instance on the same port exits 1; `SIGTERM` and `SIGINT` each log
  `shutdown started` / `shutdown complete`, exit 0, release the port, and leave no process.

**Correction to the original smoke-test evidence.** The first delivery reported "port never
bound" for an invalid config. That check used `ss`, which is not installed in the sandbox, so the
`|| echo` fallback printed the message unconditionally and proved nothing. The claim was true by
construction (config loads before `net.Listen`) but was not verified until the occupied-port test
above.

### CI

Workflow: `.github/workflows/ci.yml`. **Execution status: NOT RUN** (no GitHub Actions run has
been observed).

Verified from sources reachable from the sandbox:

- `actions/checkout` `v7.0.1` = `3d3c42e5aac5ba805825da76410c181273ba90b1` and `actions/setup-go`
  `v7.1.0` = `d8cbb8045d7f43706b9177cceb36c1f91a6644d5`, resolved with `git ls-remote --tags`
  (lightweight tags, so each SHA is the commit). The pinned commits serve `action.yml` and
  `package.json` reporting versions 7.0.1 and 7.1.0, and both declare `using: node24`.
- setup-go reads the `go` line of `go.mod` (`go 1.26` becomes the spec `1.26`), treats it as a
  semver range (`>=1.26.0 <1.27.0`; it is not coerced to `1.26.0`), and forces `GOTOOLCHAIN=local`
  so no other toolchain is downloaded.
- With the default `check-latest: false`, setup-go uses a matching version cached on the runner
  image. The Windows 2025 and Ubuntu 26.04 image readmes both listed Go 1.26.11 as the cached
  1.26 patch, while the `actions/go-versions` manifest lists 1.26.12 as newest. So the workflow
  sets `check-latest: true` to get the newest 1.26 patch.
- `cache: true` (the default) without a `go.sum` produces a warning, not a failure; the workflow
  sets `cache: false` because there are no dependencies.
- `ubuntu-latest` currently maps to Ubuntu 26.04 (gcc 15.2.0), so the mandatory Linux race step
  has a C compiler. The race step has no `continue-on-error`. Windows runs normal build, vet and
  tests only and never needs a Windows C toolchain.
- Locally exercised: YAML parses, and the formatting step exits 1 on an unformatted file.

Caveats: the evidence above is from repository and image documentation fetched at review time,
and `-latest` runner labels can change. No workflow run has confirmed any of it.

### Environment (sandbox where verification ran)

| Item | Value |
|---|---|
| Where it ran | Linux sandbox, **not** the owner's Windows machine |
| OS / arch | Ubuntu 24.04.5 LTS, linux/amd64 |
| Resources | 1 visible CPU core, about 4 GB RAM |
| Go | 1.26.8 from the Ubuntu archive (`golang-1.26-go`); `go.dev` is unreachable from the sandbox |
| Git / gcc | 2.43.0 / 13.3.0 (CGO_ENABLED=1) |
| Not used | Docker, Redis (unavailable); Node.js (present, unused) |

Go versions: `go.mod` declares `go 1.26`. Supported releases at review time were 1.27 (latest
1.27.5) and 1.26 (latest 1.26.12, per the `actions/go-versions` manifest). The owner runs 1.27.5,
the sandbox 1.26.8 and CI will install the newest 1.26 patch, so no two environments are the
same. Nothing has been run on Go 1.27.

### Important architectural decisions

- Modular monolith, standard library only, no dependencies.
- Strict JSON config; all fields optional; zero timeouts rejected; loopback default.
- `server.Serve` takes an open listener and a context; `shutdown` is a separate method.
- Phase order is fixed by the supervisor (`ARCHITECTURE.md` section 12).

### Deviations from the original brief

- `.gitattributes` (`eol=lf`) so `gofmt` checks do not fail on Windows checkouts.
- CI matrix covers Linux and Windows (the owner develops on Windows).
- No tests for `cmd/gateflow`; covered by the manual smoke test only.
- `Config.Server` is a value rather than a pointer (simplification after the strictness fix).

### Outstanding limitations and risks

- CI never executed; action SHAs and Go version selection are verified from source, not from a run.
- Not tested on Windows or on Go 1.27; local race detection is unavailable on the owner's machine.
- Handler goroutines are not joined at shutdown. Phase 1 proxy code must derive all upstream work
  from `r.Context()`.
- On Windows only Ctrl+C (`os.Interrupt`) triggers graceful shutdown; `SIGTERM` is not delivered.
- A second Ctrl+C during shutdown does nothing; `shutdown_timeout` is the only backstop.
- A listener failure that surfaces after `Shutdown` has already begun is reported by `net/http` as
  `ErrServerClosed` and cannot be distinguished from the shutdown itself.
- Field names are case-insensitive (stdlib behaviour); stricter exact-case matching was not added.
- `MaxHeaderBytes` is the Go default (1 MiB); body limits arrive with proxying.
- A non-loopback or wildcard `listen_addr` is accepted without a warning (operator choice).
- No access logging, metrics or request IDs yet.
- Timing-based tests use bounded waits and a 50-100 ms shutdown timeout; no flakes in 30 race
  repetitions, but a slow CI host could expose one.

### Git status

Branch `main`, two local commits, no remote configured, nothing pushed. Commit author is a
placeholder (`GateFlow Phase 0 (placeholder)`); the owner's real repository is `F:\GateFlow`.
The delivery archive is `gateflow-phase0-reviewed.zip`, built with `git archive` (no `.git`,
caches, credentials, dependencies or binaries).

#### Historical record: original Phase 0 delivery (before review)

Kept for accuracy. These results were produced under the earlier provisional module path
`example.com/gateflow` and were **not** regenerated or rewritten. Current results are above.

| Check | Result at the time |
|---|---|
| gofmt, vet, build | PASS |
| `go test` / `go test -race` | PASS (18 top-level tests, 52 including subtests) |
| `go test -race -count=30 ./internal/...` | PASS |
| Coverage | config 100%, server 100% |
| Smoke test | PASS, except the "port never bound" claim (see correction above) |

```text
$ go test -count=1 ./...
?   	example.com/gateflow/cmd/gateflow	[no test files]
ok  	example.com/gateflow/internal/config	0.007s
ok  	example.com/gateflow/internal/server	0.141s

$ go test -race -count=1 ./...
?   	example.com/gateflow/cmd/gateflow	[no test files]
ok  	example.com/gateflow/internal/config	1.034s
ok  	example.com/gateflow/internal/server	1.339s
```
