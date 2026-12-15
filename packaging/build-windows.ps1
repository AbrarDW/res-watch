# Build the Windows release files into dist\: an installer and a .zip for x64 and ARM64.
#   packaging\build-windows.ps1 0.2.0       needs: go, Inno Setup 6 (https://jrsoftware.org/isdl.php)
param([Parameter(Mandatory = $true)][string]$Version)
$ErrorActionPreference = "Stop"
Set-Location -Path (Split-Path -Parent $PSScriptRoot)

$iscc = (Get-Command iscc -ErrorAction SilentlyContinue).Source
if (-not $iscc) {
    $iscc = @("${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe", "$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe") |
        Where-Object { Test-Path $_ } | Select-Object -First 1
}
if (-not $iscc) { throw "Inno Setup 6 (ISCC.exe) not found" }

New-Item -ItemType Directory -Force dist | Out-Null
$notices = Join-Path $PWD "dist\THIRD_PARTY_NOTICES.txt"
go run ./packaging/notices $notices
if ($LASTEXITCODE -ne 0) { throw "writing the third-party notices failed" }
$saved = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
try {
    foreach ($target in @(@("amd64", "x64"), @("arm64", "arm64"))) {
        $goarch, $arch = $target
        $dir = Join-Path $PWD "dist\build-$arch"
        New-Item -ItemType Directory -Force $dir | Out-Null
        $env:GOOS = "windows"; $env:GOARCH = $goarch; $env:CGO_ENABLED = "0"
        go build -trimpath -ldflags "-s -w -X github.com/AbrarDW/res-watch.Version=$Version" -o "$dir\reswatch.exe" ./cmd/reswatch
        if ($LASTEXITCODE -ne 0) { throw "go build failed for $arch" }
        Compress-Archive -Force -Path "$dir\reswatch.exe", "LICENSE", $notices -DestinationPath "dist\reswatch_${Version}_windows_$arch.zip"
        & $iscc /Qp "/DAppVersion=$Version" "/DArch=$arch" "/DSourceExe=$dir\reswatch.exe" "/DLicense=$PWD\LICENSE" "/DNotices=$notices" "/O$PWD\dist" packaging\windows\reswatch.iss
        if ($LASTEXITCODE -ne 0) { throw "Inno Setup failed for $arch" }
        Remove-Item -Recurse -Force $dir
    }
    Remove-Item $notices   # everything left in dist\ is published
} finally {
    $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $saved
}
Get-ChildItem dist | Format-Table Name, Length
