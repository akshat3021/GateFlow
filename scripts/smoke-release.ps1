# Check the extracted native archive using temporary loopback-only processes.
[CmdletBinding()]
param([Parameter(Mandatory = $true)][string]$Archive)

$ErrorActionPreference = 'Stop'
$archivePath = (Resolve-Path -LiteralPath $Archive).Path
$checksum = (Get-Content -LiteralPath "$archivePath.sha256" -Raw).Trim()
$expected = ($checksum -split '\s+', 2)[0]
if ($expected -notmatch '^[0-9a-fA-F]{64}$' -or
    (Get-FileHash -LiteralPath $archivePath -Algorithm SHA256).Hash -ne $expected) {
    throw 'Archive SHA256 mismatch'
}

$temp = Join-Path ([IO.Path]::GetTempPath()) ("gateflow-smoke-" + [guid]::NewGuid().ToString('N'))
$processes = @()
$listeners = @()
$client = $null
$handler = $null
New-Item -ItemType Directory -Path $temp | Out-Null
try {
    Expand-Archive -LiteralPath $archivePath -DestinationPath $temp
    $suffix = if ([Environment]::OSVersion.Platform -eq [PlatformID]::Win32NT) { '.exe' } else { '' }
    $gateway = Join-Path $temp "gateflow$suffix"
    $mock = Join-Path $temp "mock-upstream$suffix"
    if (-not (Test-Path -LiteralPath $gateway) -or -not (Test-Path -LiteralPath $mock)) {
        throw 'Archive does not contain native executables'
    }
    if ($suffix -eq '') {
        & chmod +x $gateway $mock
        if ($LASTEXITCODE -ne 0) { throw 'chmod failed' }
    }

    # Reserve three unique ephemeral ports, then release for the child listeners.
    # A concurrent bind after release may cause a smoke failure, never kill that owner.
    $ports = @()
    for ($i = 0; $i -lt 3; $i++) {
        $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
        $listener.Start()
        $listeners += $listener
        $ports += $listener.LocalEndpoint.Port
    }
    foreach ($listener in $listeners) { $listener.Stop() }
    $listeners = @()
    $config = Get-Content -LiteralPath (Join-Path $temp 'configs/release-demo.json') -Raw | ConvertFrom-Json
    $config.server.listen_addr = "127.0.0.1:$($ports[0])"
    $config.upstreams[0].url = "http://127.0.0.1:$($ports[1])"
    $config.upstreams[1].url = "http://127.0.0.1:$($ports[2])"
    $configPath = Join-Path $temp 'smoke.json'
    [IO.File]::WriteAllText($configPath, ($config | ConvertTo-Json -Depth 16), [Text.UTF8Encoding]::new($false))

    Add-Type -AssemblyName System.Net.Http
    $handler = [Net.Http.HttpClientHandler]::new()
    $handler.UseProxy = $false
    $handler.AllowAutoRedirect = $false
    $client = [Net.Http.HttpClient]::new($handler)
    $client.Timeout = [TimeSpan]::FromSeconds(2)

    function Read-Response([string]$Url) {
        $response = $client.GetAsync($Url).GetAwaiter().GetResult()
        try {
            return @{ status = [int]$response.StatusCode; body = $response.Content.ReadAsStringAsync().GetAwaiter().GetResult() }
        }
        finally { $response.Dispose() }
    }

    function Wait-Ready([string]$Url, [Diagnostics.Process]$Process) {
        $timer = [Diagnostics.Stopwatch]::StartNew()
        while ($timer.Elapsed.TotalSeconds -lt 15) {
            if ($Process.HasExited) { throw "Child exited before readiness: $Url" }
            try {
                $result = Read-Response $Url
                if ($result.status -eq 200) { return }
            }
            catch { # readiness polling tolerates transient request errors only until deadline
            }
            Start-Sleep -Milliseconds 100
        }
        throw "Readiness timeout: $Url"
    }

    for ($i = 1; $i -le 2; $i++) {
        $node = if ($i -eq 1) { 'node-a' } else { 'node-b' }
        $p = Start-Process -FilePath $mock -ArgumentList @('-name', $node, '-listen', "127.0.0.1:$($ports[$i])") -PassThru -RedirectStandardOutput (Join-Path $temp "$node.stdout") -RedirectStandardError (Join-Path $temp "$node.stderr")
        $processes += $p
        Wait-Ready "http://127.0.0.1:$($ports[$i])/healthz" $p
    }
    $p = Start-Process -FilePath $gateway -ArgumentList @('-config', ('"{0}"' -f $configPath)) -PassThru -RedirectStandardOutput (Join-Path $temp 'gateway.stdout') -RedirectStandardError (Join-Path $temp 'gateway.stderr')
    $processes += $p
    $base = "http://127.0.0.1:$($ports[0])"
    Wait-Ready "$base/healthz" $p
    Wait-Ready "$base/api/demo/42" $p
    $nodes = @{}
    # Liveness does not imply pool readiness. Give probes time to discover both nodes.
    $timer = [Diagnostics.Stopwatch]::StartNew()
    while ($nodes.Count -lt 2 -and $timer.Elapsed.TotalSeconds -lt 10) {
        $result = Read-Response "$base/api/demo/42"
        if ($result.status -ne 200) { throw 'Proxy smoke returned non-200' }
        $body = $result.body | ConvertFrom-Json
        if ($body.path -ne '/42' -or $body.service -notin @('node-a', 'node-b')) { throw 'Wrong upstream response' }
        $nodes[$body.service] = $true
        if ($nodes.Count -lt 2) { Start-Sleep -Milliseconds 100 }
    }
    if ($nodes.Count -ne 2) { throw 'Both pool nodes were not observed' }
    $metrics = Read-Response "$base/_gateflow/metrics"
    if ($metrics.status -ne 200 -or $metrics.body -notmatch 'gateflow_requests_total') { throw 'Metrics unavailable' }
    $dashboard = Read-Response "$base/_gateflow/dashboard"
    if ($dashboard.status -ne 200 -or $dashboard.body -notmatch 'GateFlow') { throw 'Dashboard unavailable' }
    if ((Read-Response "$base/nope").status -ne 404) { throw 'Unmatched route did not return 404' }
    foreach ($child in $processes) {
        if ($child.HasExited) { throw 'Unexpected child exit' }
    }
    Write-Host 'PASS: checksum, extracted binaries, liveness, both pool nodes, path stripping, metrics, dashboard, 404'
}
catch {
    Get-ChildItem -LiteralPath $temp -Filter '*.stderr' | ForEach-Object {
        Write-Host "--- $($_.Name) ---"
        Get-Content -LiteralPath $_.FullName -Tail 20
    }
    throw
}
finally {
    foreach ($listener in $listeners) { $listener.Stop() }
    if ($null -ne $client) { $client.Dispose() }
    elseif ($null -ne $handler) { $handler.Dispose() }
    # Forced cleanup is limited to processes created here; graceful shutdown has separate Go tests.
    for ($i = $processes.Count - 1; $i -ge 0; $i--) {
        $child = $processes[$i]
        if (-not $child.HasExited) {
            $child.Kill()
            if (-not $child.WaitForExit(5000)) { throw 'Smoke process did not exit' }
        }
        $child.Dispose()
    }
    Remove-Item -LiteralPath $temp -Recurse -Force
}
