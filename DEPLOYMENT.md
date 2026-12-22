# Deployment and release

The proposed first release is **v0.1.0**. It is a local runnable demo,
not a publicly hosted or production-ready gateway.

## Build a release package

Requires Go 1.26+, Git and PowerShell 5.1+ (Windows) or PowerShell 7 (Linux).
From the root, in Windows Command Prompt:

```bat
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\package-release.ps1 -Version v0.1.0-rc.1 -TargetOS windows -AllowDirty
powershell -NoProfile -ExecutionPolicy Bypass -File scripts\smoke-release.ps1 -Archive dist\v0.1.0-rc.1\gateflow-v0.1.0-rc.1-windows-amd64.zip
```

The process-local execution-policy override permits these reviewed local
scripts; it does not change the machine's permanent configuration.
-AllowDirty is for local candidates only. A final package requires a clean
working tree and a matching tag. A new version label avoids overwriting
existing output. Dist is ignored by Git.

Linux (PowerShell 7 and Go):

```sh
pwsh -NoProfile -File scripts/package-release.ps1 -Version v0.1.0-rc.1 -TargetOS linux
pwsh -NoProfile -File scripts/smoke-release.ps1 -Archive dist/v0.1.0-rc.1/gateflow-v0.1.0-rc.1-linux-amd64.zip
```

The release builder uses CGO_ENABLED=0, go build -trimpath and VCS metadata;
BUILD_INFO.txt records the source commit, dirty-tree status, target and
toolchain. Targets are Windows/amd64 and Linux/amd64. Names and contents
are allowlisted; no .env/local config is copied. ZIPs may differ byte-for-byte
across toolchains or timestamps; this is repeatable packaging, not a formal
bit-reproducibility guarantee. The sidecar checks for corruption, not
cryptographically signed publisher identity. The smoke checker verifies it,
extracts the archive and starts native binaries on temporary loopback ports.
It validates liveness, both backend responses, path stripping, metrics,
dashboard and an unmatched 404. It cleans up only its own children (forced
cleanup; graceful shutdown correctness is separately tested in Go).

## Run the extracted demo

Use three terminals from the extracted ZIP directory. Windows CMD:

```bat
mock-upstream.exe -name node-a -listen 127.0.0.1:9001
```

```bat
mock-upstream.exe -name node-b -listen 127.0.0.1:9002
```

```bat
gateflow.exe -config configs\release-demo.json
```

On Linux, after extracting, enable execution with
`chmod +x gateflow mock-upstream` and use `./gateflow` and `./mock-upstream`
with the same arguments (use forward slashes).

Use a fourth terminal:

```bat
curl.exe -i http://127.0.0.1:8080/healthz
curl.exe -i http://127.0.0.1:8080/api/demo/42
curl.exe -i http://127.0.0.1:8080/api/demo/42
curl.exe -i http://127.0.0.1:8080/nope
```

After health checks pass, the two data-plane responses should be 200 and
alternate node names; the unknown route is 404. On Linux use curl. Open
http://127.0.0.1:8080/_gateflow/dashboard in a local browser. For a health
failure demonstration, stop one mock using Ctrl+C, wait for the gateway to
mark it unhealthy, then verify the remaining backend serves
traffic; restart it and wait for its next successful health probe.
If ports are occupied, stop only your own old demo processes or alter copied
configuration and mock listen addresses consistently. Ctrl+C stops each
process; stop the gateway first to allow active requests to drain.

## Deployment boundaries

- No Docker, Redis, hosted account or external service required for this demo.
  The Redis demo is separate; follow USAGE.md.
- Keep the gateway and mock listeners on numeric loopback. Metrics and
  dashboard are read-only and unauthenticated; never expose them to the internet.
- A hosted deployment would need a real TLS/authentication/network boundary,
  operator-controlled upstreams, credential management, traffic controls,
  monitoring and an appropriate security review. Do not bind this demo to
  0.0.0.0 to make a portfolio link. The public deliverable is the source and
  download package, not a publicly exposed gateway.
- For configuration changes, validate by starting a separate local instance
  on a different port. There is no hot reload. Stop the old process and
  start the new version. Keep a known-good binary/configuration pair for
  rollback. Local rate-limit and breaker state resets on restart.

## GitHub release checklist

1. Pass owner local Go checks and package smoke. Commit Phase 6 on main.
2. Confirm CI green on both runner OSes, including native ZIP smoke.
3. Review repo contents and history for credentials/private information.
   MIT was selected by the owner; only the owner decides visibility.
4. Once approved, create and push annotated tag v0.1.0 on the verified
   commit. Tag CI runs the same checks, packages both native targets and
   uploads the ZIP and checksum as workflow artifacts. It does not create
   a GitHub Release. Artifact retention is 14 days.
5. Download both artifacts from the green tag run, extract the outer
   artifact archives, verify the included ZIP checksums, and upload the
   two ZIPs plus both .sha256 files to a manually created release for that
   tag. Use CHANGELOG.md for release notes. Do not publish unverified or
   dirty-tree candidates. For a public portfolio, make the repository
   public only once its history has been reviewed.
6. Record tag/CI/release evidence; update the handoff. Then begin Phase 7.

## Phase 6 verification status

| Check | Status |
|---|---|
| Phase 5C owner checks, benchmarks and CI #11 | PASS |
| Phase 6 patch application/replay and static checks | PASS |
| Go/compiler/PowerShell execution in implementation workspace | NOT RUN (tools unavailable) |
| Native Windows and Linux package smoke | NOT RUN |
| Phase 6 CI, release tag and publication | NOT RUN |

CI #11 screenshot showed commit 05b2b2c, duration 1m11s; individual job logs
were not separately inspected. This candidate introduces no runtime
gateway behavior changes.
