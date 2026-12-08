param([switch]$KeepData, [int]$ParentPid = 0)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run uninstallation from an elevated PowerShell terminal.' }
if ($ParentPid -gt 0) {
    try { Wait-Process -Id $ParentPid -Timeout 45 -ErrorAction Stop } catch { Start-Sleep -Seconds 2 }
}
try { & schtasks.exe /End /TN '\SovrelAgent' 2>$null | Out-Null } catch { }
try { & schtasks.exe /Delete /TN '\SovrelAgent' /F 2>$null | Out-Null } catch { }
Get-Process -Name 'sovrel-gui' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
$install = Join-Path $env:ProgramFiles 'Sovrel'
function Remove-SovrelTree([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) { return }
    # Older agents may have created cache files with SYSTEM-only ACLs.
    try { & takeown.exe /F $Path /R /D Y 2>$null | Out-Null } catch { }
    try { & icacls.exe $Path /grant '*S-1-5-32-544:(OI)(CI)F' /T /C 2>$null | Out-Null } catch { }
    Remove-Item -LiteralPath $Path -Recurse -Force -ErrorAction Stop
}
if (-not $KeepData) {
    Remove-SovrelTree (Join-Path $env:ProgramData 'Sovrel')
    Remove-SovrelTree (Join-Path $env:ProgramData 'Sovrel-Recovery-Kit')
}
Remove-SovrelTree $install
Write-Host 'Sovrel removed. Remote backups remain.'
if ($MyInvocation.MyCommand.Path -like "*$env:TEMP*sovrel-uninstall-*.ps1") { Remove-Item -LiteralPath $MyInvocation.MyCommand.Path -Force -ErrorAction SilentlyContinue }
