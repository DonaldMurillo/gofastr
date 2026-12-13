param(
    [string[]]$Stacks = @("gofastr", "htmx", "nextjs"),
    [int]$Concurrency = 16,
    [string]$Duration = "10s",
    [string]$Warmup = "2s",
    [int]$BrowserRuns = 5,
    [int]$Port = 18080,
    [string]$OutDir = "",
    [switch]$UseCache,
    [switch]$Force
)

$ErrorActionPreference = "Stop"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot = (Resolve-Path (Join-Path $ScriptDir "..\..")).Path
$Ts = (Get-Date).ToUniversalTime().ToString("yyyyMMddTHHmmssZ")
if (-not $OutDir) {
    $OutDir = Join-Path $ScriptDir "results\$Ts-docker"
} elseif (-not [System.IO.Path]::IsPathRooted($OutDir)) {
    $OutDir = [System.IO.Path]::GetFullPath((Join-Path (Get-Location).Path $OutDir))
}
if ((Test-Path -LiteralPath $OutDir) -and -not $Force) {
    $existing = @(Get-ChildItem -Force -LiteralPath $OutDir -ErrorAction Stop)
    if ($existing.Count -gt 0) {
        throw "Refusing to reuse non-empty output directory '$OutDir'. Pass a fresh -OutDir or -Force to overwrite."
    }
}
[System.IO.Directory]::CreateDirectory($OutDir) | Out-Null

# Build loadgen Docker image (runs in a separate sibling container on pulsebench-net
# so HTTP load traffic stays over native Linux container networking rather than
# Docker Desktop's host port-forward proxy, while the server remains isolated
# inside its own 1 vCPU / 1 GiB cgroup).
$env:DOCKER_BUILDKIT = "1"
$NetName = "pulsebench-net"
$ExistingNets = @(docker network ls --format "{{.Name}}")
if ($ExistingNets -notcontains $NetName) {
    docker network create $NetName | Out-Null
}
$LoadgenImg = "pulsebench-loadgen:latest"
docker build -f (Join-Path $ScriptDir "docker\Dockerfile.loadgen") -t $LoadgenImg $RepoRoot
if ($LASTEXITCODE -ne 0) { throw "loadgen docker build failed" }

# Install host browser harness dependencies if needed
$BrowserDir = Join-Path $ScriptDir "harness\browser"
if (-not (Test-Path (Join-Path $BrowserDir "node_modules"))) {
    Push-Location $BrowserDir
    try {
        npm install --no-audit --no-fund
        if ($LASTEXITCODE -ne 0) { throw "browser harness npm install failed" }
    } finally {
        Pop-Location
    }
}

$GitSha = (git -C $RepoRoot rev-parse --short HEAD 2>$null)
if (-not $GitSha) { $GitSha = "unknown" }
$DockerVer = (docker info --format "{{.ServerVersion}} ({{.OSType}}/{{.Architecture}})")
$EnvObj = @{
    timestamp    = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")
    runtime      = "docker ($DockerVer)"
    constraint   = "1 vCPU / 1 GiB RAM (no swap)"
    concurrency  = $Concurrency
    duration     = $Duration
    warmup       = $Warmup
    browser_runs = $BrowserRuns
    stacks       = @($Stacks)
    host         = "Windows/$([System.Environment]::OSVersion.Version)"
    git_sha      = $GitSha.Trim()
}
function Write-Utf8NoBom([string]$Path, [string]$Text) {
    $utf8NoBom = New-Object System.Text.UTF8Encoding $false
    $lf = $Text.Replace("`r`n", "`n")
    if (-not $lf.EndsWith("`n")) { $lf += "`n" }
    [System.IO.File]::WriteAllText($Path, $lf, $utf8NoBom)
}

Write-Utf8NoBom (Join-Path $OutDir "env.json") ($EnvObj | ConvertTo-Json -Depth 4)

foreach ($stack in $Stacks) {
    Write-Host ""
    Write-Host "============================================================"
    Write-Host "  Stack: $stack (Docker limit: 1 vCPU / 1 GiB RAM, no swap)"
    Write-Host "============================================================"

    $Img = "pulsebench-${stack}:latest"
    $CidName = "pulsebench-${stack}"
    docker rm -f $CidName 2>$null | Out-Null

    $Dockerfile = Join-Path $ScriptDir "docker\Dockerfile.$stack"
    $BuildArgs = @("build", "-f", $Dockerfile, "-t", $Img)
    if (-not $UseCache) { $BuildArgs += "--no-cache" }
    $BuildArgs += $RepoRoot

    $env:DOCKER_BUILDKIT = "1"
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    & docker @BuildArgs
    if ($LASTEXITCODE -ne 0) { throw "docker build failed for $stack" }
    $sw.Stop()
    $BuildMs = [int64]$sw.ElapsedMilliseconds

    switch ($stack) {
        "gofastr" {
            $ArtifactBytes = [int64]((docker run --rm --entrypoint sh $Img -c "stat -c %s /usr/local/bin/pulsebench-gofastr").Trim())
        }
        "htmx" {
            $ArtifactBytes = [int64]((docker run --rm --entrypoint sh $Img -c 'echo $(( $(stat -c %s /usr/local/bin/pulsebench-htmx) + $(stat -c %s /opt/pulsebench/htmx.min.js) ))').Trim())
        }
        "nextjs" {
            $ArtifactBytes = [int64]((docker run --rm --entrypoint sh $Img -c "du -sb /app | cut -f1").Trim())
        }
        default { throw "unknown stack: $stack" }
    }

    Write-Utf8NoBom (Join-Path $OutDir "$stack.build.json") (@{
        stack          = $stack
        build_ms       = $BuildMs
        artifact_bytes = $ArtifactBytes
    } | ConvertTo-Json)

    try {
        docker run -d --name $CidName `
            --network $NetName `
            --cpus=1 `
            --memory=1g `
            --memory-swap=1g `
            -p "127.0.0.1:${Port}:18080" `
            -e BENCH_STATS=1 `
            -e PORT=18080 `
            $Img | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "docker run failed for $stack" }

        docker run --rm --network $NetName `
            -v "${OutDir}:/results" `
            $LoadgenImg `
            -base "http://${CidName}:18080" `
            -stack $stack `
            -concurrency $Concurrency `
            -duration $Duration `
            -warmup $Warmup `
            -out "/results/${stack}.load.json"
        if ($LASTEXITCODE -ne 0) { throw "loadgen failed for $stack" }

        node (Join-Path $BrowserDir "browser.mjs") `
            --base "http://127.0.0.1:$Port" `
            --stack $stack `
            --runs $BrowserRuns `
            --out (Join-Path $OutDir "$stack.browser.json")
        if ($LASTEXITCODE -ne 0) { throw "browser harness failed for $stack" }
    } finally {
        docker rm -f $CidName 2>$null | Out-Null
    }
}

docker network rm $NetName 2>$null | Out-Null

$ReportPath = Join-Path $OutDir "REPORT.md"
node (Join-Path $BrowserDir "report.mjs") --dir $OutDir --out $ReportPath
if ($LASTEXITCODE -ne 0) { throw "report generation failed" }

Write-Host ""
Write-Host "Done. Report written to: $ReportPath"
