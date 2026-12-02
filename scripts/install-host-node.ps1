<#
Registers the RemView host node to start at logon, elevated.

It runs as the signed-in user rather than SYSTEM because desktop capture needs the interactive session,
and elevated because the remview-hid driver only accepts SYSTEM and Administrators.

  .\install-host-node.ps1 -Remview C:\RemView\remview.exe -Capture C:\RemView\remview-capture.exe -Monitor '\\.\DISPLAY1'
  .\install-host-node.ps1 -Remove
#>
param(
    [string]$Remview,
    [string]$Capture,
    [string]$Monitor,
    [string]$Transport = 'auto',
    [string]$NodeFile,   # optional node.json; default is the per-user RemView config path
    [switch]$Remove
)
$ErrorActionPreference = 'Stop'
$name = 'RemView Host Node'
if ($Remove) {
    Unregister-ScheduledTask -TaskName $name -Confirm:$false
    return
}
if (-not $Remview -or -not $Capture -or -not $Monitor) { throw 'supply -Remview, -Capture and -Monitor' }
foreach ($p in $Remview, $Capture) { if (-not (Test-Path $p)) { throw "missing $p" } }
$args = "node host --km --capture `"$Capture`" --monitor `"$Monitor`" --transport $Transport"
if ($NodeFile) {
    # scheduled tasks carry no environment, so set REMVIEW_NODE through cmd
    $action = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c set `"REMVIEW_NODE=$NodeFile`"&& `"$Remview`" $args"
} else {
    $action = New-ScheduledTaskAction -Execute $Remview -Argument $args
}
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
$principal = New-ScheduledTaskPrincipal -UserId "$env:USERDOMAIN\$env:USERNAME" -LogonType Interactive -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) `
    -ExecutionTimeLimit ([TimeSpan]::Zero) -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
Register-ScheduledTask -TaskName $name -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Force | Out-Null
Write-Host "Registered '$name'. It starts at the next logon; start it now with: Start-ScheduledTask -TaskName '$name'"
