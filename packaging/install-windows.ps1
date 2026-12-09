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

function Set-PrivateAcl([string]$Path) {
    $current = '*' + $identity.User.Value + ':(OI)(CI)F'
    $system = '*S-1-5-18:(OI)(CI)F'
    $admins = '*S-1-5-32-544:(OI)(CI)F'
    & icacls.exe $Path /inheritance:r /grant:r $current $system $admins | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not protect $Path" }
}
function Set-PrivateFileAcl([string]$Path) {
    $current = '*' + $identity.User.Value + ':F'
    $system = '*S-1-5-18:F'
    $admins = '*S-1-5-32-544:F'
    & icacls.exe $Path /inheritance:r /grant:r $current $system $admins | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not protect $Path" }
}
function Set-InstallAcl([string]$Path) {
    & icacls.exe $Path /reset /T | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not reset installation permissions on $Path" }
    & icacls.exe $Path /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not protect installation directory $Path" }
}
$existingVault = Test-Path -LiteralPath (Join-Path $admin 'vault.json')
$recover = $false
if ($existingVault) {
    foreach ($required in @('config.yaml', 'secret', 'recovery-public.json')) {
        if (-not (Test-Path -LiteralPath (Join-Path $admin $required) -PathType Leaf)) { $recover = $true }
    }
}
foreach ($directory in @($install, $admin, $kit)) {
    New-Item -ItemType Directory -Path $directory -Force | Out-Null
    if ($directory -ne $install) { Set-PrivateAcl $directory }
}
if (-not $AlreadyStaged) {
    Copy-Item -LiteralPath $cli -Destination (Join-Path $install 'sovrel.exe') -Force
    Copy-Item -LiteralPath $gui -Destination (Join-Path $install 'Sovrel-GUI.exe') -Force
    Copy-Item -LiteralPath (Join-Path $package 'Sovrel.ico') -Destination (Join-Path $install 'Sovrel.ico') -Force
    Copy-Item -LiteralPath (Join-Path $package 'uninstall.ps1') -Destination (Join-Path $install 'uninstall.ps1') -Force
}
Set-InstallAcl $install
$startMenu = Join-Path $env:ProgramData 'Microsoft\Windows\Start Menu\Programs\Sovrel.lnk'
$shortcut = (New-Object -ComObject WScript.Shell).CreateShortcut($startMenu)
$shortcut.TargetPath = Join-Path $install 'Sovrel-GUI.exe'
$shortcut.WorkingDirectory = $install
$shortcut.IconLocation = (Join-Path $install 'Sovrel.ico') + ',0'
$shortcut.Description = 'Sovrel backups'
$shortcut.Save()
$privateKey = Join-Path $kit 'private.json'
$publicKey = Join-Path $kit 'public.json'
if (-not $existingVault -and -not (Test-Path -LiteralPath $privateKey) -and -not (Test-Path -LiteralPath $publicKey)) {
    & (Join-Path $install 'sovrel.exe') keygen --private $privateKey --public $publicKey
    if ($LASTEXITCODE -ne 0) { throw 'Recovery key generation failed.' }
}
if (-not $existingVault) {
    if (-not (Test-Path -LiteralPath $privateKey -PathType Leaf) -or -not (Test-Path -LiteralPath $publicKey -PathType Leaf)) { throw 'Recovery kit is incomplete.' }
    Set-PrivateFileAcl $privateKey
    Set-PrivateFileAcl $publicKey
}
$installedPublic = Join-Path $admin 'recovery-public.json'
if (-not $existingVault) {
    if (-not (Test-Path -LiteralPath $installedPublic)) { Copy-Item -LiteralPath $publicKey -Destination $installedPublic }
    Set-PrivateFileAcl $installedPublic
}
$secret = Join-Path $admin 'secret'
if (-not $existingVault -and -not (Test-Path -LiteralPath $secret)) {
    $bytes = [byte[]]::new(32)
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    [IO.File]::WriteAllBytes($secret, $bytes)
    [Array]::Clear($bytes, 0, $bytes.Length)
}
if (-not $existingVault) { Set-PrivateFileAcl $secret }
Write-Host "Installed Sovrel. The recovery kit path is $kit."
if ($recover) {
    Write-Host 'Existing vault detected with missing local setup. Open Sovrel and choose Recover, or run sovrel setup --recover with the original kit.'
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
    if ($LASTEXITCODE -ne 0) { throw 'Setup did not finish. Run Sovrel setup after correcting the issue.' }
}
