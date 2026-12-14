$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
if (-not [Environment]::Is64BitProcess) { throw 'CRDF Sovrel setup requires native 64-bit PowerShell for its permission checks.' }

# Inno's RedirectionGuard can prevent Windows PowerShell from autoloading
# Microsoft.PowerShell.Security. The preflight must not depend on Get-Acl or
# other module cmdlets before it has validated the installation paths.
function Get-EntryAcl([string]$Path) {
    $attributes = [IO.File]::GetAttributes($Path)
    if (($attributes -band [IO.FileAttributes]::Directory) -ne 0) {
        return ([IO.DirectoryInfo]::new($Path)).GetAccessControl()
    }
    return ([IO.FileInfo]::new($Path)).GetAccessControl()
}

# Inno runs this before writing any file under {app}. An old installation
# owned by the desktop account cannot be repaired in-place safely: already
# open handles would retain their write rights until a full reboot.
$programFiles = [Environment]::GetFolderPath([Environment+SpecialFolder]::ProgramFiles)
if (-not $programFiles) { throw 'Windows did not report Program Files.' }
$windowsDir = [Environment]::GetFolderPath([Environment+SpecialFolder]::Windows)
if (-not $windowsDir) { throw 'Windows did not report its system directory.' }
$taskWriteRights = [Security.AccessControl.FileSystemRights]::WriteData -bor
    [Security.AccessControl.FileSystemRights]::AppendData -bor
    [Security.AccessControl.FileSystemRights]::WriteExtendedAttributes -bor
    [Security.AccessControl.FileSystemRights]::WriteAttributes -bor
    [Security.AccessControl.FileSystemRights]::Delete -bor
    [Security.AccessControl.FileSystemRights]::DeleteSubdirectoriesAndFiles -bor
    [Security.AccessControl.FileSystemRights]::ChangePermissions -bor
    [Security.AccessControl.FileSystemRights]::TakeOwnership
$programFilesAttributes = [IO.File]::GetAttributes($programFiles)
if (($programFilesAttributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
    ($programFilesAttributes -band [IO.FileAttributes]::Directory) -eq 0) {
    throw "Refusing an unsafe Program Files path: $programFiles"
}
$programFilesAcl = Get-EntryAcl $programFiles
$programFilesOwner = $programFilesAcl.GetOwner([Security.Principal.SecurityIdentifier]).Value
$trustedInstaller = 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464'
if ($programFilesOwner -notin @('S-1-5-18', 'S-1-5-32-544', $trustedInstaller)) {
    throw "Refusing a user-owned Program Files path: $programFiles"
}
foreach ($rule in $programFilesAcl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
    if ($rule.AccessControlType -ne [Security.AccessControl.AccessControlType]::Allow -or
        ($rule.PropagationFlags -band [Security.AccessControl.PropagationFlags]::InheritOnly) -ne 0 -or
        ($rule.FileSystemRights -band $taskWriteRights) -eq 0) { continue }
    $sid = $rule.IdentityReference.Value
    if ($sid -notin @('S-1-5-18', 'S-1-5-32-544', $trustedInstaller)) {
        throw "Refusing a user-writable Program Files path: $programFiles"
    }
}
$existingAgentTask = $false
foreach ($taskName in @('SovrelAgent', 'SovrelUpdater')) {
    $taskFile = [IO.Path]::Combine([IO.Path]::Combine($windowsDir, 'System32\Tasks'), $taskName)
    try { $taskAttributes = [IO.File]::GetAttributes($taskFile) }
    catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { continue }
    if ($taskName -eq 'SovrelAgent') { $existingAgentTask = $true }
    if (($taskAttributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
        ($taskAttributes -band [IO.FileAttributes]::Directory) -ne 0) {
        throw "Refusing an unsafe scheduled task path: $taskName"
    }
    $taskAcl = Get-EntryAcl $taskFile
    $taskOwner = $taskAcl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($taskOwner -notin @('S-1-5-18', 'S-1-5-32-544')) {
        throw "Refusing a user-owned scheduled task: $taskName"
    }
    foreach ($rule in $taskAcl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -eq [Security.AccessControl.AccessControlType]::Allow -and
            $rule.IdentityReference.Value -notin @('S-1-5-18', 'S-1-5-32-544') -and
            ($rule.FileSystemRights -band $taskWriteRights) -ne 0) {
            throw "Refusing a user-writable scheduled task: $taskName"
        }
    }
}
$programData = [Environment]::GetFolderPath([Environment+SpecialFolder]::CommonApplicationData)
if (-not $programData) { throw 'Windows did not report ProgramData.' }
$admin = [IO.Path]::Combine($programData, 'Sovrel')
function Test-TrustedProfileEntry([string]$Path) {
    try { $attributes = [IO.File]::GetAttributes($Path) }
    catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] { return $true }
    if (($attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) { return $false }
    $acl = Get-EntryAcl $Path
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544') -or -not $acl.AreAccessRulesProtected) { return $false }
    foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -eq [Security.AccessControl.AccessControlType]::Allow -and
            $rule.IdentityReference.Value -notin @('S-1-5-18', 'S-1-5-32-544')) { return $false }
    }
    return $true
}
$profileTrusted = Test-TrustedProfileEntry $admin
foreach ($name in @('config.yaml', 'vault.json', 'secret', 'recovery-public.json', 'cache', 'plans')) {
    if (-not (Test-TrustedProfileEntry ([IO.Path]::Combine($admin, $name)))) { $profileTrusted = $false }
}
$plans = [IO.Path]::Combine($admin, 'plans')
if ([IO.Directory]::Exists($plans)) {
    foreach ($plan in ([IO.DirectoryInfo]::new($plans)).EnumerateFileSystemInfos()) {
        if (-not (Test-TrustedProfileEntry $plan.FullName)) { $profileTrusted = $false }
        if ($plan -is [IO.DirectoryInfo] -and ($plan.Attributes -band [IO.FileAttributes]::ReparsePoint) -eq 0 -and
            -not (Test-TrustedProfileEntry ([IO.Path]::Combine($plan.FullName, 'config.yaml')))) { $profileTrusted = $false }
    }
}
if (-not $profileTrusted -and $existingAgentTask) {
    throw 'The existing Sovrel backup profile is writable by a desktop account while SovrelAgent is installed. Let any active backup finish, run the current sovrel agent disable, then install this update. Afterwards run sovrel agent secure, review its plan summary, restart Windows, and enable the agent as administrator.'
}
if (-not $profileTrusted) {
    [Console]::Error.WriteLine('WARNING: An existing backup profile needs administrator review after installation. Run sovrel agent secure, restart Windows, then enable the agent. The installer will not start the agent automatically.')
}
$install = [IO.Path]::Combine($programFiles, 'Sovrel')
try {
    $rootAttributes = [IO.File]::GetAttributes($install)
} catch [IO.FileNotFoundException], [IO.DirectoryNotFoundException] {
    # InitializeSetup runs before Inno extracts files. Create {app} with a
    # protected DACL atomically so another account cannot win the gap between
    # this check and extraction. An empty directory is harmless if setup is
    # cancelled before installation starts.
    $initialAcl = [Security.AccessControl.DirectorySecurity]::new()
    $initialAcl.SetSecurityDescriptorSddlForm('O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)')
    [void][IO.Directory]::CreateDirectory($install, $initialAcl)
    $rootAttributes = [IO.File]::GetAttributes($install)
}
if (($rootAttributes -band [IO.FileAttributes]::ReparsePoint) -ne 0 -or
    ($rootAttributes -band [IO.FileAttributes]::Directory) -eq 0) {
    throw "Refusing an existing Sovrel junction, link or non-directory: $install"
}

$writeRights = [Security.AccessControl.FileSystemRights]::WriteData -bor
    [Security.AccessControl.FileSystemRights]::AppendData -bor
    [Security.AccessControl.FileSystemRights]::WriteExtendedAttributes -bor
    [Security.AccessControl.FileSystemRights]::WriteAttributes -bor
    [Security.AccessControl.FileSystemRights]::Delete -bor
    [Security.AccessControl.FileSystemRights]::DeleteSubdirectoriesAndFiles -bor
    [Security.AccessControl.FileSystemRights]::ChangePermissions -bor
    [Security.AccessControl.FileSystemRights]::TakeOwnership
$entries = [Collections.Generic.List[object]]::new()
$pending = [Collections.Generic.Queue[string]]::new()
$pending.Enqueue($install)
while ($pending.Count -gt 0) {
    $directory = $pending.Dequeue()
    $parent = [IO.DirectoryInfo]::new($directory)
    $entries.Add($parent)
    if (($parent.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
        throw "Refusing an existing Sovrel junction or reparse point: $directory"
    }
    foreach ($child in ([IO.DirectoryInfo]::new($directory)).EnumerateFileSystemInfos()) {
        $entries.Add($child)
        if (($child.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
            throw "Refusing an existing Sovrel junction or reparse point: $($child.FullName)"
        }
        if ($child -is [IO.DirectoryInfo]) { $pending.Enqueue($child.FullName) }
    }
}
foreach ($entry in $entries) {
    if (($entry.Attributes -band [IO.FileAttributes]::ReparsePoint) -ne 0) {
        throw "Refusing an existing Sovrel junction or reparse point: $($entry.FullName)"
    }
    $acl = Get-EntryAcl $entry.FullName
    $owner = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($owner -notin @('S-1-5-18', 'S-1-5-32-544')) {
        throw "Existing Sovrel installation is owned by $owner. Finish active backups, remove the old application while preserving backup data, restart Windows, then install again."
    }
    if ($entry.FullName -eq $install -and -not $acl.AreAccessRulesProtected) {
        throw 'Existing Sovrel installation inherits permissions. Finish active backups, remove the old application while preserving backup data, restart Windows, then install again.'
    }
    foreach ($rule in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
        if ($rule.AccessControlType -ne [Security.AccessControl.AccessControlType]::Allow) { continue }
        $sid = $rule.IdentityReference.Value
        if ($sid -in @('S-1-5-18', 'S-1-5-32-544')) { continue }
        if ($sid -ne 'S-1-5-32-545' -or ($rule.FileSystemRights -band $writeRights) -ne 0) {
            throw "Existing Sovrel installation is writable by $sid. Finish active backups, remove the old application while preserving backup data, restart Windows, then install again."
        }
    }
}
