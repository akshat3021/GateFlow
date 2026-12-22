# Phase 5B — security and concurrency review

Status: candidate, awaiting owner Go verification. Phase 5C is not started.

## Accepted baseline (Phase 5A)

Owner Windows formatting, vet, normal/race tests and build passed. The
real Redis integration test passed with the race detector; two gateways
on ports 8080/8081 shared a quota (20 attempts: 3 accepted, 17 rejected,
including refill during the burst). During a Redis outage the rate-limited
route failed closed, while both liveness checks returned 200. Both gateways
returned 200 after Redis restarted without gateway restart. The demo Redis
is deliberately nonpersistent; this is not an HA or durability test.
Owner screenshot: CI #9 green, main, 1m45s; individual job logs not inspected.

## Findings and changes

- Raw metrics lacked the Host restriction already enforced on dashboard
  targets. Both now require numeric loopback Host values, and metrics
  responses (including denials) are noncacheable and use nosniff.
- Public routes forwarded gateway credential headers. Outbound rewriting
  now strips X-API-Key and underscore aliases on all routes. This is an
  intentional compatibility change; upstream-owned Authorization is preserved.
- Existing defenses reviewed: configuration-only upstream selection, forwarding
  header scrubbing, bounded request bodies, strict route parsing, auth before
  quota/selection, fixed log labels, bounded Redis decisions, no automatic
  application retries. This is source review and targeted regression coverage,
  not a complete penetration test.
- Added real HTTP admin and credential regressions, mixed concurrent
  auth/quota/accounting verification, Redis capacity/cancellation regression
  and an opt-in concurrent real Redis quota integration test.

Reference: OWASP Web Security Testing Guide, DNS Rebinding:
https://wstg.owasp.org/latest/15-Client-side/19-DNS_Rebinding/

## Remaining boundaries

Local admin access is not authenticated; loopback and Host validation do not
protect against local privileged software or a proxy that rewrites Host.
Plain HTTP requires a separate trusted TLS boundary before real credentials.
Redis is local, trusted and nonpersistent in the demo; quotas can reset if
Redis loses state. Upstreams are operator-trusted destinations; gateway
credentials sent in query strings or bodies are not redacted from forwarded
application data. No claim of public deployment readiness.

## Verification

| Check | Result |
|---|---|
| Go formatting, vet, normal tests, race tests, build | NOT RUN (compiler absent in implementation workspace) |
| New real Redis integration | NOT RUN (requires owner Redis) |
| Patch whitespace and clean baseline replay | PASS |
| Phase 5B Windows, manual smoke and GitHub CI | NOT RUN |

Owner next action: apply patch, format, run mandatory Go checks and Redis
integration with the race detector, smoke-test the numeric Host boundary,
review the diff and push only after checks pass. Update PROJECT_STATE.md and
PROJECT_HANDOFF.md with the actual results and commit/CI checkpoint. Do not
begin Phase 5C until approved. No load benchmark was performed in Phase 5B.
