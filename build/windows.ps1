# Builds FrankenJHP for Windows and packs a release zip.
#
#   pwsh build/windows.ps1                     # dist\frankenjhp-<v>-windows-amd64.zip
#   pwsh build/windows.ps1 -Arch amd64,arm64
#   pwsh build/windows.ps1 -NoPackage
#   pwsh build/windows.ps1 -NoEmbed              # plain Go build, fpm only
#
# The cgo bridge is compiled in by default: libjhp.dll is LoadLibrary()ed inside
# the Caddy process, so frankenjhp.exe carries the in-process engine and the
# server still supervises jhp-fpm as a fallback. -NoEmbed is for machines with
# no C/C++ toolchain (mingw-w64 or MSVC); such a binary reports
# "embed support: no" from `frankenjhp version`.
#
# The zip holds the server binary, docs and — when built with the bridge — the
# libjhp.dll / jhp-embed.cjs found next to this tree. The JHP runtime itself
# (jhp8ts.dll, jhp-runtime.cjs) ships in the JHP release and is picked up from
# the app root at run time.

[CmdletBinding()]
param(
    [string[]]$Arch = @("amd64"),
    [switch]$NoPackage,
    # Kept for old invocations: the bridge is now on by default, so this is a
    # no-op and -NoEmbed is the way to turn it off.
    [switch]$Embed,
    [switch]$NoEmbed
)

$withEmbed = -not $NoEmbed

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
    if ($withEmbed) {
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
    if ($withEmbed) {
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
