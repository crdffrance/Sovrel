param([switch]$NoSetup, [switch]$AlreadyStaged)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

# .NET Core removed Directory.CreateDirectory(path, DirectorySecurity). The
# protected directory must be created with its ACL atomically, so run this
# helper under Windows PowerShell 5.1 when launched from pwsh (for example CI).
if ($PSVersionTable.PSEdition -ne 'Desktop') {
    $windowsDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::Windows)
    if (-not $windowsDir) { throw 'Windows did not report its system directory.' }
    $nativeSystem = if ([Environment]::Is64BitOperatingSystem -and -not [Environment]::Is64BitProcess) { 'Sysnative' } else { 'System32' }
    $legacyPowerShell = Join-Path (Join-Path $windowsDir $nativeSystem) 'WindowsPowerShell\v1.0\powershell.exe'
    if (-not (Test-Path -LiteralPath $legacyPowerShell -PathType Leaf)) { throw 'Windows PowerShell 5.1 is required for secure installation.' }
    $forward = @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', $MyInvocation.MyCommand.Path)
    if ($NoSetup) { $forward += '-NoSetup' }
    if ($AlreadyStaged) { $forward += '-AlreadyStaged' }
    & $legacyPowerShell @forward
    if ($LASTEXITCODE -ne 0) { throw "Windows PowerShell installation failed (exit code $LASTEXITCODE)." }
    return
}

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = [Security.Principal.WindowsPrincipal]::new($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { throw 'Run this installer from an elevated PowerShell terminal.' }
$package = Split-Path -Parent $MyInvocation.MyCommand.Path
$cli = Join-Path $package 'sovrel.exe'
$guiName = if ($AlreadyStaged) { 'Sovrel-GUI.exe' } else { 'sovrel-gui.exe' }
$gui = Join-Path $package $guiName
if (-not (Test-Path -LiteralPath $cli -PathType Leaf) -or -not (Test-Path -LiteralPath $gui -PathType Leaf)) { throw 'The package must contain sovrel.exe and sovrel-gui.exe.' }
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
$programData = [Environment]::GetFolderPath([Environment+SpecialFolder]::CommonApplicationData)
$windowsDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::Windows)
if (-not $programFiles -or -not $programData -or -not $windowsDir) { throw 'Windows did not report the installation directories.' }
$nativeSystem = if ([Environment]::Is64BitOperatingSystem -and -not [Environment]::Is64BitProcess) { 'Sysnative' } else { 'System32' }
$icaclsExe = Join-Path (Join-Path $windowsDir $nativeSystem) 'icacls.exe'
if (-not (Test-Path -LiteralPath $icaclsExe -PathType Leaf)) { throw 'Windows ACL tool was not found in the system directory.' }
$scheduledTasksModule = Join-Path (Join-Path $windowsDir $nativeSystem) 'WindowsPowerShell\v1.0\Modules\ScheduledTasks\ScheduledTasks.psd1'
if (-not (Test-Path -LiteralPath $scheduledTasksModule -PathType Leaf)) { throw 'Windows ScheduledTasks module was not found in the system directory.' }
$env:PSModulePath = Join-Path (Join-Path $windowsDir $nativeSystem) 'WindowsPowerShell\v1.0\Modules'
Import-Module -Name $scheduledTasksModule -ErrorAction Stop

# Inno's process mitigation can prevent autoloading the PowerShell Security
# module. Read ACLs through .NET so all privileged checks still run.
function Get-EntryAcl([string]$Path) {
    $attributes = [IO.File]::GetAttributes($Path)
    if (($attributes -band [IO.FileAttributes]::Directory) -ne 0) {
        return ([IO.DirectoryInfo]::new($Path)).GetAccessControl()
    }
    return ([IO.FileInfo]::new($Path)).GetAccessControl()
}
$install = Join-Path $programFiles 'Sovrel'
$admin = Join-Path $programData 'Sovrel'
$kit = Join-Path $programData 'Sovrel-Recovery-Kit'
if ($AlreadyStaged -and -not [string]::Equals([IO.Path]::GetFullPath($package).TrimEnd('\'), [IO.Path]::GetFullPath($install).TrimEnd('\'), [StringComparison]::OrdinalIgnoreCase)) {
    throw '-AlreadyStaged requires the installer script inside the real Sovrel installation directory.'
}

function Set-PrivateAcl([string]$Path, [switch]$Directory) {
    $attributes = [IO.File]::GetAttributes($Path)
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { throw "Refusing a reparse point: $Path" }
    if ($Directory -and ($attributes -band [IO.FileAttributes]::Directory) -eq 0) { throw "Expected a directory: $Path" }
    if (-not $Directory -and ($attributes -band [IO.FileAttributes]::Directory) -ne 0) { throw "Expected a file: $Path" }
    $inheritance = if ($Directory) { 'OICI' } else { '' }
    $descriptor = 'O:BAD:P'
    foreach ($sid in @('S-1-5-18', 'S-1-5-32-544')) {
        $descriptor += "(A;$inheritance;FA;;;$sid)"
    }
    if ($Directory) {
        $acl = [Security.AccessControl.DirectorySecurity]::new()
        $item = [IO.DirectoryInfo]::new($Path)
    } else {
        $acl = [Security.AccessControl.FileSecurity]::new()
        $item = [IO.FileInfo]::new($Path)
    }
    $sections = [Security.AccessControl.AccessControlSections]::Access -bor [Security.AccessControl.AccessControlSections]::Owner
    $acl.SetSecurityDescriptorSddlForm($descriptor, $sections)
    # Windows PowerShell runs under Setup and exposes ACL methods on the file-system objects.
    if ($PSVersionTable.PSEdition -eq 'Desktop') {
        $item.SetAccessControl($acl)
    } else {
        [IO.FileSystemAclExtensions]::SetAccessControl($item, $acl)
    }
}
function New-PrivateDirectory([string]$Path) {
    $acl = [Security.AccessControl.DirectorySecurity]::new()
    $acl.SetSecurityDescriptorSddlForm('O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
    # Create with its private DACL in the same Windows operation. If another
    # account won a path-creation race, CreateDirectory returns its directory;
    # the owner check below rejects it before Sovrel writes anything there.
    [IO.Directory]::CreateDirectory($Path, $acl) | Out-Null
    $attributes = [IO.File]::GetAttributes($Path)
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
        ($attributes -band [IO.FileAttributes]::Directory) -eq 0) {
        throw "Refusing a linked or non-directory installation path: $Path"
    }
    $actual = Get-EntryAcl $Path
    $owner = $actual.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544') -or -not $actual.AreAccessRulesProtected) {
        throw "Refusing an existing untrusted directory: $Path"
    }
    foreach ($rule in $actual.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -eq [Security.AccessControl.AccessControlType]::Allow -and
            $rule.IdentityReference.Value -notin @('S-1-5-18', 'S-1-5-32-544')) {
            throw "Refusing a user-writable installation directory: $Path"
        }
    }
}
function Set-InstallAcl([string]$Path) {
    $pending = [Collections.Generic.Queue[string]]::new()
    $pending.Enqueue($Path)
    while ($pending.Count -gt 0) {
        $directory = $pending.Dequeue()
        $parent = [IO.DirectoryInfo]::new($directory)
        if (($parent.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
            throw "Refusing a reparse point in the program directory: $directory"
        }
        foreach ($child in ([IO.DirectoryInfo]::new($directory)).EnumerateFileSystemInfos()) {
            if (($child.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
                throw "Refusing a reparse point in the program directory: $($child.FullName)"
            }
            if ($child -is [IO.DirectoryInfo]) { $pending.Enqueue($child.FullName) }
        }
    }
    & $icaclsExe $Path /reset /T | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not reset installation permissions on $Path" }
    & $icaclsExe $Path /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' '*S-1-5-32-545:(OI)(CI)RX' | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not protect installation directory $Path" }
    & $icaclsExe $Path /setowner '*S-1-5-32-544' /T | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "Could not assign administrator ownership of $Path" }
}
function Assert-TrustedInstallEntry([string]$Entry) {
    # Do this before icacls /T, and before copying an elevated binary into an
    # existing tree. A preflight scan of a user-writable tree is not enough:
    # another process could add a junction between the scan and icacls.
    $attributes = [IO.File]::GetAttributes($Entry)
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
        throw "Refusing a linked program entry: $Entry"
    }
    $acl = Get-EntryAcl $Entry
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    # Inno can recreate {app} after the preflight when a previous uninstaller
    # finishes its asynchronous cleanup. The parent was checked above, and
    # effective allow rules below must grant no untrusted write access. Such
    # an inherited root is protected immediately by Set-InstallAcl.
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544')) {
        throw "Refusing an existing user-owned program entry: $Entry. Remove the old application while preserving backup data, restart Windows, then install again."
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
        if ($rule.AccessControlType -ne [Security.AccessControl.AccessControlType]::Allow) { continue }
        $sid = $rule.IdentityReference.Value
        # Read/execute rights inherited from Program Files cannot replace the
        # elevated binary. Permit TrustedInstaller's system-managed rights;
        # every other principal must have no effective write capability.
        if ($sid -in @('S-1-5-18', 'S-1-5-32-544', 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464')) { continue }
        if (($rule.FileSystemRights -band $writeRights) -ne 0) {
            throw "Refusing a user-writable program entry: $Entry. Remove the old application while preserving backup data, restart Windows, then install again."
        }
    }
}
function Assert-TrustedInstallTree([string]$Path) {
    Assert-TrustedInstallEntry $Path
    $pending = [Collections.Generic.Queue[string]]::new()
    $pending.Enqueue($Path)
    while ($pending.Count -gt 0) {
        foreach ($child in ([IO.DirectoryInfo]::new($pending.Dequeue())).EnumerateFileSystemInfos()) {
            Assert-TrustedInstallEntry $child.FullName
            if ($child -is [IO.DirectoryInfo]) { $pending.Enqueue($child.FullName) }
        }
    }
}
function Assert-ProtectedIdentityTree([string]$Path) {
    # A previous keep-data uninstall may leave an identity without a vault.
    # Accept it only if every preserved entry is still exclusively controlled
    # by SYSTEM and Administrators. This also rejects planted links and files
    # before the installer reads or reuses any key material.
    $pending = [Collections.Generic.Queue[string]]::new()
    $pending.Enqueue($Path)
    while ($pending.Count -gt 0) {
        $entry = $pending.Dequeue()
        $attributes = [IO.File]::GetAttributes($entry)
        if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
            throw "Refusing a linked item in a preserved Sovrel identity: $entry"
        }
        $acl = Get-EntryAcl $entry
        $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
        # Child entries may safely inherit the protected root's ACL. Inspect
        # their effective rules as well, including inherited allow entries.
        if ($owner -notin @('S-1-5-18', 'S-1-5-32-544') -or
            ($entry -eq $Path -and -not $acl.AreAccessRulesProtected)) {
            throw "Refusing an unprotected preserved Sovrel identity: $entry"
        }
        foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
            if ($rule.AccessControlType -eq [Security.AccessControl.AccessControlType]::Allow -and
                $rule.IdentityReference.Value -notin @('S-1-5-18', 'S-1-5-32-544')) {
                throw "Refusing a desktop-accessible preserved Sovrel identity: $entry"
            }
        }
        if (($attributes -band [IO.FileAttributes]::Directory) -ne 0) {
            foreach ($child in ([IO.DirectoryInfo]::new($entry)).EnumerateFileSystemInfos()) {
                $pending.Enqueue($child.FullName)
            }
        }
    }
}
function Assert-TrustedProgramFilesParent([string]$Path) {
    $trustedInstaller = 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464'
    $attributes = [IO.File]::GetAttributes($Path)
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
        ($attributes -band [IO.FileAttributes]::Directory) -eq 0) {
        throw "Refusing an unsafe Program Files path: $Path"
    }
    $acl = Get-EntryAcl $Path
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544', $trustedInstaller)) {
        throw "Refusing a user-owned Program Files path: $Path"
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
        if ($rule.AccessControlType -ne [Security.AccessControl.AccessControlType]::Allow -or
            ($rule.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) -ne 0 -or
            ($rule.FileSystemRights -band $writeRights) -eq 0) { continue }
        $sid = $rule.IdentityReference.Value
        if ($sid -notin @('S-1-5-18', 'S-1-5-32-544', $trustedInstaller)) {
            throw "Refusing a user-writable Program Files path: $Path"
        }
    }
}
function Test-TrustedTask([string]$TaskName) {
    $windowsDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::Windows)
    if (-not $windowsDir) { throw 'Windows did not report its system directory.' }
    $taskFile = Join-Path (Join-Path $windowsDir 'System32\Tasks') $TaskName
    try { $attributes = [IO.File]::GetAttributes($taskFile) }
    catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { return $false }
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or ($attributes -band [IO.FileAttributes]::Directory) -ne 0) {
        throw "Refusing an unsafe scheduled task path: $TaskName"
    }
    $acl = Get-EntryAcl $taskFile
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544')) {
        throw "Refusing a user-owned scheduled task: $TaskName"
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
            ($rule.FileSystemRights -band $writeRights) -ne 0) {
            throw "Refusing a user-writable scheduled task: $TaskName"
        }
    }
    return $true
}
Assert-TrustedProgramFilesParent $programFiles
$existingUpdaterTask = Test-TrustedTask 'SovrelUpdater'
$existingAgentTask = Test-TrustedTask 'SovrelAgent'
$existingVault = Test-Path -LiteralPath (Join-Path $admin 'vault.json')
# A configuration scaffold without a vault is not an initialized repository.
# Its protected identity may still be reused after a keep-data uninstall.
$existingSetup = $existingVault
$recover = $false
if (-not $existingVault) {
    $adminExists = Test-Path -LiteralPath $admin
    $kitExists = Test-Path -LiteralPath $kit
    if ($adminExists -ne $kitExists) {
        throw 'Found an incomplete Sovrel identity without a vault. Remove the abandoned installation through Sovrel uninstall, then reinstall.'
    }
    if ($adminExists) {
        foreach ($directory in @($admin, $kit)) { Assert-ProtectedIdentityTree $directory }
        $privateKey = Join-Path $kit 'private.json'
        $publicKey = Join-Path $kit 'public.json'
        $installedPublic = Join-Path $admin 'recovery-public.json'
        $secret = Join-Path $admin 'secret'
        foreach ($required in @($privateKey, $publicKey, $installedPublic, $secret)) {
            if (-not (Test-Path -LiteralPath $required -PathType Leaf)) {
                throw "Found an incomplete protected Sovrel identity without a vault: $required"
            }
        }
        if (([IO.FileInfo]::new($publicKey)).Length -gt 65536 -or
            ([IO.FileInfo]::new($installedPublic)).Length -gt 65536 -or
            [Convert]::ToBase64String([IO.File]::ReadAllBytes($publicKey)) -cne
            [Convert]::ToBase64String([IO.File]::ReadAllBytes($installedPublic))) {
            throw 'The preserved public recovery keys differ or are invalid; refusing to reuse this identity.'
        }
    }
}
if ($existingVault) {
    foreach ($required in @('config.yaml', 'secret', 'recovery-public.json')) {
        if (-not (Test-Path -LiteralPath (Join-Path $admin $required) -PathType Leaf)) { $recover = $true }
    }
}
try {
    $installAttributes = [IO.File]::GetAttributes($install)
    if (($installAttributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
        ($installAttributes -band [IO.FileAttributes]::Directory) -eq 0) {
        throw "Refusing a linked or non-directory installation path: $install"
    }
} catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] {
    New-PrivateDirectory $install
}
# Direct ZIP/script installs have no Inno InitializeSetup preflight. Reject an
# older user-writable Program Files tree before recursive ACL changes. Its
# owner may retain writable handles even after ACLs are changed, so do not
# silently harden it in place.
Assert-TrustedInstallTree $install
foreach ($directory in @($admin, $kit)) {
    try {
        $attributes = [IO.File]::GetAttributes($directory)
        if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or ($attributes -band [IO.FileAttributes]::Directory) -eq 0) {
            throw "Refusing a linked or non-directory installation path: $directory"
        }
    } catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] {
        New-PrivateDirectory $directory
    }
}
# Inspect and protect the existing program tree before copying elevated files
# into it. Otherwise a pre-existing child junction could redirect Copy-Item.
Set-InstallAcl $install
# A rollback copy from an earlier, user-writable installation has no signed
# provenance. The next verified in-app update will create a fresh sealed pair.
foreach ($oldRollback in @('sovrel.exe.previous', 'Sovrel-GUI.exe.previous', 'sovrel.exe.previous-seal.json')) {
    $oldPath = Join-Path $install $oldRollback
    if (Test-Path -LiteralPath $oldPath) {
        Remove-Item -LiteralPath $oldPath -Force -ErrorAction Stop
    }
}
if (-not $AlreadyStaged) {
    Copy-Item -LiteralPath $cli -Destination (Join-Path $install 'sovrel.exe') -Force
    Copy-Item -LiteralPath $gui -Destination (Join-Path $install 'Sovrel-GUI.exe') -Force
    Copy-Item -LiteralPath (Join-Path $package 'Sovrel.ico') -Destination (Join-Path $install 'Sovrel.ico') -Force
    Copy-Item -LiteralPath (Join-Path $package 'uninstall.ps1') -Destination (Join-Path $install 'uninstall.ps1') -Force
}
Set-InstallAcl $install
# The Inno installer creates its Start Menu shortcut via [Icons]. A ZIP/script
# install intentionally omits shortcuts instead of activating user-registered
# WScript.Shell COM code in this elevated process.
$privateKey = Join-Path $kit 'private.json'
$publicKey = Join-Path $kit 'public.json'
if (-not $existingSetup -and -not (Test-Path -LiteralPath $privateKey) -and -not (Test-Path -LiteralPath $publicKey)) {
    & (Join-Path $install 'sovrel.exe') keygen --private $privateKey --public $publicKey
    if ($LASTEXITCODE -ne 0) { throw 'Recovery key generation failed.' }
}
if (-not $existingSetup) {
    if (-not (Test-Path -LiteralPath $privateKey -PathType Leaf) -or -not (Test-Path -LiteralPath $publicKey -PathType Leaf)) { throw 'Recovery kit is incomplete.' }
    Set-PrivateAcl $privateKey
    Set-PrivateAcl $publicKey
}
$installedPublic = Join-Path $admin 'recovery-public.json'
if (-not $existingSetup) {
    if (-not (Test-Path -LiteralPath $installedPublic)) { Copy-Item -LiteralPath $publicKey -Destination $installedPublic }
    Set-PrivateAcl $installedPublic
}
$secret = Join-Path $admin 'secret'
if (-not $existingSetup -and -not (Test-Path -LiteralPath $secret)) {
    $bytes = [byte[]]::new(32)
    $rng = [Security.Cryptography.RandomNumberGenerator]::Create()
    try { $rng.GetBytes($bytes) } finally { $rng.Dispose() }
    [IO.File]::WriteAllBytes($secret, $bytes)
    [Array]::Clear($bytes, 0, $bytes.Length)
}
if (-not $existingSetup) { Set-PrivateAcl $secret }
$installedCLI = Join-Path $install 'sovrel.exe'
$agent = ScheduledTasks\Get-ScheduledTask -TaskPath '\' -TaskName 'SovrelAgent' -ErrorAction SilentlyContinue
$agentDisabled = Test-Path -LiteralPath (Join-Path $admin 'config.yaml.agent-disabled')
# Restart Manager can close the daemon while replacing the binaries. Resume
# only the existing, enabled system task. Never recreate it, approve a pending
# migration or promote a desktop-writable plan during an upgrade.
$waitForAgent = $false
if ($existingSetup -and -not $recover -and -not $agentDisabled -and
    $existingAgentTask -and $null -ne $agent -and $agent.State -eq 'Ready') {
    $expectedArgs = '--config "' + (Join-Path $admin 'config.yaml') + '" agent run --all'
    $systemAccount = ([Security.Principal.SecurityIdentifier]::new('S-1-5-18')).Translate([Security.Principal.NTAccount]).Value
    if ($agent.Principal.UserId -in @('S-1-5-18', 'SYSTEM', $systemAccount) -and
        $agent.Principal.LogonType -eq 'ServiceAccount' -and @($agent.Actions).Count -eq 1 -and
        $agent.Actions[0].CimClass.CimClassName -eq 'MSFT_TaskExecAction' -and
        $agent.Actions[0].Execute -eq $installedCLI -and $agent.Actions[0].Arguments -ceq $expectedArgs -and
        [string]::IsNullOrEmpty($agent.Actions[0].WorkingDirectory)) {
        & $installedCLI --config (Join-Path $admin 'config.yaml') plan list | Out-Null
        if ($LASTEXITCODE -eq 0) {
            ScheduledTasks\Start-ScheduledTask -TaskPath '\' -TaskName 'SovrelAgent'
            $waitForAgent = $true
        }
    }
}
if ($existingSetup -and -not $recover -and -not $agentDisabled -and -not $waitForAgent -and
    ($null -eq $agent -or $agent.State -ne 'Running')) {
    Write-Warning 'Existing backup plans require administrator review before use by the SYSTEM agent. After the current backup finishes, run sovrel agent disable and sovrel agent secure from an elevated terminal. Review the plan summary, restart Windows, then run sovrel agent enable --user root and sovrel agent status as administrator. Existing backup data is preserved.'
}
if (-not $recover -and -not $agentDisabled -and -not $existingSetup -and ($null -eq $agent -or $agent.State -eq 'Queued')) {
    if ($null -ne $agent -and $agent.State -eq 'Queued') {
        # Discard only the stalled scheduler registration. Plans and data stay in place.
        ScheduledTasks\Stop-ScheduledTask -TaskName 'SovrelAgent' -ErrorAction SilentlyContinue
        ScheduledTasks\Unregister-ScheduledTask -TaskName 'SovrelAgent' -Confirm:$false
    }
    & $installedCLI --config (Join-Path $admin 'config.yaml') agent enable --user root
    if ($LASTEXITCODE -ne 0) { throw 'The Sovrel backup agent could not be enabled.' }
    $waitForAgent = $true
}
if ($waitForAgent) {
    $deadline = [datetime]::UtcNow.AddSeconds(15)
    do {
        $agentState = (ScheduledTasks\Get-ScheduledTask -TaskPath '\' -TaskName 'SovrelAgent').State
        if ($agentState -eq 'Running') { break }
        Start-Sleep -Milliseconds 250
    } while ([datetime]::UtcNow -lt $deadline)
    if ($agentState -ne 'Running') {
        throw "The Sovrel backup agent did not start. Task Scheduler state: $agentState."
    }
}
$policy = "$installedCLI.update-policy"
$savedPolicy = Join-Path $install 'sovrel.saved-update-policy'
if (Test-Path -LiteralPath $savedPolicy -PathType Leaf) {
    if (Test-Path -LiteralPath $policy) {
        Remove-Item -LiteralPath $savedPolicy -Force
    } else {
        Move-Item -LiteralPath $savedPolicy -Destination $policy
    }
}
if (-not (Test-Path -LiteralPath $policy)) {
    & $installedCLI update --automatic-policy=stable
    if ($LASTEXITCODE -ne 0) { throw 'The Sovrel automatic update policy could not be initialized.' }
}
$updateAction = ScheduledTasks\New-ScheduledTaskAction -Execute $installedCLI -Argument 'update --scheduled' -WorkingDirectory $install
$updateTriggers = @(
    ScheduledTasks\New-ScheduledTaskTrigger -AtStartup
    foreach ($hour in @(3,7,11,15,19,23)) {
        ScheduledTasks\New-ScheduledTaskTrigger -Daily -At ([datetime]::Today.AddHours($hour)) -RandomDelay (New-TimeSpan -Minutes 2)
    }
)
$updateSettings = ScheduledTasks\New-ScheduledTaskSettingsSet -Disable -StartWhenAvailable -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -MultipleInstances IgnoreNew -ExecutionTimeLimit (New-TimeSpan -Minutes 20)
$updateAccount = ScheduledTasks\New-ScheduledTaskPrincipal -UserId 'S-1-5-18' -LogonType ServiceAccount -RunLevel Highest
ScheduledTasks\Register-ScheduledTask -TaskName 'SovrelUpdater' -Action $updateAction -Trigger $updateTriggers -Settings $updateSettings -Principal $updateAccount -Description 'Verify and install signed CRDF Sovrel updates' -Force:$existingUpdaterTask | Out-Null
if (-not (Test-TrustedTask 'SovrelUpdater')) { throw 'Sovrel updater task disappeared after registration.' }
ScheduledTasks\Enable-ScheduledTask -TaskName 'SovrelUpdater' | Out-Null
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
