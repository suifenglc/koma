# build-linux.ps1 — cross-build Koma for Linux from Windows.
#
# Requirements: Go 1.27+ (see go.mod). The Go toolchain ships with everything
# MyGo needs, so no cgo, gcc or Linux headers are required.
#
# Usage:
#   .\build-linux.ps1                 # build linux/amd64 into build/linux-amd64
#   .\build-linux.ps1 -Arch arm64     # build linux/arm64
#   .\build-linux.ps1 -SkipTests     # skip the go test gate
#   .\build-linux.ps1 -SkipDeps      # skip go mod download
#
# Artifacts (Fedora 44 & compatible RPM distros):
#   build/linux-amd64/koma-<version>-linux-amd64.tar.gz      (portable archive, with install.sh)
#   build/linux-amd64/koma-<version>-1.x86_64.rpm            (RPM package)
#
param(
    [ValidateSet("amd64", "arm64")]
    [string]$Arch = "amd64",
    [switch]$SkipTests,
    [switch]$SkipDeps
)

$ErrorActionPreference = "Stop"
$go = "go"
if (-not (Get-Command $go -ErrorAction SilentlyContinue)) {
    $candidates = @("C:\Program Files\Go\bin\go.exe", "$env:USERPROFILE\go\bin\go.exe")
    $go = ($candidates | Where-Object { Test-Path $_ } | Select-Object -First 1)
    if (-not $go) { Write-Error "Go toolchain not found. Install Go 1.27+ and retry." }
}

Push-Location $PSScriptRoot
try {
    $env:CGO_ENABLED = "0"

    Write-Host "== Koma Linux cross-build ($Arch) ==" -ForegroundColor Cyan

    if (-not $SkipDeps) {
        Write-Host "-- go mod download" -ForegroundColor DarkGray
        & $go mod download
        if ($LASTEXITCODE -ne 0) { throw "go mod download failed" }
    }

    if (-not $SkipTests) {
        # Cross-compiled tests cannot execute on the host, so only their
        # compilation is verified here; run the suite on a Linux runner for
        # full coverage (see .github/workflows/ci.yml).
        Write-Host "-- compile linux/$Arch sources (no execution on this host)" -ForegroundColor DarkGray
        $env:GOOS = "linux"
        $env:GOARCH = $Arch
        & $go build ./...
        $rc = $LASTEXITCODE
        if ($rc -eq 0) { & $go vet ./... 2>$null | Out-Null; $rc = $LASTEXITCODE }
        $env:GOOS = ""
        $env:GOARCH = ""
        if ($rc -ne 0) { throw "linux/$Arch build or vet failed" }
    }

    Write-Host "-- go tool mygo build -platform linux/$Arch" -ForegroundColor DarkGray
    # mygo writes its progress log to stderr; capture it instead of letting
    # $ErrorActionPreference treat those lines as terminating errors.
    $prev = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    $log = & $go tool mygo build -platform "linux/$Arch" 2>&1
    $ErrorActionPreference = $prev
    # mygo logs its progress to stderr, which PowerShell surfaces as
    # RemoteException records; show only the message text.
    $log | ForEach-Object {
        if ($_.PSObject.Properties.Name -contains 'Message') {
            $m = [string]$_.Message
        } else {
            $m = [string]$_
        }
        $m = $m -replace '^System\.Management\.Automation\.RemoteException\r?\n?', ''
        if ($m.Trim()) { Write-Host "  $m" }
    }
    if ($LASTEXITCODE -ne 0) { throw "mygo build failed" }

    Write-Host ""
    Write-Host "Artifacts:" -ForegroundColor Green
    Get-ChildItem "build/linux-$Arch" -File |
        Select-Object Name, @{n = "Size"; e = { "{0:N1} KB" -f ($_.Length / 1KB) } } |
        Format-Table -AutoSize
}
finally {
    Pop-Location
}