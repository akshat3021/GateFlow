# AGENTS.md — GateFlow engineering instructions

This is the canonical instruction file for anyone (human or AI agent) changing this repository.
`CLAUDE.md` imports it; do not duplicate its content elsewhere.

## Objective

GateFlow is a lightweight API gateway and traffic manager written in Go, built as a portfolio
project to demonstrate reverse proxying, concurrency, load balancing, health monitoring, rate
limiting, fault tolerance, security, observability and performance engineering.

For a new chat or collaborator, read `PROJECT_HANDOFF.md` first, then reconcile its
checkpoint with current Git/source and `PROJECT_STATE.md`. Respect the owner's pause or phase
authorization; do not assume historical verification is current. Target design lives in
`ARCHITECTURE.md`.

## Phase authorization

- Work only within the phase `PROJECT_STATE.md` marks as authorized.
- A finished phase ends in supervisor review. Never start the next phase on your own.
- Do not implement planned features early, and do not create empty packages for them.
- Do not accept configuration fields for features that do not exist yet.

## Development conventions

- Go standard library first. A new dependency needs a written justification in `ARCHITECTURE.md`.
- Never add web frameworks, DI frameworks, databases or extra infrastructure without approval.
- Go version policy: `go.mod` declares the oldest currently supported Go release; CI installs the
  newest patch of it via `go-version-file`. Raise it only when that release leaves support.
- Packages live under `internal/` and own their state. No package-level mutable state.
- Concise, idiomatic code. No speculative interfaces, abstractions or redundant comments. Comment
  the why, not the what.
- Wrap errors with `%w` and context. Never discard an error silently.
- Every goroutine has an owner, a cancellation path and a test that proves it stops.
- Tests sit next to the code, use `t.TempDir`, `httptest` and ephemeral ports, never fixed ports,
  and synchronize with channels or bounded polling instead of arbitrary sleeps.
- Module path is `github.com/akshat3021/GateFlow` (case-sensitive). Keep imports consistent with it.
- The approved phase order is in `ARCHITECTURE.md` section 12; do not reorder phases without
  supervisor authorization.

## Security constraints

- Upstream destinations come only from operator configuration, never from request data
  (no open proxy, no SSRF).
- Bind to loopback by default. Non-loopback binding is an explicit operator choice.
- No secrets in the repository, example configs, logs, metrics labels or health output.
- Health output exposes nothing about the host, environment or configuration.
- Every timeout is explicit; zero timeouts are rejected.
- Treat all request data as hostile; bound sizes, counts and cardinality.

## Testing requirements

Before declaring work complete, run from the repository root and record real output:

```sh
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
go build ./...
```

Use the labels PASS, FAIL, NOT RUN and NOT APPLICABLE. A skipped check is NOT RUN, never PASS.
Race detection needs cgo and a compatible C compiler. If it cannot run locally (for example the
owner's MinGW 6.3.0 setup), report NOT RUN locally; Linux CI runs it as a mandatory check.

## Documentation standards

- README: concise, public-facing, lists only implemented capabilities.
- ARCHITECTURE: keep implemented and planned architecture clearly separated.
- PROJECT_STATE: update on every phase change with exact commands and results.
- Do not describe the system as distributed, production-ready or high-performance until verified
  by evidence recorded in the repository.

## Prohibition on fabricated results

Never invent, estimate or paraphrase test output, benchmark numbers, CI status or verification
claims. Do not claim GitHub Actions passed unless a workflow run on GitHub actually succeeded.
If something was not run, say so.

## Git

Do not push, publish, force-push or create external resources without the owner's authorization.
