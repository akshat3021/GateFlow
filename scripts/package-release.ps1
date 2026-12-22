# Package from tracked sources; no network publishing or implicit installs.
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [ValidatePattern('^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z][0-9A-Za-z.-]*)?$')]
    [string]$Version,
    [Parameter(Mandatory = $true)]
    [ValidateSet('windows', 'linux')]
    [string]$TargetOS,
    [switch]$AllowDirty
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$oldOS = $env:GOOS
$oldArch = $env:GOARCH
$oldCGO = $env:CGO_ENABLED
$oldToolchain = $env:GOTOOLCHAIN
Push-Location $root
try {
    $commit = (git rev-parse HEAD)
    if ($LASTEXITCODE -ne 0) { throw 'Cannot resolve Git commit' }
    $changes = @(git status --porcelain --untracked-files=normal)
    if ($LASTEXITCODE -ne 0) { throw 'Cannot inspect Git status' }
    $dirty = $changes.Count -gt 0
    if ($dirty -and -not $AllowDirty) { throw 'Working tree is dirty; use -AllowDirty only for local candidates' }
    if ($Version -notmatch '-') {
        if ($dirty -or $AllowDirty) { throw 'Final releases require a clean tree without -AllowDirty' }
        $tags = @(git tag --points-at HEAD)
        if ($LASTEXITCODE -ne 0 -or $Version -cnotin $tags) { throw 'Final release version must tag HEAD' }
    }
    $name = "gateflow-$Version-$TargetOS-amd64"
    $base = Join-Path $root (Join-Path 'dist' $Version)
    $stage = Join-Path $base $name
    $archive = "$stage.zip"
    if ((Test-Path -LiteralPath $stage) -or (Test-Path -LiteralPath $archive) -or (Test-Path -LiteralPath "$archive.sha256")) {
        throw "Output already exists: $stage. Choose a new candidate version."
    }
    New-Item -ItemType Directory -Path $stage -Force | Out-Null
    $env:GOOS = $TargetOS
    $env:GOARCH = 'amd64'
    $env:CGO_ENABLED = '0'
    $env:GOTOOLCHAIN = 'local'
    $suffix = if ($TargetOS -eq 'windows') { '.exe' } else { '' }
    $goVersion = (go version)
    if ($LASTEXITCODE -ne 0) { throw 'Go version check failed' }
    foreach ($command in @('gateflow', 'mock-upstream')) {
        $binary = Join-Path $stage "$command$suffix"
        & go build -trimpath -buildvcs=true -o $binary "./cmd/$command"
        if ($LASTEXITCODE -ne 0) { throw "Build failed: $command" }
    }
    # Explicit allowlist: never copy the working directory, .env or local configs.
    foreach ($file in @('LICENSE', 'README.md', 'DEPLOYMENT.md', 'CHANGELOG.md', 'SECURITY.md', 'PERFORMANCE_REPORT.md', 'BENCHMARKS.md', 'ARCHITECTURE.md', 'USAGE.md')) {
        Copy-Item -LiteralPath $file -Destination $stage
    }
    $imageDir = Join-Path $stage 'docs/images'
    New-Item -ItemType Directory -Path $imageDir -Force | Out-Null
    foreach ($file in @('dashboard-traffic.webp', 'dashboard-routes.webp')) {
        Copy-Item -LiteralPath (Join-Path 'docs/images' $file) -Destination $imageDir
    }
    $evidenceDir = Join-Path $stage 'benchmarks/2026-12-22'
    New-Item -ItemType Directory -Path $evidenceDir -Force | Out-Null
    foreach ($file in @('matrix.txt', 'redis.txt', 'sustained.txt', 'alloc.txt', 'verification.txt')) {
        Copy-Item -LiteralPath (Join-Path 'benchmarks/2026-12-22' $file) -Destination $evidenceDir
    }
    $configDir = Join-Path $stage 'configs'
    New-Item -ItemType Directory -Path $configDir | Out-Null
    foreach ($file in @('release-demo.json', 'example.json', 'demo.json', 'pool-demo.json', 'policy-demo.json', 'breaker-demo.json', 'observability-demo.json', 'redis-demo.json', 'redis-demo-second.json')) {
        Copy-Item -LiteralPath (Join-Path 'configs' $file) -Destination $configDir
    }
    @(
        "version=$Version"
        "commit=$commit"
        "source_dirty=$($dirty.ToString().ToLowerInvariant())"
        "target=$TargetOS/amd64"
        "toolchain=$goVersion"
        'cgo_enabled=0'
    ) | Set-Content -LiteralPath (Join-Path $stage 'BUILD_INFO.txt') -Encoding Ascii
    Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $archive
    $hash = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
    "$hash  $name.zip" | Set-Content -LiteralPath "$archive.sha256" -Encoding Ascii
    Write-Host "Package: $archive"
    Write-Host "SHA256:  $hash"
}
finally {
    $env:GOOS = $oldOS
    $env:GOARCH = $oldArch
    $env:CGO_ENABLED = $oldCGO
    $env:GOTOOLCHAIN = $oldToolchain
    Pop-Location
}
