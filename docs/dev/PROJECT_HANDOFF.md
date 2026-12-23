# GateFlow — project handoff

Last verified checkpoint: 2026-12-20 (owner-reported Windows output).
Owner: Akshat Aswal. This is the entry point for a new AI assistant, collaborator,
or account. It is not a replacement for the source, tests, or engineering history.

## Stop point — read first

**Current status: `PHASE_3B_LOCALLY_VERIFIED_AWAITING_CI`.**

**Development is paused at the owner's explicit request. Do not start Phase 4 or
any new implementation until the owner authorizes it.** The latest Phase 3B
patch was applied to the owner's Windows checkout and the full automated suite
passed. The real-process circuit breaker demonstration, commit, push, Phase 3B
CI, and final approval have not been reported. Do not claim they happened.

| Phase | Status | Evidence / scope |
|---|---|---|
| 0 | Approved | Go foundation, strict JSON config, health endpoint, structured logging and graceful shutdown; owner CI #1 green |
| 1 | Approved | HTTP reverse proxy, strict routing/path policy, safe error handling, bounded body and transport limits, mock services; Windows build/tests/race + smoke; CI #3 green |
| 2 | Approved | Round robin, least connections, active health, failover/recovery; Windows build/tests/race + smoke; CI #4 green |
| 3A | Approved | API-key authentication and bounded concurrent token buckets; Windows build/tests/race + smoke; CI #5 green |
| 3B | Implemented; automated local checks passed | Circuit breakers; real-process demonstration, commit, CI and final approval pending |
| 4 | Not started | Observability: metrics, logging and monitoring dashboard |
| 5 | Not started | Distributed functionality, concurrency verification, security review, failure simulation and benchmarking |
| 6 | Not started | Deployment, public documentation and release |
| 7 | Not started | Resume integration and interview preparation |

There are eight numbered phases (0–7), with Phase 3 split into A/B. Three full
numbered phases are approved; Phase 3A is approved but Phase 3 is not complete.

## 1. Purpose and engineering direction

GateFlow is an original, lightweight API gateway and traffic manager written
in Go. Its purpose is to demonstrate backend and systems engineering for a
portfolio: HTTP semantics, secure routing, concurrency, transport reuse,
load balancing, availability, access control, resource limits, failure
isolation and eventually observability, benchmarks and deployment.

This is a development/learning gateway, not a claim of production readiness
or measured high performance. Prefer maintainable, idiomatic Go and the
standard library. Do not introduce infrastructure or dependencies for features
that do not need them. The owner wants to understand the engineering for
internships, placements and interviews, not merely accumulate AI-generated code.

## 2. Repository and environment

- Repository: https://github.com/akshat3021/GateFlow
- Remote: `https://github.com/akshat3021/GateFlow.git`
- Owner's local checkout: `F:\GateFlow`; branch: `main`.
- Module: `github.com/akshat3021/GateFlow` (capitalization is intentional).
- Language: Go; `go.mod` declares Go 1.26. Owner's last reported version
  was Go 1.27.5 windows/amd64. No external Go dependencies or go.sum required.
- Owner's Go paths: GOROOT `F:\go`, GOPATH `F:\GoWorkspace`,
  GOCACHE `F:\GoCache`, GOMODCACHE `F:\GoWorkspace\pkg\mod`.
  These are owner-machine details, not hard-coded project requirements.
- Windows race detection was enabled with x86_64-w64-mingw32 GCC 14.2.0,
  libsynchronization.a available, CGO_ENABLED=1. Earlier 32-bit MinGW 6.3.0
  was insufficient. Recheck if using another machine.
- No Docker, Redis, database, Node, external service or frontend required today.
- Default listener: loopback `127.0.0.1:8080`; mock services on loopback
  ports 9001 and 9002. Executables under ignored `bin/`.
- CI: `.github/workflows/ci.yml`, pushes to main and PRs, Ubuntu and Windows
  matrix; pinned action SHAs, Go version-file, Linux formatting/modules/race,
  both OS vet/normal tests/build. Do not assume individual job logs were
  inspected merely because the owner supplied a green workflow screenshot.

The last observed pushed checkpoint was Phase 3A (CI #5 green, 1m53s).
The owner applied Phase 3B locally afterward. Its source may still be
uncommitted. Check actual Git state, not assumptions about tags or remote HEAD.

## 3. Canonical project documents

- `AGENTS.md`: engineering conventions, security constraints and workflow.
- `CLAUDE.md`: imports AGENTS.md, no duplicated policy.
- `ARCHITECTURE.md`: detailed implemented design, residual limitations and
  approved roadmap. Planned designs are not implemented features.
- `PROJECT_STATE.md`: chronological evidence, phase status, and next action.
- `README.md`: public onboarding, configuration reference and demo commands.
- This handoff: concise portable snapshot. It incorporates later owner test
  results than the archived Phase 3B candidate state. Some earlier patches
  intentionally omitted PROJECT_STATE.md to preserve locally edited history.
  If files disagree, inspect Git/source and ask the owner before acting;
  the explicit pause in this handoff must be respected.

## 4. Source map

| File / directory | Responsibility |
|---|---|
| cmd/gateflow/main.go | Config validation before listen, logger, gateway/server wiring, signal context |
| cmd/mock-upstream/ | Demonstration HTTP service; returns request details, supports status and delay simulation |
| internal/config/config.go | Defaults, strict decoder, server/proxy/routing/upstream/pool/health validation |
| internal/config/policy.go | API key environment-name and rate-limit validation |
| internal/config/breaker.go | Optional circuit breaker settings validation |
| internal/server/server.go | HTTP listener, deadlines, graceful shutdown, serve errors |
| internal/gateway/gateway.go | Dispatch, policies, body budget, selection, upstream deadline and reservation lifecycle |
| internal/gateway/route.go | Safe request-target parsing and whole-segment prefix matching |
| internal/gateway/proxy.go | ReverseProxy.Rewrite, forwarding header sanitation, response/error hooks |
| internal/gateway/pool.go | Pool mutex, RR/LC selection, active count, health probe workers |
| internal/gateway/policy.go | API-key checking, authentication result and client identity |
| internal/gateway/limiter.go | Integer-credit token bucket, bounded map and LRU |
| internal/gateway/breaker.go | Per-upstream circuit state, admission and outcome accounting |
| internal/**/*_test.go | Unit, regression, concurrency and real HTTP integration tests |
| configs/ | example.json, demo.json, pool-demo.json, policy-demo.json, breaker-demo.json |

## 5. Implemented request lifecycle and invariants

1. Validate request target (origin-form only, reject ambiguous or unsafe
   percent-encoding, invalid UTF-8, separators, dot segments, nested escapes).
2. Handle gateway liveness GET/HEAD /healthz; reserve /_gateflow/ path space.
3. Longest whole-segment prefix route match; optional prefix stripping; reject
   unsupported upgrades. Unknown route gives 404.
4. Optional matched-route API key authentication, then token bucket admission.
5. Buffer and validate request body with per-request size and shared logical
   memory budget; reject trailers. Release budget on all exits.
6. Select fixed upstream or eligible pool member. Pooled member needs active
   health and permission from its optional breaker. Reserve and release the
   in-flight count safely.
7. Apply upstream request deadline, use shared bounded HTTP transport and
   ReverseProxy.Rewrite. No gateway-level cross-backend retries.
8. Classify outcomes safely; return response and release resources.

Key implementation decisions:

- Destinations are operator-configured HTTP(S) origins only, never taken from
  request data. Replace untrusted forwarding headers; preserve validated path
  and query bytes. TLS termination for inbound traffic remains external.
- Config rejects unknown/repeated keys, case-fold duplicates, null, invalid
  values, excess size and timeout arithmetic overflow. No network binding on
  configuration errors.
- RR rotates eligible members; LC chooses lowest concurrent reservation count
  with rotating ties; pool state is shared across routes using that pool.
  Health probes are independent per membership, bounded, cancelable, joined at
  Close. Unknown initial health is excluded. Fixed routes are not health-gated.
- Auth is opt-in with `api_key_envs` list (environment references, not secrets).
  Compare fixed-size SHA-256 digests with constant-time comparison; exactly
  one X-API-Key header; consumed key removed before forwarding on protected route.
  No inherited access policy between route prefixes.
- Rate limit is opt-in per route and identity (authenticated key index, else
  canonical TCP peer IP; ignore forwarded IP). Integer-credit token bucket
  uses one mutex, bounded client map and LRU. Evict only a fully refilled oldest
  bucket under pressure; otherwise reject with 429 Retry-After. No refunds.
- Optional `circuit_breaker` per named upstream shares state across fixed
  routes and pools. Consecutive failures count upstream 5xx, pre-header
  transport error and deadline; non-5xx final headers reset. Pre-header client
  cancellation neutral. One half-open trial after cooldown, generation check
  rejects stale results. Header outcomes recorded before forwarding; body
  streaming failures later do not affect breaker. No health probe can override
  breaker. 503 if no eligible destination; admitted upstream failures returned
  without replay. State is process-local.
- Errors and logs use fixed phrases/classes and controlled config metadata.
  Do not add user-controlled paths, query values, credentials or raw errors to
  logs/metrics. No secrets in public repo or handoff.
- Body budget is logical allocation accounting, not a bound on heap/RSS.
  No streaming uploads, upgrades/WebSockets, inbound TLS, trusted proxy mode,
  passive health, weighted routing, distributed rate limits, metrics or
  dashboard yet. Do not overstate SSRF/path protection or production readiness.

## 6. Verified evidence and pending work

Latest owner output after applying Phase 3B patch:

| Command | Observed result |
|---|---|
| git apply --check, git apply | No errors |
| gofmt -w cmd internal; gofmt -l . | No remaining formatting output |
| go vet ./... | No errors |
| go test -count=1 ./... | mock-upstream 4.158s, config 1.790s, gateway 10.057s, server 3.150s OK; cmd/gateflow has no test files |
| go test -race -count=1 ./... | mock-upstream 4.766s, config 2.038s, gateway 11.986s, server 4.460s OK; cmd/gateflow has no test files |
| go build ./...; git diff --check | No errors |
| Phase 3B manual demo | NOT RUN / not reported |
| Phase 3B commit, push, CI | NOT CONFIRMED |
| Phase 4 implementation | NOT STARTED |

Prior local evidence:
- Phase 1: liveness 200, users/products reverse proxy 200, POST five-byte
  body preserved, unknown route 404, unavailable backend 502 and slow backend
  504; normal and race suite passed. Go 1.27 parser error wording required a
  test assertion correction, not weakened strict JSON behavior.
- Phase 2: A/B/A/B/A/B across six RR calls; when both stopped, route 503
  while /healthz 200; one service restarted and resumed 200; health transitions
  logged. Cancellation regression harness had to recover only
  http.ErrAbortHandler when calling ServeHTTP directly. Corrected test passed
  20 race-enabled repetitions; full suite passed.
- Phase 3A: missing/wrong key 401, correct key 200; burst of ten produced
  two 200 and eight 429, then 200 after waiting; public route 200 and liveness
  200. Full tests/race passed. CI #5 green.
- Prior cloud coding workspace did not have a functioning Go compiler/gofmt.
  Local Windows results are owner-reported; do not convert unrun checks to PASS.

## 7. When the owner explicitly resumes Phase 3B verification

First inspect `git status --short`, `git --no-pager log --oneline -5`,
`git tag --list`, and current docs. If Phase 3B code is present, do not reapply
the patch. If another account has only the pushed Phase 3A checkout, obtain the
owner's current source/patch, inspect it and run `git apply --check` before
applying; never overwrite local work.

Windows CMD from the repo (stop old GateFlow/mock processes first with Ctrl+C):

```bat
cd /d F:\GateFlow
go build -o bin\gateflow.exe .\cmd\gateflow
go build -o bin\mock-upstream.exe .\cmd\mock-upstream
```

Separate terminals, both commands run from F:\GateFlow:

```bat
bin\mock-upstream.exe -name users -listen 127.0.0.1:9001
```

```bat
bin\gateflow.exe -config configs\breaker-demo.json
```

Third terminal: confirm 200, then run the next line as one CMD command to avoid
waiting beyond the 15-second cooldown by mistake.

```bat
curl.exe -i http://127.0.0.1:8080/api/breaker/42
curl.exe -i "http://127.0.0.1:8080/api/breaker/42?status=500" & curl.exe -i "http://127.0.0.1:8080/api/breaker/42?status=500" & curl.exe -i http://127.0.0.1:8080/api/breaker/42
timeout /t 16 /nobreak
curl.exe -i http://127.0.0.1:8080/api/breaker/42
curl.exe -i http://127.0.0.1:8080/api/breaker/42
```

Expected (not observed yet): 200; 500, 500, 503; then 200, 200. Gateway
logs state transitions open, half_open, closed. Verify owner output before
approval. Do not start Phase 4 automatically even after this succeeds.
On owner approval, update PROJECT_STATE.md/README/ARCHITECTURE/handoff,
commit the reviewed changes, push main, verify CI, and tag the approved
checkpoint if owner authorizes and tag does not already exist.

## 8. Workflow for every future assistant

- Read this file, AGENTS.md, PROJECT_STATE.md, ARCHITECTURE.md and relevant code.
  Verify actual status; treat old phase reports as history. Ask before starting
  any new phase, changing scope or pushing. Never implement speculative features.
- Prefer concise maintainable implementations, focused test suites, regression
  tests for each fix, and justified abstractions; no filler docs, unnecessary
  frameworks, unfounded benchmark claims or hidden assumptions.
- Work directly in the project when a coding workspace is available; if not,
  use a reviewed incremental patch and optionally a clean source ZIP. The owner
  currently wants implementation here, not generated prompts for Claude.
- Verify in each phase: `gofmt -l .`, `go vet ./...`,
  `go test -count=1 ./...`, `go test -race -count=1 ./...`,
  `go build ./...`, `go mod verify`, `go mod tidy -diff`,
  `git diff --check`; add targeted tests and real-process smoke as appropriate.
  Record actual output/environment and PASS/FAIL/NOT RUN accurately.
- Protect public-facing artifacts: no keys, personal credentials, .git data,
  unreviewed binaries, caches or local config in archives. Preserve owner's
  changes and commit history. No force-push or remote changes without permission.
- Update this handoff and PROJECT_STATE.md at each verified checkpoint
  (including pending items, latest commit/CI evidence, exact next action).
  Keep README public-facing and ARCHITECTURE technically focused.

## 9. Starting a new chat or account

Provide the current repository checkout/branch or a clean source ZIP including
this file. If the repo is private, give authorized access or upload the source;
a chat link or handoff document alone does not grant repository access.
If Phase 3B has not been pushed, a fresh main clone will not include its local
changes. Share the reviewed Phase 3B patch or a current clean snapshot as well,
rather than assuming the remote is current.

Suggested first message:

> This is GateFlow, my Go API gateway portfolio project. Read PROJECT_HANDOFF.md,
> AGENTS.md, PROJECT_STATE.md, ARCHITECTURE.md and the actual source. Reconcile
> the handoff with Git status/log and tell me the current phase, verified
> results, pending checks and allowed next action. Do not implement a new phase
> or push code until I explicitly authorize it. Continue using the existing
> design, testing and commit workflow.

This handoff contains neither a permission to start a future phase nor a claim
that any unreported verification passed.
