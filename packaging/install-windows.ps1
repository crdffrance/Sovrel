param([switch]$NoSetup, [switch]$AlreadyStaged)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run this installer from an elevated PowerShell terminal.' }
$package = Split-Path -Parent $MyInvocation.MyCommand.Path
$cli = Join-Path $package 'sovrel.exe'
$guiName = if ($AlreadyStaged) { 'Sovrel-GUI.exe' } else { 'sovrel-gui.exe' }
$gui = Join-Path $package $guiName
if (-not (Test-Path -LiteralPath $cli -PathType Leaf) -or -not (Test-Path -LiteralPath $gui -PathType Leaf)) { throw 'The package must contain sovrel.exe and sovrel-gui.exe.' }
$install = Join-Path $env:ProgramFiles 'Sovrel'
$admin = Join-Path $env:ProgramData 'Sovrel'
$kit = Join-Path $env:ProgramData 'Sovrel-Recovery-Kit'

function Get-DesktopUserSid {
    # An elevated installer can run as SYSTEM or as a different admin. Find
    # the logged-on user of this Windows session before preparing first use.
    Add-Type @'
using System;
using System.Runtime.InteropServices;
public static class SovrelInstallerSession {
    [DllImport("kernel32.dll")] public static extern uint WTSGetActiveConsoleSessionId();
    [DllImport("wtsapi32.dll", CharSet = CharSet.Unicode)]
    private static extern bool WTSQuerySessionInformation(IntPtr server, uint session, int field, out IntPtr buffer, out uint size);
    [DllImport("wtsapi32.dll")] private static extern void WTSFreeMemory(IntPtr buffer);
    public static string Query(uint session, int field) {
        IntPtr buffer;
        uint size;
        if (!WTSQuerySessionInformation(IntPtr.Zero, session, field, out buffer, out size)) return "";
        try { return Marshal.PtrToStringUni(buffer); }
        finally { WTSFreeMemory(buffer); }
    }
}
'@
    $session = [uint32](Get-Process -Id $PID).SessionId
    if ($session -eq 0) {
        # A non-SYSTEM service is already installing for an explicit account.
        if (-not $identity.IsSystem) { return $identity.User.Value }
        $session = [SovrelInstallerSession]::WTSGetActiveConsoleSessionId()
        if ($session -eq [uint32]::MaxValue) { return $identity.User.Value }
    }
    $name = [SovrelInstallerSession]::Query($session, 5) # WTSUserName
    if (-not $name) { return $identity.User.Value }
    $domain = [SovrelInstallerSession]::Query($session, 7) # WTSDomainName
    $account = if ($domain) { [Security.Principal.NTAccount]::new($domain, $name) } else { [Security.Principal.NTAccount]::new($name) }
    try {
        return $account.Translate([Security.Principal.SecurityIdentifier]).Value
    } catch {
        Write-Warning 'Windows could not resolve the desktop account. The installer will prepare Sovrel for the installing account.'
        return $identity.User.Value
    }
}
function Set-PrivateAcl([string]$Path, [string]$DesktopSid, [switch]$Directory) {
    $inheritance = if ($Directory) { 'OICI' } else { '' }
    $descriptor = 'D:P'
    foreach ($sid in @('S-1-5-18', 'S-1-5-32-544', $DesktopSid) | Select-Object -Unique) {
        $descriptor += "(A;$inheritance;FA;;;$sid)"
    }
    if ($Directory) {
        $acl = [Security.AccessControl.DirectorySecurity]::new()
        $item = [IO.DirectoryInfo]::new($Path)
    } else {
        $acl = [Security.AccessControl.FileSecurity]::new()
        $item = [IO.FileInfo]::new($Path)
    }
    $acl.SetSecurityDescriptorSddlForm($descriptor, [Security.AccessControl.AccessControlSections]::Access)
    # Windows PowerShell runs under Setup and exposes ACL methods on the file-system objects.
    if ($PSVersionTable.PSEdition -eq 'Desktop') {
        $item.SetAccessControl($acl)
    } else {
        [IO.FileSystemAclExtensions]::SetAccessControl($item, $acl)
    }
}
function Set-InstallAcl([string]$Path) {
    & icacls.exe $Path /reset /T | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not reset installation permissions on $Path" }
    & icacls.exe $Path /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not protect installation directory $Path" }
}
$existingVault = Test-Path -LiteralPath (Join-Path $admin 'vault.json')
$existingSetup = $existingVault -or (Test-Path -LiteralPath (Join-Path $admin 'config.yaml'))
$desktopSid = if (-not $existingSetup) { Get-DesktopUserSid } else { '' }
$recover = $false
if ($existingVault) {
    foreach ($required in @('config.yaml', 'secret', 'recovery-public.json')) {
        if (-not (Test-Path -LiteralPath (Join-Path $admin $required) -PathType Leaf)) { $recover = $true }
    }
}
foreach ($directory in @($install, $admin, $kit)) {
    New-Item -ItemType Directory -Path $directory -Force | Out-Null
    if ($directory -ne $install -and -not $existingSetup) { Set-PrivateAcl $directory $desktopSid -Directory }
}
if (-not $AlreadyStaged) {
    Copy-Item -LiteralPath $cli -Destination (Join-Path $install 'sovrel.exe') -Force
    Copy-Item -LiteralPath $gui -Destination (Join-Path $install 'Sovrel-GUI.exe') -Force
    Copy-Item -LiteralPath (Join-Path $package 'Sovrel.ico') -Destination (Join-Path $install 'Sovrel.ico') -Force
    Copy-Item -LiteralPath (Join-Path $package 'uninstall.ps1') -Destination (Join-Path $install 'uninstall.ps1') -Force
}
Set-InstallAcl $install
$programs = Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs'
$shell = New-Object -ComObject WScript.Shell
$guiTarget = Join-Path $install 'Sovrel-GUI.exe'
$shortcut = $shell.CreateShortcut((Join-Path $programs 'CRDF Sovrel.lnk'))
$shortcut.TargetPath = $guiTarget
$shortcut.WorkingDirectory = $install
$shortcut.IconLocation = (Join-Path $install 'Sovrel.ico') + ',0'
$shortcut.Description = 'CRDF Sovrel backups'
$shortcut.Save()
$oldShortcut = Join-Path $programs 'Sovrel.lnk'
if ((Test-Path -LiteralPath $oldShortcut -PathType Leaf) -and $shell.CreateShortcut($oldShortcut).TargetPath -ieq $guiTarget) {
    Remove-Item -LiteralPath $oldShortcut -Force
}
$privateKey = Join-Path $kit 'private.json'
$publicKey = Join-Path $kit 'public.json'
if (-not $existingSetup -and -not (Test-Path -LiteralPath $privateKey) -and -not (Test-Path -LiteralPath $publicKey)) {
    & (Join-Path $install 'sovrel.exe') keygen --private $privateKey --public $publicKey
    if ($LASTEXITCODE -ne 0) { throw 'Recovery key generation failed.' }
}
if (-not $existingSetup) {
    if (-not (Test-Path -LiteralPath $privateKey -PathType Leaf) -or -not (Test-Path -LiteralPath $publicKey -PathType Leaf)) { throw 'Recovery kit is incomplete.' }
    Set-PrivateAcl $privateKey $desktopSid
    Set-PrivateAcl $publicKey $desktopSid
}
$installedPublic = Join-Path $admin 'recovery-public.json'
if (-not $existingSetup) {
    if (-not (Test-Path -LiteralPath $installedPublic)) { Copy-Item -LiteralPath $publicKey -Destination $installedPublic }
    Set-PrivateAcl $installedPublic $desktopSid
}
$secret = Join-Path $admin 'secret'
if (-not $existingSetup -and -not (Test-Path -LiteralPath $secret)) {
    $bytes = [byte[]]::new(32)
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    [IO.File]::WriteAllBytes($secret, $bytes)
    [Array]::Clear($bytes, 0, $bytes.Length)
}
if (-not $existingSetup) { Set-PrivateAcl $secret $desktopSid }
Write-Host "Installed CRDF Sovrel. The recovery kit path is $kit."
if ($recover) {
    Write-Host 'Existing vault detected with missing local setup. Open CRDF Sovrel and choose Recover, or run sovrel setup --recover with the original kit.'
    return
}
if ($existingVault) {
    Write-Host 'Existing repository retained; no new recovery key was generated.'
    if (-not (Test-Path -LiteralPath $privateKey -PathType Leaf) -or -not (Test-Path -LiteralPath $publicKey -PathType Leaf)) {
        Write-Warning 'The original recovery kit is missing at this path; keep your external copy safe.'
    }
    return
}
Write-Host "Copy $kit off this computer and keep it private."
if (-not $NoSetup) {
    & (Join-Path $install 'sovrel.exe') setup
    if ($LASTEXITCODE -ne 0) { throw 'Setup did not finish. Run sovrel setup after correcting the issue.' }
}
