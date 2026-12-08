param([switch]$KeepData, [int]$ParentPid = 0)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run uninstallation from an elevated PowerShell terminal.' }
if ($ParentPid -gt 0) {
    try { Wait-Process -Id $ParentPid -Timeout 45 -ErrorAction Stop } catch { Start-Sleep -Seconds 2 }
}
& schtasks.exe /End /TN '\SovrelAgent' 2>$null | Out-Null
& schtasks.exe /Delete /TN '\SovrelAgent' /F 2>$null | Out-Null
$install = Join-Path $env:ProgramFiles 'Sovrel'
if (-not $KeepData) {
    Remove-Item -LiteralPath (Join-Path $env:ProgramData 'Sovrel') -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath (Join-Path $env:ProgramData 'Sovrel-Recovery-Kit') -Recurse -Force -ErrorAction SilentlyContinue
}
Remove-Item -LiteralPath $install -Recurse -Force
Write-Host 'Sovrel removed. Remote backups remain.'
if ($MyInvocation.MyCommand.Path -like "*$env:TEMP*sovrel-uninstall-*.ps1") { Remove-Item -LiteralPath $MyInvocation.MyCommand.Path -Force -ErrorAction SilentlyContinue }
