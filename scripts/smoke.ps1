# Windows smoke test for FrankenJHP.
#
#   pwsh scripts/smoke.ps1
#
# Starts frankenjhp.exe on a spare port with the fake FastCGI responder and
# asserts the HTTP surface (template dispatch, static files, front controller,
# POST, path traversal). Pass -JhpFpm "C:\jhp\jhp-fpm.exe" to use a real JHP.

[CmdletBinding()]
param(
    [int]$Port = 30081,
    [string]$JhpFpm = ""
)

$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

$bin = "build\bin\windows-amd64"
if (-not (Test-Path (Join-Path $bin "frankenjhp.exe"))) {
    Write-Host "==> building"
    New-Item -ItemType Directory -Force -Path $bin | Out-Null
    go build -o (Join-Path $bin "frankenjhp.exe") ./cmd/frankenjhp
    if ($LASTEXITCODE -ne 0) { throw "go build frankenjhp failed" }
}
if (-not (Test-Path (Join-Path $bin "fakefpm.exe"))) {
    go build -o (Join-Path $bin "fakefpm.exe") ./cmd/fakefpm
    if ($LASTEXITCODE -ne 0) { throw "go build fakefpm failed" }
}

$backend = if ($JhpFpm) { $JhpFpm } else { (Resolve-Path (Join-Path $bin "fakefpm.exe")).Path }
$root = (Resolve-Path "examples\public").Path
$work = Join-Path ([System.IO.Path]::GetTempPath()) ("fjhp-smoke-" + [System.Guid]::NewGuid())
New-Item -ItemType Directory -Force -Path $work | Out-Null
$caddyfile = Join-Path $work "Caddyfile"
$log = Join-Path $work "server.log"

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

Write-Host "==> starting frankenjhp.exe on :$Port (backend: $backend)"
$server = Start-Process -FilePath (Join-Path $bin "frankenjhp.exe") `
    -ArgumentList @("run", "--config", $caddyfile, "--adapter", "caddyfile") `
    -RedirectStandardOutput $log -RedirectStandardError "$log.err" -PassThru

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
    Get-Content $log, "$log.err" -ErrorAction SilentlyContinue | Select-Object -Last 40
    Stop-Process -Id $server.Id -Force -ErrorAction SilentlyContinue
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

if ($JhpFpm) {
    Check "template renders" 200 "$base/?name=win" "Hello, win!"
    Check "extension stripped" 200 "$base/about" "About"
} else {
    Check "template via runtime" 200 "$base/" "fake-fpm /index.jhp"
    Check "extension stripped" 200 "$base/about" "fake-fpm /about.jhp"
}
Check "static asset" 200 "$base/app.css"
Check "nested asset" 200 "$base/assets/app.js"
Check "front controller" 200 "$base/deep/link"

try {
    $post = Invoke-WebRequest -Uri "$base/" -Method Post -Body @{ a = 1 } -UseBasicParsing -TimeoutSec 10
    if ([int]$post.StatusCode -eq 200) { Write-Host "ok   POST (200)" } else { Write-Host "FAIL POST: $($post.StatusCode)"; $fail = 1 }
} catch {
    Write-Host "FAIL POST: $($_.Exception.Message)"
    $fail = 1
}

# Path traversal: send the raw request over a socket so .NET does not
# normalise the dots away, and match win.ini's section header literally.
# (`-like "*[fonts]*"` was wrong twice: [] is a wildcard set in PowerShell, and
# Invoke-WebRequest collapses "../" before the request leaves the client.)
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

Stop-Process -Id $server.Id -Force -ErrorAction SilentlyContinue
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

if ($JhpFpm) {
    Check "template renders" 200 "$base/?name=win" "Hello, win!"
    Check "extension stripped" 200 "$base/about" "About"
} else {
    Check "template via runtime" 200 "$base/" "fake-fpm /index.jhp"
    Check "extension stripped" 200 "$base/about" "fake-fpm /about.jhp"
}
Check "static asset" 200 "$base/app.css"
Check "nested asset" 200 "$base/assets/app.js"
Check "front controller" 200 "$base/deep/link"

try {
    $post = Invoke-WebRequest -Uri "$base/" -Method Post -Body @{ a = 1 } -UseBasicParsing -TimeoutSec 10
    if ([int]$post.StatusCode -eq 200) { Write-Host "ok   POST (200)" } else { Write-Host "FAIL POST: $($post.StatusCode)"; $fail = 1 }
} catch {
    Write-Host "FAIL POST: $($_.Exception.Message)"
    $fail = 1
}

# Path traversal: the response must not be /etc/passwd (or anything outside root).
try {
    $trav = Invoke-WebRequest -Uri "$base/../../../../Windows/win.ini" -UseBasicParsing -TimeoutSec 10
    if ($trav.Content -like "*[fonts]*") {
        Write-Host "FAIL traversal: served win.ini"
        $fail = 1
    } else {
        Write-Host "ok   traversal blocked ($($trav.StatusCode))"
    }
} catch {
    Write-Host "ok   traversal blocked ($($_.Exception.Message))"
}

Stop-Process -Id $server.Id -Force -ErrorAction SilentlyContinue
Remove-Item $work -Recurse -Force -ErrorAction SilentlyContinue

if ($fail -ne 0) {
    Write-Host "smoke test: FAILED"
    exit 1
}
Write-Host "smoke test: ok"
