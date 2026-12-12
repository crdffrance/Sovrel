param([switch]$KeepData, [switch]$ExternalInstaller, [int]$ParentPid = 0)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run uninstallation from an elevated PowerShell terminal.' }
if ($ParentPid -gt 0) {
    try { Wait-Process -Id $ParentPid -Timeout 45 -ErrorAction Stop } catch { Start-Sleep -Seconds 2 }
}
foreach ($task in @('\SovrelUpdater', '\SovrelAgent')) {
    try { & schtasks.exe /End /TN $task 2>$null | Out-Null } catch { }
    try { & schtasks.exe /Delete /TN $task /F 2>$null | Out-Null } catch { }
}
$startupName = 'Sovrel'
$startupKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$startupPath = Join-Path (Join-Path $env:ProgramFiles 'Sovrel') 'Sovrel-GUI.exe'
$startupEntry = Get-ItemProperty -LiteralPath $startupKey -Name $startupName -ErrorAction SilentlyContinue
$startupValue = if ($null -ne $startupEntry) { $startupEntry.$startupName } else { '' }
if ($startupValue -ieq ('"' + $startupPath + '" --background')) {
    Remove-ItemProperty -LiteralPath $startupKey -Name $startupName -ErrorAction Stop
}
Get-Process -Name 'sovrel-gui' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
$install = Join-Path $env:ProgramFiles 'Sovrel'
$programs = Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs'
$shell = New-Object -ComObject WScript.Shell
$guiTarget = Join-Path $install 'Sovrel-GUI.exe'
foreach ($name in @('CRDF Sovrel.lnk', 'Sovrel.lnk')) {
    $startMenu = Join-Path $programs $name
    if ((Test-Path -LiteralPath $startMenu -PathType Leaf) -and $shell.CreateShortcut($startMenu).TargetPath -ieq $guiTarget) {
        Remove-Item -LiteralPath $startMenu -Force
    }
}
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
if (-not $ExternalInstaller) { Remove-SovrelTree $install }
Write-Host 'CRDF Sovrel removed. Remote backups remain.'
if ($MyInvocation.MyCommand.Path -like "*$env:TEMP*sovrel-uninstall-*.ps1") { Remove-Item -LiteralPath $MyInvocation.MyCommand.Path -Force -ErrorAction SilentlyContinue }
