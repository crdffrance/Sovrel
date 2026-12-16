param([switch]$KeepData, [switch]$ExternalInstaller, [int]$ParentPid = 0)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run uninstallation from an elevated PowerShell terminal.' }
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
$programData = [Environment]::GetFolderPath([Environment+SpecialFolder]::CommonApplicationData)
$windowsDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::Windows)
if ([string]::IsNullOrWhiteSpace($programFiles) -or [string]::IsNullOrWhiteSpace($programData) -or [string]::IsNullOrWhiteSpace($windowsDir)) { throw 'Windows installation directories could not be resolved.' }
$nativeSystem = if ([Environment]::Is64BitOperatingSystem -and -not [Environment]::Is64BitProcess) { 'Sysnative' } else { 'System32' }
$schtasksExe = Join-Path (Join-Path $windowsDir $nativeSystem) 'schtasks.exe'
if (-not (Test-Path -LiteralPath $schtasksExe -PathType Leaf)) { throw 'Windows Task Scheduler tool was not found in the system directory.' }
$env:PSModulePath = Join-Path (Join-Path $windowsDir $nativeSystem) 'WindowsPowerShell\v1.0\Modules'
$install = Join-Path $programFiles 'Sovrel'
$admin = Join-Path $programData 'Sovrel'
$kit = Join-Path $programData 'Sovrel-Recovery-Kit'
$installedHelper = Join-Path $install 'uninstall.ps1'
if (-not [string]::Equals([IO.Path]::GetFullPath($MyInvocation.MyCommand.Path), [IO.Path]::GetFullPath($installedHelper), [StringComparison]::OrdinalIgnoreCase)) {
    throw 'Run the installed Sovrel uninstaller from Program Files.'
}
if (Test-Path -LiteralPath (Join-Path $install 'agent-reboot-required')) {
    throw 'Finish the Windows restart and administrator review required by agent secure before uninstalling.'
}
function Assert-SovrelTree([string]$Path, [switch]$Optional) {
    try { $attributes = [IO.File]::GetAttributes($Path) }
    catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] {
        if ($Optional) { return }
        throw "A Sovrel item disappeared or is a dangling link: $Path"
    }
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw "Refusing a linked item in the Sovrel installation: $Path" }
    if (($attributes -band [IO.FileAttributes]::Directory) -eq 0) { return }
    # Avoid PowerShell module autoload while invoked by protected Inno Setup.
    # .NET Core exposes ACL operations as extension methods instead of the
    # DirectoryInfo instance methods present in Windows PowerShell 5.1.
    $item = [IO.DirectoryInfo]::new($Path)
    if ($PSVersionTable.PSEdition -eq 'Desktop') {
        $acl = $item.GetAccessControl()
    } else {
        $acl = [IO.FileSystemAclExtensions]::GetAccessControl($item)
    }
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544')) {
        throw "The Sovrel directory is still owned by a desktop account: $Path. Secure the profile and restart Windows before uninstalling."
    }
    $writeRights = [Security.AccessControl.FileSystemRights]::WriteData -bor
        [Security.AccessControl.FileSystemRights]::AppendData -bor
        [Security.AccessControl.FileSystemRights]::WriteExtendedAttributes -bor
        [Security.AccessControl.FileSystemRights]::WriteAttributes -bor
        [Security.AccessControl.FileSystemRights]::Delete -bor
        [Security.AccessControl.FileSystemRights]::DeleteSubdirectoriesAndFiles -bor
        [Security.AccessControl.FileSystemRights]::ChangePermissions -bor
        [Security.AccessControl.FileSystemRights]::TakeOwnership
    foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -eq [Security.AccessControl.AccessControlType]::Allow -and
            $rule.IdentityReference.Value -notin @('S-1-5-18', 'S-1-5-32-544') -and
            (($rule.FileSystemRights -band $writeRights) -ne 0)) {
            throw "The Sovrel directory remains writable by another account: $Path. Secure the profile and restart Windows before uninstalling."
        }
    }
    foreach ($child in [IO.Directory]::EnumerateFileSystemEntries($Path)) { Assert-SovrelTree $child }
}
Assert-SovrelTree $install -Optional
if (-not $KeepData) {
    Assert-SovrelTree $admin -Optional
    Assert-SovrelTree $kit -Optional
}
if ($ParentPid -gt 0) {
    try { Wait-Process -Id $ParentPid -Timeout 45 -ErrorAction Stop } catch { Start-Sleep -Seconds 2 }
}
foreach ($task in @('\SovrelUpdater', '\SovrelAgent')) {
    try { & $schtasksExe /End /TN $task 2>$null | Out-Null } catch { }
    try { & $schtasksExe /Delete /TN $task /F 2>$null | Out-Null } catch { }
    $taskFile = Join-Path (Join-Path $windowsDir $nativeSystem) ('Tasks\' + $task.TrimStart([char]92))
    $present = $false
    for ($attempt = 0; $attempt -lt 20; $attempt++) {
        try { [IO.File]::GetAttributes($taskFile) | Out-Null; $present = $true }
        catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { $present = $false }
        if (-not $present) { break }
        Start-Sleep -Milliseconds 100
    }
    if ($present) { throw "Could not unregister the Sovrel scheduled task: $task" }
    # The task file can disappear before Task Scheduler has removed its
    # registration. Query the service as well before reporting success.
    $registered = $false
    try {
        & $schtasksExe /Query /TN $task /FO LIST 2>$null | Out-Null
        $registered = ($LASTEXITCODE -eq 0)
    } catch { }
    if ($registered) { throw "The Sovrel scheduled task is still registered: $task" }
}
$startupName = 'Sovrel'
$startupKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Run'
$startupPath = Join-Path $install 'Sovrel-GUI.exe'
$startupEntry = Get-ItemProperty -LiteralPath $startupKey -Name $startupName -ErrorAction SilentlyContinue
$startupValue = if ($null -ne $startupEntry) { $startupEntry.$startupName } else { '' }
if ($startupValue -ieq ('"' + $startupPath + '" --background')) {
    Remove-ItemProperty -LiteralPath $startupKey -Name $startupName -ErrorAction Stop
}
Get-Process -Name 'sovrel-gui' -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
$programs = Join-Path $programData 'Microsoft\Windows\Start Menu\Programs'
foreach ($name in @('CRDF Sovrel.lnk', 'Sovrel.lnk')) {
    $startMenu = Join-Path $programs $name
    try { $attributes = [IO.File]::GetAttributes($startMenu) }
    catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { continue }
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
        ($attributes -band [IO.FileAttributes]::Directory) -ne 0) {
        throw "Refusing a linked or non-file Start Menu entry: $startMenu"
    }
    # These are the two names used by current and previous Sovrel installers.
    # Remove the directory entry itself without parsing a .lnk through COM.
    Remove-Item -LiteralPath $startMenu -Force -ErrorAction Stop
}
function Remove-SovrelTree([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path)) { return }
    # All descendants were checked before stopping the agents. Protected
    # directories cannot acquire a new user-planted junction during removal.
    Remove-Item -LiteralPath $Path -Recurse -Force -ErrorAction Stop
}
if (-not $KeepData) {
    Remove-SovrelTree $admin
    Remove-SovrelTree $kit
}
# Older Inno uninstall logs delete the active filename unconditionally.
# Preserve a kept policy inside the same administrator-owned directory.
$policy = Join-Path $install 'sovrel.exe.update-policy'
$savedPolicy = Join-Path $install 'sovrel.saved-update-policy'
if ($KeepData -and (Test-Path -LiteralPath $policy -PathType Leaf)) {
    Move-Item -LiteralPath $policy -Destination $savedPolicy -Force
}
if (-not $KeepData -and (Test-Path -LiteralPath $savedPolicy)) {
    Remove-Item -LiteralPath $savedPolicy -Force
}
if (-not $ExternalInstaller) {
    if ($KeepData -and (Test-Path -LiteralPath $savedPolicy -PathType Leaf)) {
        foreach ($entry in [IO.Directory]::EnumerateFileSystemEntries($install)) {
            if ($entry -ine $savedPolicy) { Remove-SovrelTree $entry }
        }
    } else {
        Remove-SovrelTree $install
    }
}
Write-Host 'CRDF Sovrel removed. Remote backups remain.'
# A missing or already-stopped Scheduled Task can make schtasks return 1 even
# though removal succeeded. Do not leak that stale native exit code to the
# caller of this PowerShell script.
$global:LASTEXITCODE = 0
