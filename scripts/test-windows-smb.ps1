param(
    [string]$StoreExe = '',
    [string]$AppExe = ''
)

$ErrorActionPreference = 'Stop'

$user = "svrltest$PID"
$share = "svrl-$PID"
$readOnlyShare = "$share-ro"
$testTemp = if ($env:RUNNER_TEMP) { $env:RUNNER_TEMP } else { $env:TEMP }
$lab = Join-Path $testTemp ("sovrel-smb-" + $PID)
$createdUser = $false
$createdShare = $false
$createdReadOnlyShare = $false
New-Item -ItemType Directory -Path $lab -Force | Out-Null

try {
    $testPassword = [Guid]::NewGuid().ToString('N') + 'aA1!'
    $password = ConvertTo-SecureString $testPassword -AsPlainText -Force
    New-LocalUser -Name $user -Password $password -Description 'Disposable Sovrel SMB integration test' | Out-Null
    $createdUser = $true
    $principal = "$env:COMPUTERNAME\$user"
    & icacls.exe $lab /grant "${principal}:(OI)(CI)F" | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not grant temporary directory access' }
    New-SmbShare -Name $share -Path $lab -FullAccess $principal | Out-Null
    $createdShare = $true

    $env:SOVREL_TEST_SMB_SHARE = "//127.0.0.1/$share"
    $env:SOVREL_TEST_SMB_PORT = '445'
    $env:SOVREL_TEST_SMB_USER = $user
    $env:SOVREL_TEST_SMB_PASSWORD = $testPassword
    if ($StoreExe) {
        $localStoreExe = Join-Path $lab 'store.test.exe'
        Copy-Item -LiteralPath $StoreExe -Destination $localStoreExe
        & $localStoreExe '-test.run=^TestSMBIntegration$' '-test.v=true'
    } else {
        go test -mod=readonly -count=1 -run '^TestSMBIntegration$' ./internal/store
    }
    if ($LASTEXITCODE -ne 0) { throw 'SMB storage integration test failed' }
    if ($AppExe) {
        $localAppExe = Join-Path $lab 'app.test.exe'
        Copy-Item -LiteralPath $AppExe -Destination $localAppExe
        & $localAppExe '-test.run=^TestSMBBackupRestoreIntegration$' '-test.v=true'
    } else {
        go test -mod=readonly -count=1 -run '^TestSMBBackupRestoreIntegration$' ./internal/app
    }
    if ($LASTEXITCODE -ne 0) { throw 'SMB backup and restore integration test failed' }
    if (!$StoreExe -and !$AppExe) {
        New-Item -ItemType Directory -Path (Join-Path $lab 'Team Files\Windows') -Force | Out-Null
        New-SmbShare -Name $readOnlyShare -Path $lab -ReadAccess $principal | Out-Null
        $createdReadOnlyShare = $true
        $env:SOVREL_TEST_SMB_SHARE = "\\127.0.0.1\$share\Team Files\Windows\"
        $env:SOVREL_TEST_SMB_READ_ONLY = "\\127.0.0.1\$readOnlyShare"
        $env:SOVREL_TEST_SMB_USER = $principal
        go test -mod=readonly -count=1 -run '^(TestDesktopDestinationJourney|TestDesktopSMBDestinationFeedback)$/^(smb|wrong_password|unknown_share|read-only_backup_destination|read-only_recovery)$' ./cmd/sovrel-gui
        if ($LASTEXITCODE -ne 0) { throw 'SMB desktop journey failed' }
    }
} finally {
    if ($createdReadOnlyShare) { Remove-SmbShare -Name $readOnlyShare -Force -ErrorAction SilentlyContinue }
    if ($createdShare) { Remove-SmbShare -Name $share -Force -ErrorAction SilentlyContinue }
    if ($createdUser) { Remove-LocalUser -Name $user -ErrorAction SilentlyContinue }
    Remove-Item -LiteralPath $lab -Recurse -Force -ErrorAction SilentlyContinue
}
