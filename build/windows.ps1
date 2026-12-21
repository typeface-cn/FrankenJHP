# Builds FrankenJHP for Windows and packs a release zip.
#
#   pwsh build/windows.ps1                     # dist\frankenjhp-<v>-windows-amd64.zip
#   pwsh build/windows.ps1 -Arch amd64,arm64
#   pwsh build/windows.ps1 -NoPackage
#   pwsh build/windows.ps1 -Embed               # cgo build that dlopen()s libjhp.dll
#
# The zip is just the server binary plus docs: the JHP runtime it supervises
# ships separately (jhp-fpm.exe + jhp8ts.dll + jhp-runtime.cjs), so the same
# frankenjhp.exe works with any JHP build.

[CmdletBinding()]
param(
    [string[]]$Arch = @("amd64"),
    [switch]$NoPackage,
    # Embeds the JHP engine: needs a C/C++ toolchain (mingw-w64 or MSVC) because
    # the cgo bridge is compiled in. libjhp.dll must sit next to frankenjhp.exe.
    [switch]$Embed
)

$ErrorActionPreference = "Stop"
Set-Location (Join-Path $PSScriptRoot "..")

$version = (Select-String -Path "module.go" -Pattern '^\s*Version\s*=\s*"(.*)"').Matches[0].Groups[1].Value
if (-not $version) { $version = "0.0.0" }
$commit = if ($env:GITHUB_SHA) { $env:GITHUB_SHA.Substring(0, 7) } else { "unknown" }

Write-Host "==> frankenjhp $version ($commit)"

foreach ($a in $Arch) {
    $out = Join-Path "build\bin" "windows-$a"
    New-Item -ItemType Directory -Force -Path $out | Out-Null
    Write-Host "--- windows/$a"

    $env:GOOS = "windows"
    $env:GOARCH = $a
    if ($Embed) {
        $env:CGO_ENABLED = "1"
        $env:CC = if ($env:CC) { $env:CC } else { "gcc" }
        $env:CXX = if ($env:CXX) { $env:CXX } else { "g++" }
        go build -tags jhp_embed -trimpath -ldflags "-s -w" -o (Join-Path $out "frankenjhp.exe") ./cmd/frankenjhp
    } else {
        $env:CGO_ENABLED = "0"
        go build -trimpath -ldflags "-s -w" -o (Join-Path $out "frankenjhp.exe") ./cmd/frankenjhp
    }
    if ($LASTEXITCODE -ne 0) { throw "go build failed for windows/$a" }

    if ($NoPackage) { continue }

    $name = "frankenjhp-$version-windows-$a"
    $stage = Join-Path ([System.IO.Path]::GetTempPath()) ([System.Guid]::NewGuid().ToString())
    $dir = Join-Path $stage $name
    New-Item -ItemType Directory -Force -Path $dir | Out-Null

    Copy-Item (Join-Path $out "frankenjhp.exe") $dir
    Copy-Item "README.md" $dir
    if ($Embed) {
        foreach ($lib in @("libjhp.dll", "..\jhp\dist\win64\libjhp.dll")) {
            if (Test-Path $lib) { Copy-Item $lib $dir; break }
        }
        foreach ($bundle in @("jhp-embed.cjs", "..\jhp\dist\win64\jhp-embed.cjs")) {
            if (Test-Path $bundle) { Copy-Item $bundle $dir; break }
        }
    }
    New-Item -ItemType Directory -Force -Path (Join-Path $dir "examples") | Out-Null
    Copy-Item "examples\Caddyfile" (Join-Path $dir "examples")
    Copy-Item "examples\public" (Join-Path $dir "examples\public") -Recurse

    New-Item -ItemType Directory -Force -Path "dist" | Out-Null
    $zip = "dist\$name.zip"
    if (Test-Path $zip) { Remove-Item $zip -Force }
    Compress-Archive -Path $dir -DestinationPath $zip
    Remove-Item $stage -Recurse -Force
    Write-Host "    $zip"
}

Write-Host "==> done"
