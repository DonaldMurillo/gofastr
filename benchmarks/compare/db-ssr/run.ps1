param(
    [string[]]$Stacks = @("gofastr", "htmx", "nextjs", "astro"),
    [int]$Concurrency = 16,
    [string]$Duration = "8s",
    [string]$Warmup = "2s",
    [string]$OutDir = "",
    [switch]$Force
)

$ErrorActionPreference = "Stop"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$CompareDir = (Resolve-Path (Join-Path $ScriptDir "..")).Path
$RepoRoot = (Resolve-Path (Join-Path $CompareDir "..\..")).Path
$Ts = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHHmmssZ")
if (-not $OutDir) {
    $OutDir = Join-Path $ScriptDir "results\$Ts-docker-1vcpu-1gib"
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

$env:DOCKER_BUILDKIT = "1"
$NetName = "fieldnotes-dbssr-net"
if (@(docker network ls --format "{{.Name}}") -notcontains $NetName) {
    docker network create $NetName | Out-Null
}

$LoadgenImg = "pulsebench-loadgen:latest"
docker build -f (Join-Path $CompareDir "docker\Dockerfile.loadgen") -t $LoadgenImg $RepoRoot
if ($LASTEXITCODE -ne 0) { throw "loadgen docker build failed" }

$results = @{}
try {
    foreach ($st in $Stacks) {
        Write-Host ""
        Write-Host "============================================================"
        Write-Host "  DB-SSR Stack: $st (Docker: 1 vCPU / 1 GiB, no swap)"
        Write-Host "============================================================"
        $img = "fieldnotes-dbssr-${st}:latest"
        $df = Join-Path $ScriptDir "docker\Dockerfile.$st"
        docker build -f $df -t $img $RepoRoot
        if ($LASTEXITCODE -ne 0) { throw "docker build failed for $st" }

        $cname = "fn-dbssr-$st"
        docker rm -f $cname 2>$null | Out-Null
        docker run -d --name $cname --network $NetName --cpus=1 --memory=1g --memory-swap=1g -e PORT=18080 -e BENCH_STATS=1 $img | Out-Null
        try {
            $outFile = Join-Path $OutDir "$st.load.json"
            $json = & docker run --rm --network $NetName $LoadgenImg `
                -base "http://${cname}:18080" `
                -stack $st `
                -suite dbssr `
                -concurrency $Concurrency `
                -duration $Duration `
                -warmup $Warmup `
                -out /dev/stdout | Out-String
            # loadgen prints progress lines + JSON; extract JSON object cleanly
            $jsonStart = $json.IndexOf("{")
            if ($jsonStart -lt 0) { throw "missing JSON output for $st`n$json" }
            $prefix = $json.Substring(0, $jsonStart).Trim()
            if ($prefix) { Write-Host $prefix }
            $jsonBody = $json.Substring($jsonStart)
            [System.IO.File]::WriteAllText($outFile, $jsonBody, (New-Object System.Text.UTF8Encoding $false))
            $results[$st] = $jsonBody | ConvertFrom-Json
        } finally {
            docker rm -f $cname 2>$null | Out-Null
        }
    }
} finally {
    docker network rm $NetName 2>$null | Out-Null
}

$commit = (git -C $RepoRoot rev-parse --short HEAD 2>$null).Trim()
$dockerVer = (docker version --format "{{.Server.Version}} ({{.Server.Os}}/{{.Server.Arch}})" 2>$null).Trim()
$sb = New-Object System.Text.StringBuilder
[void]$sb.AppendLine("# FieldNotes DB + Markdown SSR Comparative Benchmark Report")
[void]$sb.AppendLine("")
[void]$sb.AppendLine("- **Timestamp:** $((Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ'))")
[void]$sb.AppendLine("- **Runtime constraint:** 1 vCPU / 1 GiB RAM (no swap)")
[void]$sb.AppendLine('- **Database:** SQLite WAL (`synchronous=NORMAL`, `busy_timeout=5000`, 500 articles + 1,500 comments, indexed)')
[void]$sb.AppendLine('- **Markdown rendering:** Live server-side Markdown-to-HTML on every `/articles/42` request (1.84 KiB / 1,881 UTF-8 bytes GFM doc with headings, fenced Go code, 5x4 table, blockquote, checklist)')
[void]$sb.AppendLine("- **Runner:** docker ($dockerVer)")
[void]$sb.AppendLine("- **Commit:** ``$commit``")
[void]$sb.AppendLine("")

$workloadNames = @("ssr_home", "ssr_catalog_db", "ssr_article_md", "db_comment_write")
foreach ($wn in $workloadNames) {
    [void]$sb.AppendLine("## Workload: ``$wn``")
    [void]$sb.AppendLine("")
    [void]$sb.AppendLine("| Stack | Req/s | p50 | p95 | p99 | Avg wire | CPU ms / 1k req | Alloc/req | Mallocs/req | Peak RSS | Errors |")
    [void]$sb.AppendLine("|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|")
    foreach ($st in $Stacks) {
        $rep = $results[$st]
        $w = $rep.workloads | Where-Object { $_.name -eq $wn } | Select-Object -First 1
        if (-not $w) { continue }
        $cpu = [math]::Round($w.cpu_user_ms_per_1k_req + $w.cpu_sys_ms_per_1k_req, 1)
        $wire = if ($w.avg_wire_bytes -ge 1024) { "{0:N1} KiB" -f ($w.avg_wire_bytes / 1024) } else { "{0:N0} B" -f $w.avg_wire_bytes }
        $alloc = if ($w.alloc_bytes_per_req -gt 0) { "{0:N1} KiB" -f ($w.alloc_bytes_per_req / 1024) } else { "—" }
        $mallocs = if ($w.mallocs_per_req -gt 0) { "{0:N0}" -f $w.mallocs_per_req } else { "—" }
        $rss = "{0:N2} MiB" -f ($w.end_hwm_bytes / (1024 * 1024))
        [void]$sb.AppendLine("| **$st** | $([math]::Round($w.rps, 1)) | $([math]::Round($w.p50_ms, 2)) ms | $([math]::Round($w.p95_ms, 2)) ms | $([math]::Round($w.p99_ms, 2)) ms | $wire | $cpu ms | $alloc | $mallocs | $rss | $($w.errors) |")
    }
    [void]$sb.AppendLine("")
}

$reportPath = Join-Path $OutDir "REPORT.md"
[System.IO.File]::WriteAllText($reportPath, $sb.ToString(), (New-Object System.Text.UTF8Encoding $false))
Write-Host ""
Write-Host "Wrote $reportPath"
