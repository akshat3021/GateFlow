# PROJECT_STATE

**Status: `PHASE_0_AWAITING_FINAL_APPROVAL`**

**Next permitted action: supervisor final approval of Phase 0. Do not start Phase 1 until it is authorized.**

## Current phase

Phase 0 (architecture, requirements, repository foundation and development environment),
reviewed once and corrected. Nothing has been pushed to GitHub.

## Owner environment (as reported by the owner; not independently verified)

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

## Corrections applied (supervisor review)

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

## Implemented functionality

- `cmd/gateflow`: `-config <file>`, config loaded and validated before any listener, JSON logs to
  stderr, `SIGINT`/`SIGTERM` handling.
- `internal/config`: strict JSON config (defaults, validation, all problems reported together).
- `internal/server`: `http.Server` with explicit timeouts, `GET /healthz`, bounded shutdown with
  forced close at the deadline, listener-error propagation.
- GitHub Actions workflow (written, never executed on GitHub).
- README, AGENTS, CLAUDE (imports AGENTS), ARCHITECTURE, this file.

Not implemented (by design): proxying, routing, load balancing, health checking, rate limiting,
circuit breakers, authentication, metrics, access logs.

## Verification (current, after corrections)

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

## CI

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

## Environment (sandbox where verification ran)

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

## Important architectural decisions

- Modular monolith, standard library only, no dependencies.
- Strict JSON config; all fields optional; zero timeouts rejected; loopback default.
- `server.Serve` takes an open listener and a context; `shutdown` is a separate method.
- Phase order is fixed by the supervisor (`ARCHITECTURE.md` section 12).

## Deviations from the original brief

- `.gitattributes` (`eol=lf`) so `gofmt` checks do not fail on Windows checkouts.
- CI matrix covers Linux and Windows (the owner develops on Windows).
- No tests for `cmd/gateflow`; covered by the manual smoke test only.
- `Config.Server` is a value rather than a pointer (simplification after the strictness fix).

## Outstanding limitations and risks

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

## Git status

Branch `main`, two local commits, no remote configured, nothing pushed. Commit author is a
placeholder (`GateFlow Phase 0 (placeholder)`); the owner's real repository is `F:\GateFlow`.
The delivery archive is `gateflow-phase0-reviewed.zip`, built with `git archive` (no `.git`,
caches, credentials, dependencies or binaries).

## Historical record: original Phase 0 delivery (before review)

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
