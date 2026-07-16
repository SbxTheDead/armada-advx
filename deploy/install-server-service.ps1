# Installs armada-server as a Windows service that autostarts on boot, with
# durable state so the fleet survives a reboot.
#
# Run in an elevated (Administrator) PowerShell:
#   .\deploy\install-server-service.ps1 -OperatorToken 'change-me'
#
# It registers a Scheduled Task running as SYSTEM at startup. State is persisted
# to %ProgramData%\Armada\state.json — served from RAM, snapshotted to disk on
# an interval and on shutdown, reloaded on boot.

param(
    [Parameter(Mandatory = $true)][string]$OperatorToken,
    [string]$ServerExe = "$PSScriptRoot\..\bin\armada-server.exe",
    [string]$Addr = ':8080',
    [string]$SnapshotInterval = '5s'
)

$ErrorActionPreference = 'Stop'

$ServerExe = (Resolve-Path $ServerExe).Path
$InstallDir = Join-Path $env:ProgramData 'Armada'
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null

$StatePath = Join-Path $InstallDir 'state.json'
$Wrapper   = Join-Path $InstallDir 'run-server.cmd'

# A .cmd wrapper carries the config, so the boot-time Scheduled Task (which would
# otherwise inherit no environment) has the operator token and state path.
@"
@echo off
set ARMADA_OPERATOR_TOKEN=$OperatorToken
set ARMADA_ADDR=$Addr
set ARMADA_STATE_FILE=$StatePath
set ARMADA_SNAPSHOT_INTERVAL=$SnapshotInterval
set ARMADA_AGENT_DIST_DIR=$InstallDir\agents
set ARMADA_MODULE_DIR=$InstallDir\modules
"$ServerExe"
"@ | Set-Content -Path $Wrapper -Encoding ASCII

$action    = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c `"$Wrapper`""
$trigger   = New-ScheduledTaskTrigger -AtStartup
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings  = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)

Register-ScheduledTask -TaskName 'ArmadaServer' -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Start-ScheduledTask -TaskName 'ArmadaServer'

Write-Host "[armada] server installed and started; state persists at $StatePath"
Write-Host "[armada] it will autostart on every boot (Scheduled Task 'ArmadaServer')."
