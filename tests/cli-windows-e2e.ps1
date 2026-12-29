param(
    [Parameter(Mandatory = $true)][string]$Binary,
    [string]$Previous,
    [ValidateSet('aes-256-gcm','xchacha20-poly1305','off')]
    [string]$Encryption = 'xchacha20-poly1305'
)

$ErrorActionPreference = 'Stop'
$testRoot = Join-Path $env:TEMP ('SovrelCliE2E-' + [guid]::NewGuid().ToString('N'))
$candidate = $Binary
if ($Previous) { $Binary = $Previous }
New-Item -ItemType Directory -Path $testRoot | Out-Null
try {
    # A service account may inherit writable Users permissions from Windows Temp.
    # Restrict only this new test directory before creating keys or repositories.
    $currentSid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
    & icacls.exe $testRoot /inheritance:r /grant:r "*$($currentSid):(OI)(CI)(F)" '*S-1-5-18:(OI)(CI)(F)' '*S-1-5-32-544:(OI)(CI)(F)' | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Could not secure the test directory' }
    $source = Join-Path $testRoot 'source'
    $extra = Join-Path $testRoot 'extra'
    $repository = Join-Path $testRoot 'repository'
    New-Item -ItemType Directory -Force -Path $source, $extra, $repository | Out-Null
    [IO.File]::WriteAllText((Join-Path $source 'sample.txt'), "original`n")
    [IO.File]::WriteAllText((Join-Path $extra 'extra.txt'), "additional`n")
    $private = Join-Path $testRoot 'private.json'
    $public = Join-Path $testRoot 'public.json'
    & $Binary keygen --private $private --public $public | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'keygen failed' }
    $secret = Join-Path $testRoot 'secret'
    [IO.File]::WriteAllText($secret, "Disposable Windows test phrase with sufficient length`n")
    $config = Join-Path $testRoot 'config.yaml'
    $yamlPath = { param($path) $path.Replace('\', '/') }
    @"
host: windows-e2e
repository:
  local_path: $(& $yamlPath $repository)
  prefix: sovrel/windows-e2e
cache_dir: $(& $yamlPath (Join-Path $testRoot 'cache'))
local_vault: $(& $yamlPath (Join-Path $testRoot 'vault.json'))
secret_file: $(& $yamlPath $secret)
secret_mode: phrase
recovery_public_key: $(& $yamlPath $public)
encryption: $Encryption
retention_days: 30
backups:
  - name: source
    path: $(& $yamlPath $source)
"@ | Set-Content -Encoding utf8 $config
    foreach ($privatePath in @($secret, $config)) {
        & icacls.exe $privatePath /inheritance:r /grant:r "*$($currentSid):(F)" '*S-1-5-18:(F)' '*S-1-5-32-544:(F)' | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "Could not secure $privatePath" }
    }
    function Invoke-Sovrel {
        param([string[]]$Arguments)
        & $Binary --config $config @Arguments
        if ($LASTEXITCODE -ne 0) { throw "Sovrel failed: $($Arguments -join ' ')" }
    }
    Invoke-Sovrel @('init') | Out-Null
    Invoke-Sovrel @('backup', '--all', '--dry-run') | Out-Null
    Invoke-Sovrel @('backup', '--all') | Out-Null
    $first = (Invoke-Sovrel @('snapshots') | Select-Object -First 1).Split("`t")[0]
    if (-not $first) { throw 'missing first snapshot' }
    $Binary = $candidate
    Invoke-Sovrel @('verify', '--full', '--restore-drill') | Out-Null
    $firstRestore = Join-Path $testRoot 'first-restore'
    Invoke-Sovrel @('restore', $first, '--to', $firstRestore) | Out-Null
    if ((Get-Content -Raw (Join-Path $firstRestore 'source/sample.txt')) -ne "original`n") { throw 'first restore mismatch' }

    [IO.File]::WriteAllText((Join-Path $source 'sample.txt'), "revised`n")
    Invoke-Sovrel @('backup', 'files', '--path', $extra, '--name', 'extra', '--configure') | Out-Null
    Invoke-Sovrel @('backup', '--all') | Out-Null
    if ($Previous) {
        $Binary = $Previous
        Invoke-Sovrel @('verify', '--full') | Out-Null
    }
    $sourceRestore = Join-Path $testRoot 'source-restore'
    $extraRestore = Join-Path $testRoot 'extra-restore'
    Invoke-Sovrel @('restore', 'files', '--name', 'source', '--path', $sourceRestore, '--latest') | Out-Null
    Invoke-Sovrel @('restore', 'files', '--name', 'extra', '--path', $extraRestore, '--latest') | Out-Null
    if ((Get-Content -Raw (Join-Path $sourceRestore 'source/sample.txt')) -ne "revised`n") { throw 'source restore mismatch' }
    if ((Get-Content -Raw (Join-Path $extraRestore 'extra/extra.txt')) -ne "additional`n") { throw 'extra restore mismatch' }
    $Binary = $candidate
    Invoke-Sovrel @('prune', '--dry-run') | Out-Null
    Invoke-Sovrel @('verify', '--full') | Out-Null
    Invoke-Sovrel @('prune', '--apply') | Out-Null
    Invoke-Sovrel @('verify', '--full') | Out-Null
    Invoke-Sovrel @('status') | Out-Null
    Invoke-Sovrel @('backup', 'list') | Out-Null
    Invoke-Sovrel @('agent', 'status') | Out-Null
    Invoke-Sovrel @('delete', 'files', '--name', 'extra') | Out-Null
    if ((Invoke-Sovrel @('backup', 'list')) -match '(?m)^extra\s') { throw 'removed source is still configured' }
    Write-Output 'PASS: Windows CLI dry run, round trip, versioned restore, full verify, source add/remove, prune, status'
} finally {
    Remove-Item -LiteralPath $testRoot -Recurse -Force -ErrorAction SilentlyContinue
}
