<#
.SYNOPSIS
  Installs Game Server Agent as a Windows service.

.DESCRIPTION
  Double-click install.cmd, or run from PowerShell:
    .\install.ps1                  asks what this machine is for
    .\install.ps1 -Role agent      game server machine (game servers + web panel)
    .\install.ps1 -Role relay      VPS relay
    .\install.ps1 -Role panel      web panel only
  Options:
    -Listen 0.0.0.0:8650   listen on all addresses so other computers can open the panel
    -AllowLan              also let computers on your local network reach game servers
    -Uninstall             remove the services and the program, keep the data
  Running it again updates gsagent and keeps all settings and servers.
#>
param(
  [ValidateSet('agent', 'panel', 'relay')][string]$Role,
  [string]$Listen,
  [switch]$AllowLan,
  [switch]$Uninstall,
  [switch]$NoPause
)
$ErrorActionPreference = 'Stop'

function Pause-IfNeeded { if (-not $NoPause) { Write-Host ''; Read-Host 'Press Enter to close' | Out-Null } }

# Elevate: services and Program Files need administrator rights.
$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
  $argList = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', "`"$PSCommandPath`"")
  if ($Role) { $argList += @('-Role', $Role) }
  if ($Listen) { $argList += @('-Listen', $Listen) }
  if ($AllowLan) { $argList += '-AllowLan' }
  if ($Uninstall) { $argList += '-Uninstall' }
  if ($NoPause) { $argList += '-NoPause' }
  Write-Host 'Administrator rights are needed; Windows will ask for permission.'
  Start-Process -FilePath 'powershell.exe' -Verb RunAs -ArgumentList $argList
  exit
}

$InstallDir = Join-Path $env:ProgramFiles 'GameServerAgent'
$Exe = Join-Path $InstallDir 'gsagent.exe'
$Services = @('gsagent', 'gsagent-panel', 'gsagent-relay')
$RulePrefix = 'Game Server Agent'

function Remove-FromPath {
  $p = [Environment]::GetEnvironmentVariable('Path', 'Machine')
  $parts = $p -split ';' | Where-Object { $_ -and ($_.TrimEnd('\') -ne $InstallDir) }
  [Environment]::SetEnvironmentVariable('Path', ($parts -join ';'), 'Machine')
}

try {
  if ($Uninstall) {
    if (Test-Path $Exe) { & $Exe service uninstall --all }
    Get-NetFirewallRule -DisplayName "$RulePrefix*" -ErrorAction SilentlyContinue | Remove-NetFirewallRule
    Remove-FromPath
    Remove-Item -Recurse -Force $InstallDir -ErrorAction SilentlyContinue
    Write-Host "Game Server Agent removed. Your data is still in $env:ProgramData\GameServerAgent; delete that folder to remove servers and saves."
    Pause-IfNeeded
    exit 0
  }

  $src = Join-Path $PSScriptRoot 'gsagent.exe'
  if (-not (Test-Path $src)) { throw "gsagent.exe was not found next to this script. Unpack the whole zip file first." }

  if (-not $Role) {
    Write-Host 'What is this machine for?'
    Write-Host '  1) Game server machine: runs game servers and the web panel (most people)'
    Write-Host '  2) VPS relay: a small cloud server that forwards players to your home machine'
    Write-Host '  3) Web panel only: manages game server machines elsewhere'
    $answer = Read-Host 'Choose 1, 2 or 3 [1]'
    switch ($answer) {
      { $_ -eq '' -or $_ -eq '1' } { $Role = 'agent' }
      '2' { $Role = 'relay' }
      '3' { $Role = 'panel' }
      default { throw 'Please answer 1, 2 or 3.' }
    }
  }

  # Stop running services so the program file can be replaced.
  $wasRunning = @()
  foreach ($s in $Services) {
    $svc = Get-Service -Name $s -ErrorAction SilentlyContinue
    if ($svc -and $svc.Status -ne 'Stopped') {
      Write-Host "Stopping $s (game servers are stopped cleanly first)..."
      $wasRunning += $s
      Stop-Service -Name $s -Force
      $svc.WaitForStatus('Stopped', [TimeSpan]::FromMinutes(3))
    }
  }

  Write-Host "Installing to $InstallDir..."
  New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
  Copy-Item -Force $src $Exe
  Unblock-File -Path $Exe -ErrorAction SilentlyContinue
  foreach ($item in @('README.md', 'LICENSE', 'install.ps1', 'install.cmd')) {
    $f = Join-Path $PSScriptRoot $item
    if (Test-Path $f) { Copy-Item -Force $f $InstallDir }
  }
  $docs = Join-Path $PSScriptRoot 'docs'
  if (Test-Path $docs) { Copy-Item -Recurse -Force $docs $InstallDir }

  $machinePath = [Environment]::GetEnvironmentVariable('Path', 'Machine')
  if (($machinePath -split ';' | ForEach-Object { $_.TrimEnd('\') }) -notcontains $InstallDir) {
    [Environment]::SetEnvironmentVariable('Path', "$machinePath;$InstallDir", 'Machine')
    Write-Host 'Added gsagent to the PATH (new terminals can run "gsagent").'
  }

  $svcArgs = @('service', 'install', '--role', $Role)
  if ($Listen) { $svcArgs += @('--listen', $Listen) }
  & $Exe @svcArgs
  if ($LASTEXITCODE -ne 0) { throw "gsagent service install failed (exit code $LASTEXITCODE)" }

  # Start the other roles that were running before the update.
  $own = @{ agent = 'gsagent'; panel = 'gsagent-panel'; relay = 'gsagent-relay' }[$Role]
  foreach ($s in $wasRunning) { if ($s -ne $own) { Start-Service -Name $s } }

  # Firewall. Game servers are separate programs (java.exe, openttd.exe, ...)
  # on ports the agent picks, so allow inbound game ports from private
  # networks only: Tailscale and NetBird use 100.64.0.0/10. The VPS relay
  # needs no rule at home because the agent dials out to it.
  Get-NetFirewallRule -DisplayName "$RulePrefix*" -ErrorAction SilentlyContinue | Remove-NetFirewallRule
  $remote = @('100.64.0.0/10')
  if ($AllowLan) { $remote += 'LocalSubnet' }
  if ($Role -eq 'agent') {
    foreach ($proto in @('TCP', 'UDP')) {
      New-NetFirewallRule -DisplayName "$RulePrefix - game servers over Tailscale/NetBird ($proto)" -Direction Inbound -Action Allow `
        -Protocol $proto -LocalPort '1024-65535' -RemoteAddress $remote -Profile Any | Out-Null
    }
    $who = if ($AllowLan) { 'Tailscale/NetBird peers and your local network' } else { 'Tailscale/NetBird peers' }
    Write-Host "Firewall: game ports are open to $who."
  }
  elseif ($Role -eq 'relay') {
    New-NetFirewallRule -DisplayName "$RulePrefix - relay" -Direction Inbound -Action Allow -Program $Exe -Profile Any | Out-Null
    Write-Host 'Firewall: the relay may accept connections from the internet (tunnel port 7835 and forwarded game ports).'
  }
  elseif ($Listen -and -not $Listen.StartsWith('127.0.0.1')) {
    New-NetFirewallRule -DisplayName "$RulePrefix - panel" -Direction Inbound -Action Allow -Program $Exe `
      -RemoteAddress @('100.64.0.0/10', 'LocalSubnet') -Profile Any | Out-Null
  }

  Write-Host ''
  Write-Host 'Done. The service starts automatically with Windows.'
  if ($Role -ne 'relay') {
    $port = if ($Role -eq 'agent') { 8650 } else { 8660 }
    if ($Listen) { $port = ($Listen -split ':')[-1] }
    $url = "http://127.0.0.1:$port/"
    Write-Host "Opening the web panel at $url"
    Start-Sleep -Seconds 2
    if (-not $NoPause) { Start-Process $url }
  }
  Write-Host 'Next steps: docs\INSTALL.md (also in the install folder).'
}
catch {
  Write-Host ''
  Write-Host "Install failed: $_" -ForegroundColor Red
  Pause-IfNeeded
  exit 1
}
Pause-IfNeeded
