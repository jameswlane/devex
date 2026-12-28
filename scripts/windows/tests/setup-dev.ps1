#Requires -Version 5.1
# Run with:
#   powershell -NoProfile -File scripts/windows/tests/setup-dev.ps1
#   pwsh -NoProfile -File scripts/windows/tests/setup-dev.ps1
$ErrorActionPreference = 'Stop'

$scriptPath = Join-Path $PSScriptRoot '..\setup-dev.ps1'
$tokens = $null
$parseErrors = $null
$ast = [Management.Automation.Language.Parser]::ParseFile($scriptPath, [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count) {
    throw ($parseErrors | Out-String)
}

# Import only function definitions so tests never execute the script entry point.
foreach ($definition in $ast.FindAll({ param($node) $node -is [Management.Automation.Language.FunctionDefinitionAst] }, $false)) {
    Invoke-Expression $definition.Extent.Text
}

function Assert($Condition, $Message) {
    if (-not $Condition) {
        throw "Assertion failed: $Message"
    }
}

$tempDir = Join-Path ([IO.Path]::GetTempPath()) ('devex-setup-dev-test-' + [Guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tempDir | Out-Null

# Shared mock state reset before every test case.
$script:state = @{}
$script:calls = @{}
$script:messages = @()

function Reset-Mocks {
    $script:state = @{
        Commands       = @{ winget = $true; git = $true; pwsh = $true; wt = $true; mise = $true }
        IsAdmin        = $false
        Registry       = @{
            'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock\AllowDevelopmentWithoutDevLicense' = 1
            'HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem\LongPathsEnabled'                               = 1
        }
        RepoRoot       = $tempDir
        GitConfig      = @{
            'core.longpaths' = 'true'
            'core.symlinks'  = 'true'
            'core.autocrlf'  = 'true'
        }
        HasGitAttrs    = $true
        MiseExitCode   = 0
        MiseMissing    = @()
        MiseOutput     = ''
        WingetExitCode = 0
        GitSetExitCode = 0
        MiseFixCode    = 0
    }
    $script:calls = @{
        Winget   = New-Object System.Collections.ArrayList
        Registry = New-Object System.Collections.ArrayList
        GitSet   = New-Object System.Collections.ArrayList
        MiseFix  = New-Object System.Collections.ArrayList
    }
    $script:messages = New-Object System.Collections.ArrayList
}

function Write-SetupMessage {
    param([string]$Message)
    [void]$script:messages.Add($Message)
}

function Test-CommandExists {
    param([string]$Name)
    return [bool]$script:state.Commands[$Name]
}

function Test-IsAdministrator {
    return [bool]$script:state.IsAdmin
}

function Get-RegistryValue {
    param([string]$Path, [string]$Name)
    $key = "$Path\$Name"
    if ($script:state.Registry.ContainsKey($key)) {
        return $script:state.Registry[$key]
    }
    return $null
}

function Set-RegistryDword {
    param([string]$Path, [string]$Name, [int]$Value)
    [void]$script:calls.Registry.Add([pscustomobject]@{ Path = $Path; Name = $Name; Value = $Value })
    $script:state.Registry["$Path\$Name"] = $Value
}

function Invoke-WingetInstall {
    param([string]$Id)
    [void]$script:calls.Winget.Add($Id)
    if ($script:state.WingetExitCode -eq 0) {
        switch ($Id) {
            'Git.Git'                   { $script:state.Commands['git'] = $true }
            'Microsoft.PowerShell'      { $script:state.Commands['pwsh'] = $true }
            'Microsoft.WindowsTerminal' { $script:state.Commands['wt'] = $true }
            'jdx.mise'                  { $script:state.Commands['mise'] = $true }
        }
    }
    return $script:state.WingetExitCode
}

function Get-GitRepoRoot {
    if (-not (Test-CommandExists -Name 'git')) {
        return $null
    }
    return $script:state.RepoRoot
}

function Get-GitConfigValue {
    param([string]$RepoRoot, [string]$Key)
    if ($script:state.GitConfig.ContainsKey($Key)) {
        return $script:state.GitConfig[$Key]
    }
    return $null
}

function Set-GitConfigLocal {
    param([string]$RepoRoot, [string]$Key, [string]$Value)
    [void]$script:calls.GitSet.Add([pscustomobject]@{ RepoRoot = $RepoRoot; Key = $Key; Value = $Value })
    if ($script:state.GitSetExitCode -eq 0) {
        $script:state.GitConfig[$Key] = $Value
    }
    return $script:state.GitSetExitCode
}

function Test-RepoFile {
    param([string]$Path)
    if ($Path.EndsWith('.gitattributes')) {
        return [bool]$script:state.HasGitAttrs
    }
    return $false
}

function Get-MiseMissingTools {
    param([string]$RepoRoot)
    return [pscustomobject]@{
        ExitCode = $script:state.MiseExitCode
        Missing  = @($script:state.MiseMissing)
        Output   = $script:state.MiseOutput
    }
}

function Invoke-MiseTrustAndInstall {
    param([string]$RepoRoot)
    [void]$script:calls.MiseFix.Add($RepoRoot)
    if ($script:state.MiseFixCode -eq 0) {
        $script:state.MiseExitCode = 0
        $script:state.MiseMissing = @()
    }
    return $script:state.MiseFixCode
}

try {
    # 1. All checks OK (with .gitattributes handling core.autocrlf) -> exit 0
    Reset-Mocks
    $checks = Get-SetupChecks
    Assert ($checks.Count -eq 11) "Expected 11 checks inside repo, got $($checks.Count)"
    foreach ($c in $checks) {
        Assert ($c.Status -eq 'OK') "Expected $($c.Name) to be OK, got $($c.Status)"
    }
    $autocrlfCheck = $checks | Where-Object { $_.Name -eq 'git core.autocrlf' }
    Assert ($autocrlfCheck.Detail -like '*.gitattributes*') 'core.autocrlf OK detail mentions .gitattributes'
    $exitCode = Invoke-SetupDev
    Assert ($exitCode -eq 0) "All-OK run must exit 0, got $exitCode"
    Assert ($script:messages.Count -eq 11) 'Expected one output line per check'

    # 2. All non-repo checks MISSING / WARN -> exit 1
    Reset-Mocks
    $script:state.Commands = @{ winget = $false; git = $false; pwsh = $false; wt = $false; mise = $false }
    $script:state.Registry = @{}
    $checks = Get-SetupChecks
    $byName = @{}
    foreach ($c in $checks) { $byName[$c.Name] = $c }
    Assert ($byName['winget (App Installer)'].Status -eq 'MISSING') 'winget reports MISSING'
    Assert ($byName['winget (App Installer)'].Fix -like '*App Installer*') 'winget fix mentions App Installer'
    Assert ($byName['Git for Windows'].Status -eq 'MISSING') 'Git reports MISSING'
    Assert ($byName['PowerShell 7 (pwsh)'].Status -eq 'WARN') 'pwsh reports WARN'
    Assert ($byName['Windows Terminal (wt)'].Status -eq 'WARN') 'wt reports WARN'
    Assert ($byName['mise'].Status -eq 'MISSING') 'mise reports MISSING'
    Assert ($byName['Developer Mode'].Status -eq 'MISSING') 'Developer Mode reports MISSING'
    Assert ($byName['Win32 long paths'].Status -eq 'MISSING') 'Win32 long paths reports MISSING'
    Assert ($byName['mise toolchain'].Status -eq 'MISSING') 'mise toolchain reports MISSING when mise absent'
    Assert (-not $byName.ContainsKey('git core.longpaths')) 'Repo-local git checks skipped when git is missing'
    $exitCode = Invoke-SetupDev
    Assert ($exitCode -eq 1) "Missing required checks must exit 1, got $exitCode"

    # 3. Repo-local git checks and mise toolchain MISSING / WARN -> exit 1
    Reset-Mocks
    $script:state.HasGitAttrs = $false
    $script:state.GitConfig = @{
        'core.longpaths' = 'false'
        'core.symlinks'  = 'false'
        'core.autocrlf'  = 'true'
    }
    $script:state.MiseMissing = @('go', 'yamlfmt')
    $checks = Get-SetupChecks
    $byName = @{}
    foreach ($c in $checks) { $byName[$c.Name] = $c }
    Assert ($byName['git core.longpaths'].Status -eq 'MISSING') 'core.longpaths reports MISSING'
    Assert ($byName['git core.symlinks'].Status -eq 'WARN') 'core.symlinks reports WARN'
    Assert ($byName['git core.symlinks'].Fix -like '*no symlinks today*') 'core.symlinks notes repo tracks no symlinks today'
    Assert ($byName['git core.autocrlf'].Status -eq 'MISSING') 'core.autocrlf reports MISSING when no .gitattributes'
    Assert ($byName['mise toolchain'].Status -eq 'MISSING') 'mise toolchain reports MISSING when tools missing'
    Assert ($byName['mise toolchain'].Fix -like '*go, yamlfmt*') 'mise toolchain lists missing tools'
    $exitCode = Invoke-SetupDev
    Assert ($exitCode -eq 1) "Missing git/mise required checks must exit 1, got $exitCode"

    # 3b. mise non-zero exit code (e.g. untrusted config) reports MISSING
    Reset-Mocks
    $script:state.MiseExitCode = 1
    $script:state.MiseOutput = 'Config file is not trusted'
    $checks = Get-SetupChecks
    $miseToolCheck = $checks | Where-Object { $_.Name -eq 'mise toolchain' }
    Assert ($miseToolCheck.Status -eq 'MISSING') 'mise non-zero exit reports MISSING'

    # 3c. core.autocrlf=false without .gitattributes reports OK
    Reset-Mocks
    $script:state.HasGitAttrs = $false
    $script:state.GitConfig['core.autocrlf'] = 'false'
    $checks = Get-SetupChecks
    $autocrlfCheck = $checks | Where-Object { $_.Name -eq 'git core.autocrlf' }
    Assert ($autocrlfCheck.Status -eq 'OK') 'core.autocrlf=false without .gitattributes reports OK'

    # 4. Only recommended (WARN) checks failing -> exit 0
    Reset-Mocks
    $script:state.Commands['pwsh'] = $false
    $script:state.Commands['wt'] = $false
    $script:state.GitConfig['core.symlinks'] = 'false'
    $exitCode = Invoke-SetupDev
    Assert ($exitCode -eq 0) "WARN-only checks must exit 0, got $exitCode"

    # 5. Admin-only fixes skipped when not elevated
    Reset-Mocks
    $script:state.IsAdmin = $false
    $script:state.Registry = @{
        'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock\AllowDevelopmentWithoutDevLicense' = 0
        'HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem\LongPathsEnabled'                               = 0
    }
    $exitCode = Invoke-SetupDev -Fix
    Assert ($script:calls.Registry.Count -eq 0) 'Registry must not be touched when not elevated'
    Assert (($script:messages -join "`n") -like '*Administrator*') 'Skipped admin fixes must explain elevation is required'
    Assert ($exitCode -eq 1) "Still-missing admin checks must exit 1, got $exitCode"

    # 6. Admin-only fixes applied when elevated
    Reset-Mocks
    $script:state.IsAdmin = $true
    $script:state.Registry = @{
        'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock\AllowDevelopmentWithoutDevLicense' = 0
        'HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem\LongPathsEnabled'                               = 0
    }
    $exitCode = Invoke-SetupDev -Fix
    Assert ($script:calls.Registry.Count -eq 2) "Expected 2 registry writes when elevated, got $($script:calls.Registry.Count)"
    Assert ($script:calls.Registry[0].Path -eq 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock') 'Developer Mode key path'
    Assert ($script:calls.Registry[0].Name -eq 'AllowDevelopmentWithoutDevLicense' -and $script:calls.Registry[0].Value -eq 1) 'Developer Mode value'
    Assert ($script:calls.Registry[1].Path -eq 'HKLM:\SYSTEM\CurrentControlSet\Control\FileSystem') 'Long paths key path'
    Assert ($script:calls.Registry[1].Name -eq 'LongPathsEnabled' -and $script:calls.Registry[1].Value -eq 1) 'Long paths value'
    Assert ($exitCode -eq 0) "Elevated registry fixes should re-check to exit 0, got $exitCode"

    # 7. -Fix -WhatIf calls NO mutating function (even when elevated and every fixable check is missing)
    Reset-Mocks
    $script:state.IsAdmin = $true
    $script:state.Commands = @{ winget = $true; git = $true; pwsh = $false; wt = $false; mise = $true }
    $script:state.Registry = @{}
    $script:state.HasGitAttrs = $false
    $script:state.GitConfig = @{ 'core.longpaths' = 'false'; 'core.symlinks' = 'false'; 'core.autocrlf' = 'true' }
    $script:state.MiseMissing = @('go')
    $exitCode = Invoke-SetupDev -Fix -WhatIf
    Assert ($script:calls.Winget.Count -eq 0) '-Fix -WhatIf must not call Invoke-WingetInstall'
    Assert ($script:calls.Registry.Count -eq 0) '-Fix -WhatIf must not call Set-RegistryDword'
    Assert ($script:calls.GitSet.Count -eq 0) '-Fix -WhatIf must not call Set-GitConfigLocal'
    Assert ($script:calls.MiseFix.Count -eq 0) '-Fix -WhatIf must not call Invoke-MiseTrustAndInstall'
    Assert ($exitCode -eq 1) '-Fix -WhatIf leaves missing required checks failing with exit 1'

    # 8. -Fix calls the right winget IDs and reminds to open a new shell after mise
    Reset-Mocks
    $script:state.Commands = @{ winget = $true; git = $false; pwsh = $false; wt = $false; mise = $false }
    $exitCode = Invoke-SetupDev -Fix
    Assert (($script:calls.Winget -join ',') -ceq 'Git.Git,Microsoft.PowerShell,Microsoft.WindowsTerminal,jdx.mise') "Unexpected winget IDs: $($script:calls.Winget -join ',')"
    Assert (($script:messages -join "`n") -like '*new shell*') 'Installing mise must tell user to open a new shell'
    Assert ($exitCode -eq 0) "All winget fixes succeeded -> exit 0, got $exitCode"

    # 9. -Fix calls the right git config keys and mise trust/install
    Reset-Mocks
    $script:state.HasGitAttrs = $false
    $script:state.GitConfig = @{
        'core.longpaths' = 'false'
        'core.symlinks'  = 'false'
        'core.autocrlf'  = 'true'
    }
    $script:state.MiseMissing = @('go', 'task')
    $exitCode = Invoke-SetupDev -Fix
    $gitSummary = @($script:calls.GitSet | ForEach-Object { "$($_.Key)=$($_.Value)" }) -join ','
    Assert ($gitSummary -ceq 'core.longpaths=true,core.symlinks=true,core.autocrlf=false') "Unexpected git config calls: $gitSummary"
    Assert ($script:calls.MiseFix.Count -eq 1 -and $script:calls.MiseFix[0] -eq $tempDir) 'mise trust/install called at repo root'
    Assert ($exitCode -eq 0) "Git and mise fixes should re-check to exit 0, got $exitCode"

    # 10. -Fix skips winget installs cleanly when winget itself is missing
    Reset-Mocks
    $script:state.Commands = @{ winget = $false; git = $false; pwsh = $false; wt = $false; mise = $false }
    $exitCode = Invoke-SetupDev -Fix
    Assert ($script:calls.Winget.Count -eq 0) 'Must not invoke winget when winget is missing'
    Assert ($exitCode -eq 1) 'Missing winget must exit 1'

    # 11. Real Test-RepoFile works against temp directory without touching the repo
    $testFile = Join-Path $tempDir '.gitattributes'
    Set-Content -LiteralPath $testFile -Value '* text=auto eol=lf'
    $realTestRepoFile = ($ast.FindAll({
        param($node)
        $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Test-RepoFile'
    }, $false) | Select-Object -First 1).Extent.Text
    Invoke-Expression $realTestRepoFile
    Assert (Test-RepoFile -Path $testFile) 'Real Test-RepoFile returns true for existing file'
    Assert (-not (Test-RepoFile -Path (Join-Path $tempDir 'missing-file'))) 'Real Test-RepoFile returns false for missing file'

    # 12. Real fix helpers return only the exit code, even when the tool prints to stdout
    foreach ($helper in 'Invoke-WingetInstall', 'Set-GitConfigLocal', 'Invoke-MiseTrustAndInstall') {
        $definition = ($ast.FindAll({
            param($node)
            $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $helper
        }, $false) | Select-Object -First 1).Extent.Text
        Invoke-Expression $definition
    }
    function winget { Write-Output 'Found PowerShell [Microsoft.PowerShell]'; $global:LASTEXITCODE = 0 }
    function git { Write-Output 'git output'; $global:LASTEXITCODE = 0 }
    function mise { Write-Output 'mise output'; $global:LASTEXITCODE = 0 }
    foreach ($result in @(
        (Invoke-WingetInstall -Id 'Microsoft.PowerShell'),
        (Set-GitConfigLocal -RepoRoot $tempDir -Key 'core.longpaths' -Value 'true'),
        (Invoke-MiseTrustAndInstall -RepoRoot $tempDir)
    )) {
        Assert ($result -is [int] -and $result -eq 0) "Fix helper must return only exit code 0, got: $($result -join ' | ')"
    }
    function winget { Write-Output 'Installer failed'; $global:LASTEXITCODE = 7 }
    $result = Invoke-WingetInstall -Id 'Microsoft.PowerShell'
    Assert ($result -is [int] -and $result -eq 7) "Invoke-WingetInstall must return the failing exit code, got: $($result -join ' | ')"

    # 13. mise checks only project tools and installs only the missing ones after trust
    $script:miseCalls = New-Object System.Collections.ArrayList
    function mise { [void]$script:miseCalls.Add(($args -join ' ')); $global:LASTEXITCODE = 0 }
    $script:state.MiseMissing = @('go', 'pipx:yamllint')
    Assert ((Invoke-MiseTrustAndInstall -RepoRoot $tempDir) -eq 0) 'mise trust/install should succeed'
    $miseSummary = $script:miseCalls -join ' | '
    Assert ($miseSummary -ceq "-C $tempDir trust | -C $tempDir install go pipx:yamllint") "Unexpected mise calls: $miseSummary"
    $script:miseCalls.Clear()
    $script:state.MiseExitCode = 37
    $result = Invoke-MiseTrustAndInstall -RepoRoot $tempDir
    Assert ($result -eq 37) "A failed post-trust mise query must return its exit code, got: $result"
    Assert ($script:miseCalls.Count -eq 1) 'mise install must not run when the post-trust query fails'
    $script:state.MiseExitCode = 0
    $realMiseCheck = ($ast.FindAll({
        param($node)
        $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq 'Get-MiseMissingTools'
    }, $false) | Select-Object -First 1).Extent.Text
    Invoke-Expression $realMiseCheck
    $script:miseCalls.Clear()
    function mise { [void]$script:miseCalls.Add(($args -join ' ')); Write-Output 'node  24.1.0 (missing)  C:\proj\.mise.toml  24'; $global:LASTEXITCODE = 0 }
    $check = Get-MiseMissingTools -RepoRoot $tempDir
    Assert ($script:miseCalls[0] -ceq "-C $tempDir ls --current --no-global --missing --no-header") "Unexpected mise ls call: $($script:miseCalls[0])"
    Assert ((@($check.Missing) -join ',') -ceq 'node') "Unexpected missing tools: $($check.Missing -join ',')"

    # Subprocess tests invoke the real script entry point in a clean environment. A git hook sets
    # GIT_DIR, which would point both the fixtures and the script at the real repository.
    $savedGitEnv = @{}
    foreach ($item in @(Get-ChildItem -Path Env: | Where-Object { $_.Name -like 'GIT_*' })) {
        $savedGitEnv[$item.Name] = $item.Value
        # The environment can list the same name twice, and the first removal clears it.
        Remove-Item -Path ("Env:" + $item.Name) -ErrorAction SilentlyContinue
    }

    function Invoke-ChildPowerShell {
        param(
            [string]$FilePath,
            [string[]]$Arguments = @(),
            [string]$WorkingDirectory = $tempDir,
            [hashtable]$Environment = @{},
            [string[]]$RemoveEnvironment = @(),
            [string]$Executable = (Get-Process -Id $PID).Path
        )
        $psi = New-Object System.Diagnostics.ProcessStartInfo
        $psi.FileName = $Executable
        $psi.Arguments = "-NoProfile -ExecutionPolicy Bypass -File `"$FilePath`" $($Arguments -join ' ')"
        $psi.WorkingDirectory = $WorkingDirectory
        $psi.UseShellExecute = $false
        $psi.RedirectStandardOutput = $true
        $psi.RedirectStandardError = $false
        foreach ($key in $RemoveEnvironment) {
            foreach ($existing in @($psi.Environment.Keys)) {
                if ($existing -ieq $key) {
                    [void]$psi.Environment.Remove($existing)
                }
            }
        }
        foreach ($entry in $Environment.GetEnumerator()) {
            $psi.Environment[$entry.Key] = [string]$entry.Value
        }
        $proc = [System.Diagnostics.Process]::Start($psi)
        try {
            $stdoutTask = $proc.StandardOutput.ReadToEndAsync()
            if (-not $proc.WaitForExit(60000)) {
                try { $proc.Kill() } catch {}
                throw "Timed out waiting for child process: $Executable $($psi.Arguments)"
            }
            $proc.WaitForExit()
            $output = $stdoutTask.GetAwaiter().GetResult()
            return [pscustomobject]@{
                ExitCode = $proc.ExitCode
                Output   = $output
                Lines    = @($output -split "`r?`n")
            }
        } finally {
            $proc.Dispose()
        }
    }

    $realGit = (Get-Command -Name 'git' -CommandType Application -ErrorAction Stop | Select-Object -First 1).Source
    $realGitDir = Split-Path -Parent $realGit
    $system32Dir = Join-Path $env:SystemRoot 'System32'
    $emptyGitConfig = Join-Path $tempDir 'empty.gitconfig'
    Set-Content -LiteralPath $emptyGitConfig -Value '' -Encoding Ascii
    $env:GIT_CONFIG_NOSYSTEM = '1'
    $env:GIT_CONFIG_GLOBAL = $emptyGitConfig

    $stubDir = Join-Path $tempDir 'stubs'
    New-Item -ItemType Directory -Path $stubDir | Out-Null
    $stubLog = Join-Path $stubDir 'stub.log'
    Set-Content -LiteralPath (Join-Path $stubDir 'winget.cmd') -Encoding Ascii -Value @(
        '@echo off',
        '>> "%~dp0stub.log" echo winget %*',
        'exit /b 0'
    )
    Set-Content -LiteralPath (Join-Path $stubDir 'mise.cmd') -Encoding Ascii -Value @(
        '@echo off',
        '>> "%~dp0stub.log" echo mise %*',
        'if not defined DEVEX_TEST_MISE_MISSING exit /b 0',
        'echo %* | findstr /c:"--missing" >nul && echo go  1.0.0 (missing)',
        'exit /b 0'
    )
    foreach ($optTool in 'pwsh', 'wt') {
        Set-Content -LiteralPath (Join-Path $stubDir "$optTool.cmd") -Encoding Ascii -Value @(
            '@echo off',
            'exit /b 0'
        )
    }
    $stubPath = "$stubDir;$realGitDir;$system32Dir"
    $resolvedScriptPath = (Resolve-Path -LiteralPath $scriptPath).Path

    # 14. Subprocess read-only mode with no tools on PATH -> exit 1 and [MISSING] for winget and mise
    $resA = Invoke-ChildPowerShell -FilePath $resolvedScriptPath -WorkingDirectory $tempDir -Environment @{
        PATH = $system32Dir
    }
    Assert ($resA.ExitCode -eq 1) "Expected exit 1 when tools are missing, got $($resA.ExitCode)"
    Assert (@($resA.Lines | Where-Object { $_ -match '^\[MISSING\]\s+winget' }).Count -ge 1) "Expected [MISSING] winget line in output:`n$($resA.Output)"
    Assert (@($resA.Lines | Where-Object { $_ -match '^\[MISSING\]\s+mise\b' }).Count -ge 1) "Expected [MISSING] mise line in output:`n$($resA.Output)"

    # 15. Subprocess read-only mode with stubbed tools -> exit code follows whether any [MISSING] line exists
    $repoB = Join-Path $tempDir 'repo-b'
    & $realGit init --quiet $repoB | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "git init failed for $repoB" }
    & $realGit -C $repoB config --local core.longpaths true | Out-Null
    if ($LASTEXITCODE -ne 0) { throw "git config failed for $repoB" }
    Set-Content -LiteralPath (Join-Path $repoB '.gitattributes') -Value '* text=auto eol=lf' -Encoding Ascii
    $resB = Invoke-ChildPowerShell -FilePath $resolvedScriptPath -WorkingDirectory $repoB -Environment @{
        PATH = $stubPath
    } -RemoveEnvironment @('DEVEX_TEST_MISE_MISSING')
    $hasMissingB = (@($resB.Lines | Where-Object { $_.StartsWith('[MISSING]') }).Count -gt 0)
    $expectedExitB = if ($hasMissingB) { 1 } else { 0 }
    Assert ($resB.ExitCode -eq $expectedExitB) "Expected exit $expectedExitB (hasMissing=$hasMissingB), got $($resB.ExitCode)`n$($resB.Output)"

    # 16. Subprocess -Fix -WhatIf leaves .git/config untouched, logs no mutating stub calls, and exits 1
    $realIsAdmin = (New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    if ($realIsAdmin -and -not $env:CI) {
        # If -WhatIf ever broke, an elevated run would change this PC's real registry settings.
        Write-Host 'SKIP: elevated outside CI; skipping -Fix -WhatIf test.'
    } else {
        $repoC = Join-Path $tempDir 'repo-c'
        & $realGit init --quiet $repoC | Out-Null
        if ($LASTEXITCODE -ne 0) { throw "git init failed for $repoC" }
        & $realGit -C $repoC config --local core.longpaths false | Out-Null
        & $realGit -C $repoC config --local core.symlinks false | Out-Null
        $gitConfigPathC = Join-Path $repoC '.git\config'
        $configBefore = [Convert]::ToBase64String([IO.File]::ReadAllBytes($gitConfigPathC))
        Remove-Item -LiteralPath $stubLog -Force -ErrorAction SilentlyContinue
        $resC = Invoke-ChildPowerShell -FilePath $resolvedScriptPath -Arguments @('-Fix', '-WhatIf') -WorkingDirectory $repoC -Environment @{
            PATH                    = $stubPath
            DEVEX_TEST_MISE_MISSING = '1'
        }
        $configAfter = [Convert]::ToBase64String([IO.File]::ReadAllBytes($gitConfigPathC))
        Assert ($configBefore -ceq $configAfter) '-Fix -WhatIf must leave .git/config byte-for-byte unchanged'
        Assert ($resC.Output.Contains('"git config --local core.longpaths true"')) "Expected WhatIf output for core.longpaths:`n$($resC.Output)"
        $logLinesC = if (Test-Path -LiteralPath $stubLog) { @(Get-Content -LiteralPath $stubLog) } else { @() }
        Assert (@($logLinesC | Where-Object { $_ -match '^winget\b' }).Count -eq 0) "Stub log must not contain winget calls:`n$($logLinesC -join "`n")"
        Assert (@($logLinesC | Where-Object { $_ -match '^mise\b.*\b(trust|install)\b' }).Count -eq 0) "Stub log must not contain mise trust/install calls:`n$($logLinesC -join "`n")"
        Assert ($resC.ExitCode -eq 1) "Expected exit 1 from -Fix -WhatIf with missing checks, got $($resC.ExitCode)"
    }

    # 17. 32-bit PowerShell reads the 64-bit registry view via the real registry helpers
    $ps32 = Join-Path $env:SystemRoot 'SysWOW64\WindowsPowerShell\v1.0\powershell.exe'
    $realRegHelpers = @(
        foreach ($fnName in 'Get-HklmSubKeyPath', 'Get-RegistryValue', 'Set-RegistryDword') {
            $def = $ast.FindAll({
                param($node)
                $node -is [Management.Automation.Language.FunctionDefinitionAst] -and $node.Name -eq $fnName
            }, $false) | Select-Object -First 1
            if ($null -ne $def) { $def.Extent.Text }
        }
    ) -join "`r`n`r`n"

    if (-not (Test-Path -LiteralPath $ps32)) {
        Write-Host "SKIP: 32-bit Windows PowerShell not found at $ps32; skipping WOW64 registry read test."
    } else {
        $base64 = [Microsoft.Win32.RegistryKey]::OpenBaseKey('LocalMachine', 'Registry64')
        $base32 = [Microsoft.Win32.RegistryKey]::OpenBaseKey('LocalMachine', 'Registry32')
        try {
            $sub64 = $base64.OpenSubKey('SOFTWARE\Microsoft\Windows\CurrentVersion', $false)
            $sub32 = $base32.OpenSubKey('SOFTWARE\Microsoft\Windows\CurrentVersion', $false)
            try {
                $pf64 = $sub64.GetValue('ProgramFilesDir', $null)
                $pf32 = $sub32.GetValue('ProgramFilesDir', $null)
            } finally {
                if ($sub64) { $sub64.Dispose() }
                if ($sub32) { $sub32.Dispose() }
            }
        } finally {
            $base64.Dispose()
            $base32.Dispose()
        }
        Assert ($pf64 -and $pf32 -and $pf64 -ne $pf32) "Expected Registry64 ($pf64) and Registry32 ($pf32) ProgramFilesDir to differ"

        $regReadScript = Join-Path $tempDir 'reg-read-32.ps1'
        $regReadBody = @'
$ErrorActionPreference = 'Stop'
$val = Get-RegistryValue -Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion' -Name 'ProgramFilesDir'
if ($val -ne $env:DEVEX_TEST_EXPECTED_PF64) {
    throw "Expected 64-bit ProgramFilesDir '$($env:DEVEX_TEST_EXPECTED_PF64)', got '$val'"
}
$missingKey = Get-RegistryValue -Path ('HKLM:\SOFTWARE\DevExMissingKey-' + [Guid]::NewGuid().ToString('N')) -Name 'Missing'
if ($null -ne $missingKey) {
    throw "Expected null for missing key, got '$missingKey'"
}
$missingVal = Get-RegistryValue -Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion' -Name ('DevExMissingValue-' + [Guid]::NewGuid().ToString('N'))
if ($null -ne $missingVal) {
    throw "Expected null for missing value, got '$missingVal'"
}
$threw = $false
try {
    [void](Get-RegistryValue -Path 'HKCU:\Software\Microsoft' -Name 'Test')
} catch {
    $threw = $true
}
if (-not $threw) {
    throw 'Expected non-HKLM path to throw'
}
Write-Output "PF64=$val"
'@
        Set-Content -LiteralPath $regReadScript -Encoding Ascii -Value ($realRegHelpers + "`r`n`r`n" + $regReadBody)
        # Clear PSModulePath so 32-bit Windows PowerShell 5.1 does not inherit pwsh 7 module paths.
        $resD = Invoke-ChildPowerShell -Executable $ps32 -FilePath $regReadScript -WorkingDirectory $tempDir -Environment @{
            DEVEX_TEST_EXPECTED_PF64 = $pf64
        } -RemoveEnvironment @('PSModulePath')
        Assert ($resD.ExitCode -eq 0) "32-bit registry read test failed (exit $($resD.ExitCode)):`n$($resD.Output)"
        Assert ($resD.Lines -contains "PF64=$pf64") "32-bit child did not return 64-bit ProgramFilesDir:`n$($resD.Output)"
    }

    # 18. 32-bit PowerShell writes the 64-bit registry view via the real Set-RegistryDword (elevated only)
    if (-not $realIsAdmin) {
        Write-Host 'SKIP: not elevated; skipping 32-bit registry write test.'
    } elseif (-not (Test-Path -LiteralPath $ps32)) {
        Write-Host "SKIP: 32-bit Windows PowerShell not found at $ps32; skipping 32-bit registry write test."
    } else {
        $testSubKey = 'SOFTWARE\DevExSetupTest-' + [Guid]::NewGuid().ToString('N')
        $testRegPath = "HKLM:\$testSubKey"
        $regWriteScript = Join-Path $tempDir 'reg-write-32.ps1'
        $regWriteBody = @'
$ErrorActionPreference = 'Stop'
Set-RegistryDword -Path $env:DEVEX_TEST_REG_PATH -Name 'Probe' -Value 0
Set-RegistryDword -Path $env:DEVEX_TEST_REG_PATH -Name 'Probe' -Value 1
'@
        Set-Content -LiteralPath $regWriteScript -Encoding Ascii -Value ($realRegHelpers + "`r`n`r`n" + $regWriteBody)
        try {
            $resE = Invoke-ChildPowerShell -Executable $ps32 -FilePath $regWriteScript -WorkingDirectory $tempDir -Environment @{
                DEVEX_TEST_REG_PATH = $testRegPath
            } -RemoveEnvironment @('PSModulePath')
            Assert ($resE.ExitCode -eq 0) "32-bit registry write test failed (exit $($resE.ExitCode)):`n$($resE.Output)"

            $base64 = [Microsoft.Win32.RegistryKey]::OpenBaseKey('LocalMachine', 'Registry64')
            $base32 = [Microsoft.Win32.RegistryKey]::OpenBaseKey('LocalMachine', 'Registry32')
            try {
                $sub64 = $base64.OpenSubKey($testSubKey, $false)
                try {
                    Assert ($null -ne $sub64) "Expected key $testSubKey to exist in Registry64"
                    Assert ($sub64.GetValueKind('Probe') -eq [Microsoft.Win32.RegistryValueKind]::DWord) 'Expected Probe to be DWord'
                    Assert ([int]$sub64.GetValue('Probe', $null) -eq 1) 'Expected Probe to equal 1'
                } finally {
                    if ($sub64) { $sub64.Dispose() }
                }
                $sub32 = $base32.OpenSubKey($testSubKey, $false)
                try {
                    Assert ($null -eq $sub32) "Expected key $testSubKey not to exist in Registry32"
                } finally {
                    if ($sub32) { $sub32.Dispose() }
                }
            } finally {
                $base64.Dispose()
                $base32.Dispose()
            }
        } finally {
            foreach ($view in 'Registry64', 'Registry32') {
                $cleanupBase = [Microsoft.Win32.RegistryKey]::OpenBaseKey('LocalMachine', $view)
                try {
                    $cleanupBase.DeleteSubKeyTree($testSubKey, $false)
                } finally {
                    $cleanupBase.Dispose()
                }
            }
        }
    }

    Write-Host 'Windows dev setup tests passed.'
} finally {
    if ($savedGitEnv) {
        Remove-Item -Path Env:GIT_CONFIG_NOSYSTEM, Env:GIT_CONFIG_GLOBAL -ErrorAction SilentlyContinue
        foreach ($entry in $savedGitEnv.GetEnumerator()) {
            Set-Item -Path ("Env:" + $entry.Key) -Value $entry.Value
        }
    }
    Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
}
