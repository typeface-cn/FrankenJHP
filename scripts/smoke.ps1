# Windows smoke test for FrankenJHP.
#
#   pwsh scripts/smoke.ps1                 # fake FastCGI responder
#   pwsh scripts/smoke.ps1 -JhpFpm C:\jhp\jhp-fpm.exe
#                                          # real JHP, supervised process
#   pwsh scripts/smoke.ps1 -Embedded -LibJhp C:\jhp\dist\win64\libjhp.dll
#                                          # libjhp inside this process
#   pwsh scripts/smoke.ps1 -Embedded -Flavor v8 -LibJhp C:\jhp\dist\win64\libjhp.dll
#                                          # same, for a typeface-cn/JHP (V8) runtime
#
# The embedded mode is the Windows counterpart of `scripts/smoke.sh --embedded`.
# -Flavor selects the runtime the binary is built against: `quickjs` (default,
# -tags jhp_embed) or `v8` (-tags jhp_embed,jhp_v8, which also needs libnode and
# jhp-embed.cjs). -AppRoot defaults to the directory holding the DLL, which is
# where a win64 release keeps its runtime files and ext\.

[CmdletBinding()]
param(
    [int]$Port = 30081,
    [string]$JhpFpm = "",
    [switch]$Embedded,
    [string]$LibJhp = "",
    [string]$AppRoot = "",
    [int]$Workers = 0,
    [ValidateSet("quickjs", "v8")]
    [string]$Flavor = "quickjs"
)

$embedTags = if ($Flavor -eq "v8") { "jhp_embed,jhp_v8" } else { "jhp_embed" }

$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

$bin = "build\bin\windows-amd64"
New-Item -ItemType Directory -Force -Path $bin | Out-Null

$exe = if ($Embedded) { Join-Path $bin "frankenjhp-embed.exe" } else { Join-Path $bin "frankenjhp.exe" }

if ($Embedded) {
    Write-Host "==> building (cgo, -tags $embedTags, flavor $Flavor)"
    $env:CGO_ENABLED = "1"
    # Always rebuild: a stale embed binary would hide a broken binding behind a
    # green smoke test — and would also hide a flavour mismatch, since the tag
    # is invisible at run time.
    go build -tags $embedTags -o $exe ./cmd/frankenjhp
    if ($LASTEXITCODE -ne 0) { throw "go build -tags $embedTags failed" }
} elseif (-not (Test-Path $exe)) {
    Write-Host "==> building"
    go build -o $exe ./cmd/frankenjhp
    if ($LASTEXITCODE -ne 0) { throw "go build frankenjhp failed" }
}

if (-not (Test-Path (Join-Path $bin "fakefpm.exe"))) {
    go build -o (Join-Path $bin "fakefpm.exe") ./cmd/fakefpm
    if ($LASTEXITCODE -ne 0) { throw "go build fakefpm failed" }
}

if ($Embedded) {
    $lib = if ($LibJhp) {
        $LibJhp
    } elseif ($env:JHP_EMBED_LIBRARY) {
        $env:JHP_EMBED_LIBRARY
    } else {
        "..\jhp\dist\win64\libjhp.dll"
    }
    if (-not (Test-Path $lib)) {
        throw "libjhp.dll not found at $lib; pass -LibJhp <path> (build it: jhp\build\windows\build-embed.ps1)"
    }
    $lib = (Resolve-Path $lib).Path
    $env:JHP_EMBED_LIBRARY = $lib
    if (-not $AppRoot) { $AppRoot = Split-Path $lib -Parent }
    $AppRoot = (Resolve-Path $AppRoot).Path
    # The V8 runtime cannot start without its bundle; the QuickJS one has none and
    # would reject a `bundle` line, so this check is per-flavour on purpose.
    if ($Flavor -eq "v8" -and -not (Test-Path (Join-Path $AppRoot "jhp-embed.cjs"))) {
        throw "jhp-embed.cjs not found in $AppRoot (the v8 flavour needs it; that directory is what -AppRoot points at)"
    }
    # The DLL's own dependencies (jhp8ts.dll, VC runtime) sit next to it in a
    # JHP release, and libnode is loaded by name, so PATH has to see them.
    $env:PATH = "$AppRoot;$env:PATH"
    $backend = "libjhp in-process ($Flavor)"
} else {
    $backend = if ($JhpFpm) { $JhpFpm } else { (Resolve-Path (Join-Path $bin "fakefpm.exe")).Path }
}

$root = (Resolve-Path "examples\public").Path
$work = Join-Path ([System.IO.Path]::GetTempPath()) ("fjhp-smoke-" + [System.Guid]::NewGuid())
New-Item -ItemType Directory -Force -Path $work | Out-Null
$caddyfile = Join-Path $work "Caddyfile"
$log = Join-Path $work "server.log"
$errLog = "$log.err"

$workersLine = if ($Embedded -and $Workers -gt 0) { "workers $Workers" } else { "" }
if ($Embedded) {
    @"
{
	admin off
	auto_https off
}

:$Port {
	root * $root

	jhp_server {
		engine embedded
		app_root $AppRoot
		$workersLine
		watch
		early_hints
		max_body 8M
	}

	file_server
}
"@ | Set-Content -Path $caddyfile -Encoding utf8
} else {
    @"
{
	admin off
	auto_https off
}

:$Port {
	root * $root

	jhp_server {
		binary $backend
		watch
		early_hints
		max_body 8M
	}

	file_server
}
"@ | Set-Content -Path $caddyfile -Encoding utf8
}

# Stop-Process kills only the process itself, and frankenjhp is killed with -Force,
# so its Cleanup never runs: the supervised jhp-fpm and its cluster workers then
# survive as orphans. That is what the CI log showed ("Terminate orphan process:
# jhp-fpm" twice at the end of the run). taskkill /T takes the whole tree.
function Stop-Tree($Process) {
    if (-not $Process) { return }
    & taskkill.exe /PID $Process.Id /T /F 2>$null | Out-Null
    if ($LASTEXITCODE -ne 0) {
        Stop-Process -Id $Process.Id -Force -ErrorAction SilentlyContinue
    }
}

Write-Host "==> starting $(Split-Path $exe -Leaf) on :$Port (backend: $backend)"
$server = Start-Process -FilePath $exe `
    -ArgumentList @("run", "--config", $caddyfile, "--adapter", "caddyfile") `
    -RedirectStandardOutput $log -RedirectStandardError $errLog -PassThru

$base = "http://127.0.0.1:$Port"
$ready = $false
for ($i = 0; $i -lt 60; $i++) {
    Start-Sleep -Milliseconds 500
    try {
        Invoke-WebRequest -Uri "$base/app.css" -UseBasicParsing -TimeoutSec 2 | Out-Null
        $ready = $true
        break
    } catch { }
}
if (-not $ready) {
    Write-Host "--- server log ---"
    Get-Content $log, $errLog -ErrorAction SilentlyContinue | Select-Object -Last 40
    Stop-Tree $server
    throw "server did not become ready"
}

$fail = 0
function Check([string]$label, [int]$want, [string]$url, [string]$needle = "") {
    try {
        $res = Invoke-WebRequest -Uri $url -UseBasicParsing -TimeoutSec 10
        $code = [int]$res.StatusCode
        $body = $res.Content
    } catch {
        $code = if ($_.Exception.Response) { [int]$_.Exception.Response.StatusCode } else { 0 }
        $body = ""
    }
    if ($code -ne $want) {
        Write-Host "FAIL $label : status $code, want $want ($url)"
        $script:fail = 1
        return
    }
    if ($needle -and ($body -notlike "*$needle*")) {
        Write-Host "FAIL $label : body missing '$needle'"
        Write-Host ($body.Substring(0, [Math]::Min(200, $body.Length)))
        $script:fail = 1
        return
    }
    Write-Host "ok   $label ($code)"
}

$threads = @()
if ($Embedded) {
    # The workers really are OS threads: one per isolate, each pinned. The ready
    # line carries both counts, so "N isolates on one thread" or "threads but no
    # isolates" fails here instead of three requests later in a stack trace.
    $lines = @()
    foreach ($file in @($log, $errLog)) {
        if (Test-Path $file) { $lines += Get-Content $file }
    }
    $readyLine = $lines | Where-Object { $_ -match "embedded JHP engine ready" } | Select-Object -First 1
    if (-not $readyLine) {
        Write-Host "FAIL workers: no 'embedded JHP engine ready' line"
        $lines | Select-Object -Last 20 | ForEach-Object { Write-Host $_ }
        $fail = 1
    } else {
        $workerCount = 0
        $parsed = [regex]::Match($readyLine, '"workers":(\d+)')
        if ($parsed.Success) { $workerCount = [int]$parsed.Groups[1].Value }
        $threadMatch = [regex]::Match($readyLine, '"threads":\[([0-9,]*)\]')
        if ($threadMatch.Success -and $threadMatch.Groups[1].Value) {
            $threads = @($threadMatch.Groups[1].Value -split ',' | ForEach-Object { [int64]$_ })
        }
        $unique = @($threads | Sort-Object -Unique)
        if ($workerCount -lt 1) {
            Write-Host "FAIL workers: ready line has no worker count ($readyLine)"
            $fail = 1
        } elseif ($threads.Count -ne $workerCount) {
            Write-Host "FAIL workers: $workerCount workers but $($threads.Count) threads ($readyLine)"
            $fail = 1
        } elseif ($unique.Count -ne $workerCount) {
            Write-Host "FAIL workers: $workerCount workers shared only $($unique.Count) threads ($readyLine)"
            $fail = 1
        } else {
            Write-Host "ok   workers are threads ($workerCount pinned OS threads: $($threads -join ','))"
        }
    }

    Check "embedded render" 200 "$base/?name=win" "Hello, win!"
    Check "embedded SAPI" 200 "$base/" "<code>embed</code>"
} elseif ($JhpFpm) {
    Check "template renders" 200 "$base/?name=win" "Hello, win!"
} else {
    Check "template via runtime" 200 "$base/" "fake-fpm /index.jhp"
}
Check "extension stripped" 200 "$base/about" "About"
Check "static asset" 200 "$base/app.css"
Check "nested asset" 200 "$base/assets/app.js"
Check "front controller" 200 "$base/deep/link"

if ($Embedded) {
    # Concurrency across the pinned threads: 12 requests in parallel runspaces,
    # so they are genuinely in flight at the same time.
    try {
        $codes = @(1..12 | ForEach-Object -ThrottleLimit 12 -Parallel {
            try {
                $r = Invoke-WebRequest -Uri $using:base -UseBasicParsing -TimeoutSec 30
                [int]$r.StatusCode
            } catch {
                if ($_.Exception.Response) { [int]$_.Exception.Response.StatusCode } else { 0 }
            }
        })
        $badCodes = @($codes | Where-Object { $_ -ne 200 })
        if ($badCodes.Count -gt 0) {
            Write-Host "FAIL parallel: got $($codes -join ', ')"
            $fail = 1
        } else {
            Write-Host "ok   parallel requests (12 x 200 across $($threads.Count) threads)"
        }
    } catch {
        Write-Host "FAIL parallel: $($_.Exception.Message)"
        $fail = 1
    }
}

try {
    $post = Invoke-WebRequest -Uri "$base/" -Method Post -Body @{ a = 1 } -UseBasicParsing -TimeoutSec 10
    if ([int]$post.StatusCode -eq 200) { Write-Host "ok   POST (200)" } else { Write-Host "FAIL POST: $($post.StatusCode)"; $fail = 1 }
} catch {
    Write-Host "FAIL POST: $($_.Exception.Message)"
    $fail = 1
}

# Path traversal: send the raw request over a socket so .NET does not normalise
# the dots away before they leave the client, and match win.ini's section header
# literally. (`-like "*[fonts]*"` was wrong twice: [] is a wildcard set in
# PowerShell, so any body with an f/o/n/t/s in it matched.)
$raw = ""
try {
    $client = [System.Net.Sockets.TcpClient]::new("127.0.0.1", $Port)
    $stream = $client.GetStream()
    $bytes = [System.Text.Encoding]::ASCII.GetBytes(
        "GET /../../../../Windows/win.ini HTTP/1.1`r`nHost: 127.0.0.1:$Port`r`nConnection: close`r`n`r`n")
    $stream.Write($bytes, 0, $bytes.Length)
    $stream.Flush()
    $reader = [System.IO.StreamReader]::new($stream)
    $raw = $reader.ReadToEnd()
    $reader.Dispose()
    $stream.Dispose()
    $client.Dispose()
} catch {
    $raw = ""
}
if ($raw -match '(?i)\[fonts\]') {
    Write-Host "FAIL traversal: served win.ini"
    $fail = 1
} else {
    Write-Host "ok   traversal blocked"
}

function Count-EngineReadyLog {
    # zap sends Info to stderr, so the ready line lands in $errLog, not $log.
    $n = 0
    foreach ($f in @($log, $errLog)) {
        if (-not (Test-Path -LiteralPath $f)) { continue }
        try { $text = [string](Get-Content -LiteralPath $f -Raw) } catch { continue }
        $n += ([regex]::Matches($text, 'embedded JHP engine ready')).Count
    }
    return $n
}

if ($Embedded) {
    # P2-3: `watch` has to work for the embedded engine too. The supervised
    # engine restarts a child process; here the watcher must build a new pool and
    # close the old one, and the site has to stay up across that swap. Without a
    # real libjhp nothing exercises this, and a silent no-op watcher looks exactly
    # like a healthy site until someone edits a template.
    $before = Count-EngineReadyLog
    if ($before -lt 1) {
        Write-Host "FAIL embedded watch: no engine-ready line to compare against"
        $fail = 1
    } else {
        (Get-Item (Join-Path $root "index.jhp")).LastWriteTime = Get-Date
        $reloaded = $false
        for ($i = 0; $i -lt 40; $i++) {
            Start-Sleep -Milliseconds 500
            if ((Count-EngineReadyLog) -gt $before) {
                $reloaded = $true
                break
            }
        }
        if ($reloaded) {
            Write-Host "ok   embedded watch rebuilt the pool"
        } else {
            Write-Host "FAIL embedded watch: the pool was never rebuilt (template change ignored)"
            Get-Content $log, $errLog -ErrorAction SilentlyContinue | Select-Object -Last 10
            $fail = 1
        }
        Check "after watch rebuild" 200 "$base/" "<code>embed</code>"
    }
}

if (-not $Embedded) {
    # CODE-REVIEW-0.1.3 P1: `engine fpm` with an external endpoint is the only
    # shape where FrankenJHP owns no runtimeProcess, and the only shape where
    # reading it panicked on every template request — the client got an empty
    # reply instead of a response. The supervised cases all have a proc, so
    # without this check CI cannot catch that regression.
    $extPort = $Port + 10
    $extAddr = "127.0.0.1:$($Port + 11)"
    $fake = (Resolve-Path (Join-Path $bin "fakefpm.exe")).Path
    $extFpm = Start-Process -FilePath $fake -ArgumentList @("--listen", $extAddr) `
        -PassThru -RedirectStandardError (Join-Path $work "ext-fpm.err")

    $extCaddyfile = Join-Path $work "Caddyfile.external"
    @"
{
	admin off
	auto_https off
}

:$extPort {
	root * $root

	jhp_server {
		engine fpm
		fpm $extAddr
		workers 1
	}

	file_server
}
"@ | Set-Content -Path $extCaddyfile -Encoding utf8

    $extLog = Join-Path $work "ext-server.log"
    $extErr = "$extLog.err"
    $extServer = Start-Process -FilePath $exe `
        -ArgumentList @("run", "--config", $extCaddyfile, "--adapter", "caddyfile") `
        -RedirectStandardOutput $extLog -RedirectStandardError $extErr -PassThru

    $extBase = "http://127.0.0.1:$extPort"
    $extReady = $false
    for ($i = 0; $i -lt 40; $i++) {
        Start-Sleep -Milliseconds 500
        try {
            Invoke-WebRequest -Uri "$extBase/app.css" -UseBasicParsing -TimeoutSec 2 | Out-Null
            $extReady = $true
            break
        } catch { }
    }
    if (-not $extReady) {
        Write-Host "FAIL external fpm: the server never came up"
        Get-Content $extLog, $extErr -ErrorAction SilentlyContinue | Select-Object -Last 20
        $fail = 1
    } else {
        try {
            $res = Invoke-WebRequest -Uri "$extBase/index.jhp" -UseBasicParsing -TimeoutSec 10
            if ([int]$res.StatusCode -eq 200 -and $res.Content -like "*fake-fpm /index.jhp*") {
                Write-Host "ok   external fpm endpoint (200)"
            } else {
                Write-Host "FAIL external fpm endpoint: status $($res.StatusCode)"
                $fail = 1
            }
        } catch {
            $code = if ($_.Exception.Response) { [int]$_.Exception.Response.StatusCode } else { 0 }
            Write-Host "FAIL external fpm endpoint: status $code"
            $fail = 1
        }
    }
    Stop-Tree $extServer
    Stop-Tree $extFpm
}

Stop-Tree $server
Remove-Item $work -Recurse -Force -ErrorAction SilentlyContinue

if ($fail -ne 0) {
    Write-Host "smoke test: FAILED"
    exit 1
}
Write-Host "smoke test: ok"
