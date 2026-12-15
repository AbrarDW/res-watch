# Installs, runs, upgrades and uninstalls the Windows installer silently. Run by the release
# workflow on a clean runner; it changes the current user's PATH and autostart while it runs.
param([Parameter(Mandatory = $true)][string]$Installer, [Parameter(Mandatory = $true)][string]$Version)
$ErrorActionPreference = "Stop"

$dir = "$env:LOCALAPPDATA\Programs\res-watch"
$exe = "$dir\reswatch.exe"
$run = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
if (Test-Path $dir) { throw "res-watch is already installed in ${dir}; not testing over it" }

function Assert([bool]$ok, [string]$what) { if (-not $ok) { throw "FAILED: $what" }; "ok    $what" }
function UserPath { [Environment]::GetEnvironmentVariable("Path", "User") }
function Invoke-Setup([string]$file, [string[]]$more) {
    $p = Start-Process -FilePath $file -ArgumentList (@("/VERYSILENT", "/SUPPRESSMSGBOXES", "/NORESTART") + $more) -PassThru -Wait
    if ($p.ExitCode -ne 0) { throw "$file exited with $($p.ExitCode)" }
}
function Wait-Health {
    foreach ($i in 1..40) { try { Invoke-RestMethod http://127.0.0.1:8123/healthz | Out-Null; return $true } catch { Start-Sleep -Milliseconds 500 } }
    return $false
}
$before = UserPath
$setup = (Resolve-Path $Installer).Path

Invoke-Setup $setup @("/TASKS=autostart,addtopath")
Assert ((& $exe --version) -eq "res-watch $Version") "installed, reports version $Version"
Assert ((Test-Path "$dir\LICENSE.txt") -and (Test-Path "$dir\THIRD_PARTY_NOTICES.txt")) "licence files installed"
Assert ((UserPath).Split(";") -contains $dir) "install folder is on PATH"
$cmd = (Get-ItemProperty $run)."res-watch"
Assert ($cmd -like "*conhost.exe*--headless*$exe*") "autostart entry: $cmd"

# the way autostart runs it: no console window
Start-Process "$env:SystemRoot\System32\conhost.exe" -ArgumentList "--headless", "`"$exe`"", "--port", "8123"
Assert (Wait-Health) "server answers when started through conhost --headless"
Assert ((Invoke-RestMethod http://127.0.0.1:8123/api/processes).Count -gt 3) "API lists processes"

Invoke-Setup $setup @("/TASKS=")
Assert (-not (Get-Process reswatch -ErrorAction SilentlyContinue)) "upgrade stopped the running copy"
Assert (-not (Get-ItemProperty $run)."res-watch") "autostart removed when its task is unticked"
Assert ((UserPath).Split(";") -notcontains $dir) "PATH entry removed when its task is unticked"

Invoke-Setup $setup @("/TASKS=autostart,addtopath")
Start-Process $exe -ArgumentList "--port", "8123" -WindowStyle Hidden
Assert (Wait-Health) "server runs after the upgrade"
Invoke-Setup "$dir\unins000.exe" @()
foreach ($i in 1..20) { if (-not (Test-Path $exe)) { break }; Start-Sleep -Milliseconds 500 }
Assert (-not (Test-Path $exe)) "uninstall removed the program"
Assert (-not (Get-Process reswatch -ErrorAction SilentlyContinue)) "uninstall stopped the running copy"
Assert (-not (Get-ItemProperty $run)."res-watch") "uninstall removed autostart"
Assert ((UserPath).Split(";") -notcontains $dir) "uninstall removed the PATH entry"
"PATH unchanged otherwise: $((("$before").Trim(';')) -eq (("$(UserPath)").Trim(';')))"
