# Only for the disposable windows-latest runner in native-e2e.yml.
param([switch]$AsUser)

$ErrorActionPreference = 'Stop'
if ($env:GITHUB_ACTIONS -ne 'true' -or $env:DEVEX_E2E_NATIVE_SANDBOX -ne '1') {
    throw 'Refusing to create an account or install Scoop outside the native E2E job.'
}

if ($AsUser) {
    # Start-Process loads the new hive but passes on runneradmin's environment.
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $profileKey = "HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion\ProfileList\$($identity.User.Value)"
    $env:USERPROFILE = Get-ItemPropertyValue -LiteralPath $profileKey -Name ProfileImagePath
    $env:HOME = $env:USERPROFILE
    $env:LOCALAPPDATA = Join-Path $env:USERPROFILE 'AppData\Local'
    $env:APPDATA = Join-Path $env:USERPROFILE 'AppData\Roaming'
    $env:TEMP = Join-Path $env:LOCALAPPDATA 'Temp'
    $env:TMP = $env:TEMP
    $principal = [Security.Principal.WindowsPrincipal]::new($identity)
    if ($principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Scoop must run with a standard user token.'
    }
    New-Item -ItemType Directory -Force -Path $env:TEMP | Out-Null
    Write-Output "Running Scoop as $($identity.Name) in $env:USERPROFILE"
    $env:SCOOP = $env:SCOOP_GLOBAL = $env:SCOOP_CACHE = $env:XDG_CONFIG_HOME = $null
    # Retry the download only. Never repeat the installer or the tests.
    $installer = Join-Path $env:TEMP "install-scoop-$([guid]::NewGuid()).ps1"
    try {
        Invoke-WebRequest -Uri https://get.scoop.sh -OutFile $installer -MaximumRetryCount 2 -RetryIntervalSec 5
        $global:LASTEXITCODE = 0
        & $installer
        if ($LASTEXITCODE) { throw "Scoop's installer failed with exit code $LASTEXITCODE." }
    } finally {
        Remove-Item -LiteralPath $installer -ErrorAction Ignore
    }
    $shims = Join-Path $env:USERPROFILE 'scoop\shims'
    if (-not (Test-Path -LiteralPath "$shims\scoop.cmd")) {
        throw "Scoop did not create its shim in $shims."
    }
    $env:PATH = "$shims;$env:PATH"
    $suite = Join-Path (Split-Path $env:DEVEX_E2E_BINARY) 'native.exe'
    & $suite '-test.timeout=8m' '-test.v' '-ginkgo.v' '-ginkgo.label-filter=scoop' '-ginkgo.fail-on-empty'
    exit $LASTEXITCODE
}

$password = [Convert]::ToBase64String([Security.Cryptography.RandomNumberGenerator]::GetBytes(24)) + 'aA1!'
Write-Output "::add-mask::$password"
$secure = [Security.SecureString]::new()
foreach ($character in $password.ToCharArray()) { $secure.AppendChar($character) }
Remove-Variable password, character
$account = New-LocalUser -Name 'devex-scoop' -Password $secure
try {
    Add-LocalGroupMember -SID 'S-1-5-32-545' -Member $account # Users
    $credential = [PSCredential]::new("$env:COMPUTERNAME\$($account.Name)", $secure)
    $suiteDir = Join-Path $env:GITHUB_WORKSPACE 'apps\cli\test\e2e-native'
    $buildDir = Split-Path $env:DEVEX_E2E_BINARY
    $logs = New-Item -ItemType Directory -Path "$env:RUNNER_TEMP\scoop-logs"
    $sid = "*$($account.SID)"
    # The suite copies testdata into the new account's own writable TEMP.
    foreach ($path in @($env:GITHUB_WORKSPACE, $suiteDir, $PSCommandPath)) {
        icacls.exe $path /grant "$($sid):RX"
        if ($LASTEXITCODE) { throw "Cannot grant read access to $path" }
    }
    foreach ($path in @($buildDir, "$suiteDir\testdata")) {
        icacls.exe $path /grant "$($sid):(OI)(CI)RX"
        if ($LASTEXITCODE) { throw "Cannot grant read access to $path" }
    }
    icacls.exe $logs.FullName /grant "$($sid):(OI)(CI)M"
    if ($LASTEXITCODE) { throw 'Cannot grant access to the child output folder.' }
    $start = @{
        FilePath = "$PSHOME\pwsh.exe"
        ArgumentList = "-NoProfile -NonInteractive -ExecutionPolicy RemoteSigned -File ""$PSCommandPath"" -AsUser"
        WorkingDirectory = $suiteDir
        Environment = @{
            GITHUB_ACTIONS = $env:GITHUB_ACTIONS
            DEVEX_E2E_NATIVE_SANDBOX = $env:DEVEX_E2E_NATIVE_SANDBOX
            DEVEX_E2E_BINARY = $env:DEVEX_E2E_BINARY
            DEVEX_E2E_PLUGINS = $env:DEVEX_E2E_PLUGINS
        }
        Credential = $credential
        WindowStyle = 'Hidden'
        RedirectStandardOutput = "$logs\stdout.txt"
        RedirectStandardError = "$logs\stderr.txt"
    }
    $child = Start-Process @start -LoadUserProfile -PassThru
    $null = $child.Handle # without it, ExitCode stays empty
    if (-not $child.WaitForExit(9 * 60 * 1000)) {
        $child.Kill($true)
        throw 'The Scoop round trip did not finish within 9 minutes.'
    }
    $exitCode = $child.ExitCode
    if ($null -eq $exitCode) { throw 'The Scoop round trip returned no exit code.' }
    exit $exitCode
} finally {
    Get-Content -Path "$env:RUNNER_TEMP\scoop-logs\*.txt" -ErrorAction Continue
    Remove-LocalUser -SID $account.SID
}
