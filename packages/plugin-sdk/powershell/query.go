package powershell

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// Use only ASCII on stdout. Even ConvertTo-Json can require a module that
// AllSigned prevents PowerShell from importing.
const probe = `
$p = $PROFILE.CurrentUserCurrentHost
$policy = ''
$group = 'no'
$status = 'ok'
try {
    $policy = (Get-ExecutionPolicy -ErrorAction Stop).ToString()
    foreach ($scope in 'MachinePolicy','UserPolicy') {
        if ((Get-ExecutionPolicy -Scope $scope -ErrorAction Stop) -ne 'Undefined') { $group = 'yes' }
    }
} catch { $policy = '' }
if ($policy -and $policy -notin 'Restricted','AllSigned' -and [IO.File]::Exists($p)) {
    try {
        # -Name takes wildcards, and a directory name can hold a bracket.
        Push-Location -LiteralPath ([IO.Path]::GetDirectoryName($p)) -ErrorAction Stop
        try { $script = Get-Command -Name ('.\' + [IO.Path]::GetFileName($p)) -CommandType ExternalScript -ErrorAction Stop }
        finally { Pop-Location }
        if ($null -eq $script.ScriptBlock) { $status = 'blocked' }
    } catch { $status = 'blocked' }
    if ($status -eq 'blocked') {
        $errors = $null
        $null = [System.Management.Automation.Language.Parser]::ParseFile($p,[ref]$null,[ref]$errors)
        if (@($errors | Where-Object { $_.ErrorId -ne 'FileReadError' }).Count) { $status = 'syntax' }
    }
}
$codes = [int[]]$p.ToCharArray() -join ','
[Console]::WriteLine(($PSVersionTable.PSVersion.ToString(),$codes,$policy,$group,$status -join '|'))
`

func ask(ctx context.Context, e Edition) (Edition, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	output, err := Command(ctx, e, probe).Output()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
	}
	if err != nil {
		return Edition{}, fmt.Errorf("query %s: %w", e.Name, err)
	}
	result, err := parse(e.Program, string(output))
	if err != nil {
		return Edition{}, fmt.Errorf("query %s: %w", e.Name, err)
	}
	return result, nil
}

func parse(program, output string) (Edition, error) {
	fields := strings.Split(strings.TrimSpace(output), "|")
	if len(fields) != 5 || (fields[3] != "yes" && fields[3] != "no") {
		return Edition{}, fmt.Errorf("invalid PowerShell query response")
	}
	e := Edition{Program: program, Version: fields[0], Policy: fields[2]}
	major, _, _ := strings.Cut(e.Version, ".")
	number, _ := strconv.Atoi(major)
	switch {
	case number >= 7:
		e.Name, e.Core = "PowerShell "+major, true
	case strings.HasPrefix(e.Version, "5.1."):
		e.Name = desktopName
	default:
		return Edition{}, fmt.Errorf("unsupported PowerShell version %q", e.Version)
	}
	var err error
	e.Profile, err = profilePath(fields[1])
	if err != nil {
		return Edition{}, err
	}
	e.Blocked, err = blocked(e, fields[3] == "yes", fields[4])
	return e, err
}

func profilePath(codes string) (string, error) {
	parts := strings.Split(codes, ",")
	units := make([]uint16, len(parts))
	for i, code := range parts {
		n, err := strconv.ParseUint(code, 10, 16)
		if err != nil || n == 0 {
			return "", fmt.Errorf("invalid PowerShell profile character")
		}
		units[i] = uint16(n)
	}
	path := string(utf16.Decode(units))
	if !slices.Equal(units, utf16.Encode([]rune(path))) || !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".ps1") {
		return "", fmt.Errorf("expected an absolute .ps1 profile path, got %q", path)
	}
	return path, nil
}

func blocked(e Edition, group bool, status string) (string, error) {
	policy := e.Policy
	if policy == "" {
		policy = "unreadable"
	}
	reason := "PowerShell execution policy " + policy
	switch policy {
	case "Restricted", "AllSigned", "unreadable":
		if group {
			return reason + " is set by Group Policy. Contact your administrator. DevEx does not change execution policy.", nil
		}
		return reason + " prevents loading the managed profile. Review Get-ExecutionPolicy -List before running Set-ExecutionPolicy -Scope CurrentUser RemoteSigned. DevEx does not change execution policy.", nil
	}
	switch status {
	case "ok":
		return "", nil
	case "syntax":
		return reason + " allows local scripts. Fix the syntax error in " + e.Profile + " before loading the profile.", nil
	case "blocked":
		marked, err := Downloaded(e.Profile)
		if err != nil {
			return "", err
		}
		if marked {
			return reason + " blocks the downloaded profile. DevEx does not unblock it. After reviewing it, run Unblock-File -LiteralPath " + Quote(e.Profile), nil
		}
		return "PowerShell could not load " + e.Profile + " under " + policy + ". Check Get-ExecutionPolicy -List and profile permissions. DevEx does not change execution policy.", nil
	default:
		return "", fmt.Errorf("invalid PowerShell profile status %q", status)
	}
}
