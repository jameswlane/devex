package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

const (
	psJSONPreamble = "$ProgressPreference = 'SilentlyContinue'\n[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false)\n"
	psUserRootLine = "$userRoot = Join-Path ([IO.Path]::GetDirectoryName($PROFILE.CurrentUserCurrentHost)) 'Modules'\n"
	// A prerelease has the same Version as its release.
	psFullVersion = "function Get-FullVersion($m) {\n" +
		"  $pre = ''\n" +
		"  if ($m.PrivateData -is [hashtable] -and $m.PrivateData.PSData -is [hashtable]) { $pre = ([string]$m.PrivateData.PSData.Prerelease).TrimStart('-') }\n" +
		"  if ($pre) { \"$($m.Version)-$pre\" } else { [string]$m.Version }\n" +
		"}\n"
)

var (
	psIdentifierPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	psVersionPattern    = regexp.MustCompile(`^\d+\.\d+(?:\.\d+){0,2}$`)
)

// psRunScript executes a PowerShell script in the selected edition and returns
// its stdout bytes. Tests replace it.
var psRunScript = func(ctx context.Context, ed powershell.Edition, script string) ([]byte, error) {
	cmd := powershell.Command(ctx, ed, script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	stopped := sdk.TrackCancellation(cmd)
	if err := cmd.Run(); err != nil {
		if stopped() {
			return nil, ctx.Err()
		}
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		if detail != "" {
			return stdout.Bytes(), fmt.Errorf("%w: %s", err, detail)
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func validatePSModuleName(name string) error {
	if !psIdentifierPattern.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid PowerShell module name %q: use letters, digits, dots, underscores, or hyphens without wildcards", name)
	}
	return nil
}

func validatePSVersion(version string) error {
	if !psVersionPattern.MatchString(version) {
		return fmt.Errorf("invalid PowerShell module version %q: use an exact numeric version such as 1.0.0", version)
	}
	return nil
}

func validatePSRepoName(repo string) error {
	if !psIdentifierPattern.MatchString(repo) || strings.Contains(repo, "..") {
		return fmt.Errorf("invalid PowerShell repository name %q: use letters, digits, dots, underscores, or hyphens without wildcards", repo)
	}
	return nil
}

// psJSONList decodes a PowerShell JSON value that may be null, a single item,
// or an array of items.
type psJSONList[T any] []T

func (l *psJSONList[T]) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	if trimmed[0] == '[' {
		var many []T
		if err := json.Unmarshal(trimmed, &many); err != nil {
			return err
		}
		*l = many
		return nil
	}
	var one T
	if err := json.Unmarshal(trimmed, &one); err != nil {
		return err
	}
	*l = []T{one}
	return nil
}

type psLocalModule struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Location string `json:"location"`
}

type psListModulesResp struct {
	UserRoot string                    `json:"user_root"`
	Modules  psJSONList[psLocalModule] `json:"modules"`
}

type psRepoCheckResp struct {
	NuGetOK            bool   `json:"nuget_ok"`
	RepoExists         bool   `json:"repo_exists"`
	InstallationPolicy string `json:"installation_policy"`
	SourceLocation     string `json:"source_location"`
}

type psFoundModule struct {
	Name              string             `json:"name"`
	Version           string             `json:"version"`
	Repository        string             `json:"repository"`
	SourceLocation    string             `json:"source_location"`
	PowerShellVersion string             `json:"powershell_version"`
	Dependencies      psJSONList[string] `json:"dependencies"`
}

type psFindModuleResp struct {
	Modules psJSONList[psFoundModule] `json:"modules"`
}

type psVerifyModuleResp struct {
	UserRoot  string                    `json:"user_root"`
	Installed psJSONList[psLocalModule] `json:"installed"`
	Available psJSONList[psLocalModule] `json:"available"`
}

func buildListModulesScript(names []string) (string, error) {
	quoted := make([]string, 0, len(names))
	for _, name := range names {
		if err := validatePSModuleName(name); err != nil {
			return "", err
		}
		quoted = append(quoted, powershell.Quote(name))
	}
	return psJSONPreamble + psUserRootLine + psFullVersion +
		"$names = @(" + strings.Join(quoted, ",") + ")\n" +
		"$mods = @(Get-Module -ListAvailable -Name $names -ErrorAction SilentlyContinue | ForEach-Object {\n" +
		"  @{ name = [string]$_.Name; version = Get-FullVersion $_; location = [string]$_.ModuleBase }\n" +
		"})\n" +
		"[Console]::WriteLine((@{ user_root = [string]$userRoot; modules = @($mods) } | ConvertTo-Json -Compress -Depth 4))\n", nil
}

// buildCheckRepoScript reads the trust from PowerShellGet's own file, because its
// cmdlets create that file and folders, and may contact the gallery. The install
// script asks PowerShellGet itself.
func buildCheckRepoScript(repo string) (string, error) {
	if err := validatePSRepoName(repo); err != nil {
		return "", err
	}
	// PowerShellGet registers PSGallery as untrusted when it has no file yet.
	return psJSONPreamble +
		"$ErrorActionPreference = 'Stop'\n" +
		"$name = " + powershell.Quote(repo) + "\n" +
		"$file = Join-Path $env:LOCALAPPDATA 'Microsoft\\Windows\\PowerShell\\PowerShellGet\\PSRepositories.xml'\n" +
		"$out = @{ nuget_ok = $false; repo_exists = ($name -eq 'PSGallery'); installation_policy = ''; source_location = '' }\n" +
		"if (Test-Path -LiteralPath $file) {\n" +
		"  $repo = @((Import-Clixml -LiteralPath $file).Values | Where-Object { $_.Name -eq $name })[0]\n" +
		"  $out.repo_exists = ($null -ne $repo)\n" +
		"  if ($repo) { $out.installation_policy = [string]$repo.InstallationPolicy; $out.source_location = [string]$repo.SourceLocation }\n" +
		"}\n" +
		"if ($out.installation_policy -eq 'Trusted') {\n" +
		"  $out.nuget_ok = @(Get-PackageProvider -ListAvailable -Name 'NuGet' -ErrorAction SilentlyContinue | Where-Object { [version]$_.Version -ge [version]'2.8.5.201' }).Count -gt 0\n" +
		"}\n" +
		"[Console]::WriteLine(($out | ConvertTo-Json -Compress -Depth 4))\n", nil
}

// withoutNewFolders removes the empty script folders that PowerShellGet creates
// when it loads, so that a dry run leaves nothing behind.
func withoutNewFolders(script string) string {
	return "$docs = [IO.Path]::GetDirectoryName($PROFILE.CurrentUserCurrentHost)\n" +
		"$new = @(foreach ($r in $docs, (Split-Path $docs), (Join-Path $env:ProgramFiles (Split-Path $docs -Leaf))) { \"$r\\Scripts\\InstalledScriptInfos\"; \"$r\\Scripts\"; $r }) | Where-Object { -not (Test-Path -LiteralPath $_) }\n" +
		"try {\n" + script + "} finally {\n" +
		"  foreach ($d in $new) { if ((Test-Path -LiteralPath $d) -and -not [IO.Directory]::GetFileSystemEntries($d)) { [IO.Directory]::Delete($d) } }\n" +
		"}\n"
}

func buildFindModuleScript(name, version, repo string) (string, error) {
	if err := validatePSModuleName(name); err != nil {
		return "", err
	}
	if version != "" {
		if err := validatePSVersion(version); err != nil {
			return "", err
		}
	}
	if err := validatePSRepoName(repo); err != nil {
		return "", err
	}
	var versionLine string
	if version != "" {
		versionLine = "$params['RequiredVersion'] = " + powershell.Quote(version) + "\n"
	}
	return psJSONPreamble +
		"$params = @{ Name = " + powershell.Quote(name) + "; Repository = " + powershell.Quote(repo) + "; IncludeDependencies = $true; ErrorAction = 'Stop' }\n" +
		versionLine +
		"$found = @(Find-Module @params | ForEach-Object {\n" +
		"  $psv = ''\n" +
		"  if ($_.AdditionalMetadata -and $_.AdditionalMetadata.PowerShellVersion) { $psv = [string]$_.AdditionalMetadata.PowerShellVersion }\n" +
		"  $deps = @()\n" +
		"  if ($_.Dependencies) {\n" +
		"    $deps = @($_.Dependencies | ForEach-Object {\n" +
		"      if ($_ -is [hashtable] -and $_.ContainsKey('Name')) { [string]$_['Name'] }\n" +
		"      elseif ($_.PSObject.Properties['Name']) { [string]$_.Name }\n" +
		"      else { [string]$_ }\n" +
		"    })\n" +
		"  }\n" +
		"  @{ name = [string]$_.Name; version = [string]$_.Version; repository = [string]$_.Repository; source_location = [string]$_.RepositorySourceLocation; powershell_version = $psv; dependencies = @($deps) }\n" +
		"})\n" +
		"[Console]::WriteLine((@{ modules = @($found) } | ConvertTo-Json -Compress -Depth 5))\n", nil
}

func buildInstallModuleScript(name, version, repo string) (string, error) {
	if err := validatePSModuleName(name); err != nil {
		return "", err
	}
	if err := validatePSVersion(version); err != nil {
		return "", err
	}
	if err := validatePSRepoName(repo); err != nil {
		return "", err
	}
	qName := powershell.Quote(name)
	qVersion := powershell.Quote(version)
	qRepo := powershell.Quote(repo)
	return "$ProgressPreference = 'SilentlyContinue'\n" +
		"$ErrorActionPreference = 'Stop'\n" +
		"$repo = Get-PSRepository -Name " + qRepo + " -ErrorAction Stop\n" +
		"if ([string]$repo.InstallationPolicy -ne 'Trusted') {\n" +
		"  throw ('Repository ' + " + qRepo + " + ' is not trusted (policy: ' + [string]$repo.InstallationPolicy + '). Run: Set-PSRepository -Name ' + " + qRepo + " + ' -InstallationPolicy Trusted. DevEx does not change repository trust.')\n" +
		"}\n" +
		"Install-Module -Name " + qName + " -RequiredVersion " + qVersion + " -Repository " + qRepo + " -Scope CurrentUser -ErrorAction Stop\n", nil
}

func buildVerifyModuleScript(name, version string) (string, error) {
	if err := validatePSModuleName(name); err != nil {
		return "", err
	}
	if err := validatePSVersion(version); err != nil {
		return "", err
	}
	qName := powershell.Quote(name)
	qVersion := powershell.Quote(version)
	return psJSONPreamble + psUserRootLine + psFullVersion +
		"$inst = @(Get-InstalledModule -Name " + qName + " -RequiredVersion " + qVersion + " -ErrorAction SilentlyContinue | ForEach-Object {\n" +
		"  @{ name = [string]$_.Name; version = [string]$_.Version; location = [string]$_.InstalledLocation }\n" +
		"})\n" +
		"$avail = @(Get-Module -ListAvailable -Name " + qName + " -ErrorAction SilentlyContinue | ForEach-Object {\n" +
		"  @{ name = [string]$_.Name; version = Get-FullVersion $_; location = [string]$_.ModuleBase }\n" +
		"})\n" +
		"[Console]::WriteLine((@{ user_root = [string]$userRoot; installed = @($inst); available = @($avail) } | ConvertTo-Json -Compress -Depth 4))\n", nil
}

func buildUninstallModuleScript(name, version string) (string, error) {
	if err := validatePSModuleName(name); err != nil {
		return "", err
	}
	if err := validatePSVersion(version); err != nil {
		return "", err
	}
	return "$ProgressPreference = 'SilentlyContinue'\n" +
		"$ErrorActionPreference = 'Stop'\n" +
		"Uninstall-Module -Name " + powershell.Quote(name) + " -RequiredVersion " + powershell.Quote(version) + " -ErrorAction Stop\n", nil
}

func isUnderUserRoot(location, userRoot string) bool {
	norm := func(p string) string {
		p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
		p = strings.TrimRight(p, "/")
		return strings.ToLower(p)
	}
	loc, root := norm(location), norm(userRoot)
	if loc == "" || root == "" {
		return false
	}
	return loc == root || strings.HasPrefix(loc, root+"/")
}

func hasCurrentUserModule(mods []psLocalModule, userRoot, name, version string) bool {
	for _, mod := range mods {
		if strings.EqualFold(mod.Name, name) && (version == "" || samePSVersion(mod.Version, version)) && isUnderUserRoot(mod.Location, userRoot) {
			return true
		}
	}
	return false
}

func hasInstalledModule(mods []psLocalModule, name, version string) (string, bool) {
	for _, mod := range mods {
		if strings.EqualFold(mod.Name, name) && (version == "" || samePSVersion(mod.Version, version)) {
			return mod.Version, true
		}
	}
	return "", false
}

// samePSVersion treats 1.0 and 1.0.0 as one version, as the gallery does, but
// not a prerelease and its release.
func samePSVersion(a, b string) bool {
	_, preA, _ := strings.Cut(a, "-")
	_, preB, _ := strings.Cut(b, "-")
	if !strings.EqualFold(preA, preB) {
		return false
	}
	up, errUp := psVersionAtLeast(a, b)
	down, errDown := psVersionAtLeast(b, a)
	return a == b || (errUp == nil && errDown == nil && up && down)
}

func decodePSJSON[T any](raw []byte) (T, error) {
	var out T
	trimmed := bytes.TrimSpace(raw)
	// Strip UTF-8 BOM if a host emitted one.
	trimmed = bytes.TrimPrefix(trimmed, []byte("\xef\xbb\xbf"))
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return out, fmt.Errorf("decode PowerShell JSON output: %w", err)
	}
	return out, nil
}
