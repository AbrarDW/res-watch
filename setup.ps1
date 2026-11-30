# res-watch installer for Windows (PowerShell).
#   powershell -ExecutionPolicy Bypass -File setup.ps1
#   powershell -ExecutionPolicy Bypass -File setup.ps1 --where local --os windows --start autostart --yes
# Builds bin\reswatch.exe with Go, then runs `bin\reswatch.exe setup <args>`.
#
# Output: in an interactive console you get a progress bar (Write-Progress).
# With --yes / -y, redirected output, or CI set, output is plain text.
$ErrorActionPreference = "Stop"
Set-Location -Path $PSScriptRoot

$Total = 5
$Fancy = [Environment]::UserInteractive -and -not [Console]::IsOutputRedirected -and -not $env:CI
foreach ($a in $args) { if ($a -eq "--yes" -or $a -eq "-y") { $Fancy = $false } }
if (-not $Fancy) { $ProgressPreference = "SilentlyContinue" }

function Step([int]$n, [string]$text) {
    Write-Host ("[{0}/{1}] {2}" -f $n, $Total, $text)
    if ($Fancy) {
        Write-Progress -Activity "res-watch setup" -Status ("[{0}/{1}] {2}" -f $n, $Total, $text) -PercentComplete ([int](($n - 1) * 100 / $Total))
    }
}
function Info([string]$text) { Write-Host "      $text" }
function Check([string]$what) { if ($LASTEXITCODE -ne 0) { Write-Progress -Activity "res-watch setup" -Completed; Write-Error "$what failed (exit $LASTEXITCODE)"; exit 1 } }

# -------------------------------------------------------------------- 1. go
Step 1 "Checking Go"
$go = if ($env:GO) { $env:GO } else { "go" }
if (-not (Get-Command $go -ErrorAction SilentlyContinue)) {
    Write-Error "Go is required to build res-watch (https://go.dev/dl/, or set GO to the path of go.exe)"; exit 1
}
$need = (Select-String -Path go.mod -Pattern '^go (\S+)').Matches[0].Groups[1].Value
Info ("found " + (& $go version) + "; go.mod needs $need or newer (older Go downloads it automatically)")

# --------------------------------------------------------------- 2. modules
Step 2 "Downloading Go modules"
Info "go mod download"
& $go mod download; Check "downloading Go modules"

# ----------------------------------------------------------------- 3. build
Step 3 "Building res-watch (bin\reswatch.exe)"
Info "go build"
$env:CGO_ENABLED = "0"
& $go build -trimpath -o bin\reswatch.exe .\cmd\reswatch; Check "building res-watch"

# ------------------------------------------------------------------- 4. gpu
Step 4 "GPU support"
if (Get-Command nvidia-smi -ErrorAction SilentlyContinue) {
    Info "NVIDIA GPU detected: res-watch loads the driver's NVML library at start-up, nothing to install"
} else {
    Info "no nvidia-smi found; the GPU tab will say metrics are unavailable"
}

# ---------------------------------------------------------------- 5. wizard
Step 5 "Running the setup wizard"
if ($Fancy) { Write-Progress -Activity "res-watch setup" -Completed }   # don't cover the wizard's prompts
& .\bin\reswatch.exe setup @args
exit $LASTEXITCODE
