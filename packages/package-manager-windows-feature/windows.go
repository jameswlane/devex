package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// windowsOS is what the plugin needs from Windows.
type windowsOS struct {
	// script runs a PowerShell script that reads input and reports one value.
	script func(ctx context.Context, script string, input, output any) error
	// run runs a program with the rights DevEx has. err is only set when the
	// program did not run.
	run func(ctx context.Context, name string, args ...string) (output string, code int, err error)
}

func newWindows() windowsOS { return windowsOS{script: runScript, run: runProgram} }

func powershell() string { return systemDirectory() + `\WindowsPowerShell\v1.0\powershell.exe` }
func wslProgram() string { return systemDirectory() + `\wsl.exe` }

// feature is an optional feature with the state DISM gives it. State is empty
// when this edition of Windows doesn't have the feature.
type feature struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

func (f feature) on() bool { return f.State == "Enabled" || f.State == "EnablePending" }

func (f feature) off() bool {
	return f.State == "Disabled" || f.State == "DisabledWithPayloadRemoved" || f.State == "DisablePending"
}

// windowsState is what Windows reports, without a change.
type windowsState struct {
	Features []feature `json:"features"`
	// Restart means that Windows waits for a restart, for whatever reason.
	Restart bool `json:"restart"`
	Build   int  `json:"build"`
	// Forbidden means that an organization policy turned WSL off.
	Forbidden bool `json:"forbidden"`
	// exact is false without administrator rights: Windows then shows a feature
	// that waits for a restart like a finished one.
	exact bool
}

// stateScript reads features. Windows refuses its DISM commands without
// administrator rights, also for reading.
const stateScript = `
$found = @{}
if ($request.elevated) {
	foreach ($item in @(Get-WindowsOptionalFeature -Online)) { $found[$item.FeatureName] = [string]$item.State }
} else {
	$states = @{ 1 = 'Enabled'; 2 = 'Disabled'; 3 = 'DisabledWithPayloadRemoved' }
	foreach ($item in @(Get-CimInstance -ClassName Win32_OptionalFeature)) {
		$state = $states[[int]$item.InstallState]
		if (-not $state) { $state = 'Unknown' }
		$found[$item.Name] = $state
	}
}
$policy = Get-ItemProperty -LiteralPath 'HKLM:\SOFTWARE\Policies\WSL' -ErrorAction SilentlyContinue
Send @{
	features = @(foreach ($name in $request.features) { @{ name = $name; state = [string]$found[$name] } })
	restart = [bool](Test-Path -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending')
	build = [Environment]::OSVersion.Version.Build
	forbidden = ($policy.AllowWSL -eq 0)
}
`

func (w windowsOS) read(ctx context.Context, names []string) (windowsState, error) {
	state := windowsState{exact: sdk.NewPrivilegeResolver().Elevated}
	if err := w.script(ctx, stateScript, map[string]any{"elevated": state.exact, "features": names}, &state); err != nil {
		return windowsState{}, fmt.Errorf("read the state of the Windows features: %w", err)
	}
	return state, nil
}

// readFeatures is read for features that must exist.
func (w windowsOS) readFeatures(ctx context.Context, names []string) (windowsState, error) {
	state, err := w.read(ctx, names)
	if err != nil {
		return windowsState{}, err
	}
	for _, f := range state.Features {
		switch {
		case f.State == "":
			return windowsState{}, fmt.Errorf("this edition of Windows has no optional feature named %s", f.Name)
		case !f.on() && !f.off():
			return windowsState{}, fmt.Errorf("Windows reports the state %q for %s, so DevEx leaves it alone", f.State, f.Name) //nolint:staticcheck // Starts with a name.
		}
	}
	return state, nil
}

// named returns the names of the features that match.
func (s windowsState) named(match func(feature) bool) []string {
	var names []string
	for _, f := range s.Features {
		if match(f) {
			names = append(names, f.Name)
		}
	}
	return names
}

// waits reports whether the features only work after a restart.
func (s windowsState) waits() bool {
	if !s.exact {
		return s.Restart
	}
	return slices.ContainsFunc(s.Features, func(f feature) bool { return strings.HasSuffix(f.State, "Pending") })
}

// switchArguments are the PowerShell arguments that turn these features on or
// off, except the ones that already are. A program started through the Windows
// prompt gets no environment and no output from DevEx, so the names are in the
// command, and the exit code says how it went: see switchResult. PSModulePath is
// reset, so that no module from the user's own folders gets administrator rights.
func switchArguments(on, offline bool, names []string) []string {
	verb, already := "Disable", "Disabled"
	if on {
		verb, already = "Enable", "Enabled"
	}
	limit := ""
	if on && offline {
		limit = " -LimitAccess"
	}
	return []string{"-NoProfile", "-NonInteractive", "-Command", `$env:PSModulePath = $PSHOME + '\Modules'; $code = ` + strconv.Itoa(switchDone) + `; $bit = 2; ` +
		`try { foreach ($name in '` + strings.Join(names, `', '`) + `') { ` +
		`$state = [string](Get-WindowsOptionalFeature -Online -FeatureName $name -ErrorAction Stop).State; ` +
		`if ($state -eq '` + verb + `Pending') { $code = $code -bor 1 } elseif ($state -ne '` + already + `') { ` +
		`if (` + verb + `-WindowsOptionalFeature -Online -NoRestart` + limit + ` -FeatureName $name -ErrorAction Stop -WarningAction SilentlyContinue | Where-Object { $_.RestartNeeded }) { $code = $code -bor 1 }; ` +
		`$code = $code -bor $bit }; $bit *= 2 ` +
		`} } catch { exit $_.Exception.HResult }; exit $code`}
}

// switchDone marks the exit code of a switch that worked. Bit 0 then means that
// Windows needs a restart, and bit n+1 that it switched feature n itself.
const switchDone = 1 << 28

// maxFeatures is how many features have a bit.
const maxFeatures = 16

func switchResult(code int, names []string) (changed []string, restart, ok bool) {
	if code>>(maxFeatures+1) != switchDone>>(maxFeatures+1) {
		return nil, false, false
	}
	for n, name := range names {
		if code&(2<<n) != 0 {
			changed = append(changed, name)
		}
	}
	return changed, code&1 != 0, true
}

// WSL needs Virtual Machine Platform, and on Windows 10 also the feature that
// has its own name.
const (
	machinePlatform = "VirtualMachinePlatform"
	linuxSubsystem  = "Microsoft-Windows-Subsystem-Linux"
	windows11       = 22000
)

// readWSL reports whether WSL is there, its version, and the state of the
// features it needs.
func (w windowsOS) readWSL(ctx context.Context) (installed bool, version string, state windowsState, err error) {
	installed, builtIn, version, err := w.wsl(ctx)
	if err != nil {
		return false, "", windowsState{}, err
	}
	state, err = w.read(ctx, []string{machinePlatform, linuxSubsystem})
	if builtIn {
		installed = slices.Contains(state.named(feature.on), linuxSubsystem)
	}
	if state.Build >= windows11 {
		state.Features = slices.DeleteFunc(state.Features, func(f feature) bool { return f.Name == linuxSubsystem })
	}
	return installed, version, state, err
}

var versionPattern = regexp.MustCompile(`[0-9]+(\.[0-9]+)+`)

// wsl looks for WSL. Windows has a wsl.exe that only offers to install it. The
// WSL built into older Windows versions is only there while its feature is on.
func (w windowsOS) wsl(ctx context.Context) (installed, builtIn bool, version string, err error) {
	output, code, err := w.run(ctx, wslProgram(), "--version")
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return false, false, "", nil
	case err != nil:
		return false, false, "", fmt.Errorf("look for WSL: %w", err)
	case code == 0:
		first, _, _ := strings.Cut(output, "\n")
		return true, false, versionPattern.FindString(first), nil
	}
	// Only an installed WSL names its error, such as Wsl/Service/0x8007274c. The
	// built-in one has no --version and exits with another code than 1.
	installed = strings.Contains(output, "Wsl/")
	return installed, !installed && code != 1, "", nil
}

// elevatedScript starts one program with administrator rights. Windows shows
// its own prompt, which names the program and who signed it. Start-Process
// would turn a declined prompt into an error without its code.
const elevatedScript = `
$start = New-Object Diagnostics.ProcessStartInfo $request.name, $request.arguments
$start.UseShellExecute = $true
$start.Verb = 'runas'
try {
	$process = [Diagnostics.Process]::Start($start)
} catch {
	$cause = $_.Exception
	while ($cause.InnerException) { $cause = $cause.InnerException }
	if ($cause -is [ComponentModel.Win32Exception] -and $cause.NativeErrorCode -eq 1223) {
		Send @{ declined = $true }
		return
	}
	throw
}
$null = $process.Handle
$process.WaitForExit()
Send @{ code = $process.ExitCode }
`

const (
	exitDeclined         = 1223
	exitRestartInitiated = 1641
	exitRestartRequired  = 3010
)

// change runs a program that changes Windows, and asks for administrator rights
// for that program only. Without them already, it can't read the program's
// output. what completes "DevEx needs administrator rights to".
func (w windowsOS) change(ctx context.Context, what, name string, args ...string) (code int, output string, err error) {
	if sdk.NewPrivilegeResolver().Elevated {
		if output, code, err = w.run(ctx, name, args...); err != nil {
			return 0, "", fmt.Errorf("%s: %w", what, err)
		}
		return code, output, nil
	}
	if sdk.IsUnattended(ctx) {
		return 0, "", sdk.NewAuthorizationRequiredError("DevEx needs administrator rights to "+what+", and this run can't ask for them; run this command in a terminal opened with Run as administrator", nil)
	}
	fmt.Fprintf(os.Stderr, "Windows asks for administrator rights to %s. Once you agree, stopping DevEx doesn't stop it.\n", what)
	var result struct {
		Code     int  `json:"code"`
		Declined bool `json:"declined"`
	}
	if err := w.script(ctx, elevatedScript, map[string]string{"name": name, "arguments": commandLine(args)}, &result); err != nil {
		if ctx.Err() != nil {
			// Without administrator rights DevEx can't stop it.
			return 0, "", fmt.Errorf("stopped waiting to %s, but it can still go on; DevEx won't undo it: %w", what, err)
		}
		return 0, "", fmt.Errorf("%s: %w", what, err)
	}
	if result.Declined {
		return 0, "", sdk.NewAuthorizationDeniedError("the Windows prompt for administrator rights was declined, so nothing was changed", exitDeclined, nil)
	}
	return result.Code, "", nil
}

// failure describes an exit code. Windows gives its own errors in hexadecimal.
func failure(code int, output string) string {
	reason := fmt.Sprintf("exit code %d", code)
	if code < 0 || code > 0xFFFF {
		reason = fmt.Sprintf("Windows error 0x%08X", uint32(code)) //nolint:gosec // The same 32 bits.
	}
	if output = strings.Join(strings.Fields(output), " "); output != "" {
		reason += ": " + output
	}
	return reason
}

// commandLine joins arguments the way Windows programs split them. None of them
// has a quotation mark or ends in a backslash.
func commandLine(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		if strings.Contains(arg, " ") {
			arg = `"` + arg + `"`
		}
		words[i] = arg
	}
	return strings.Join(words, " ")
}

// execute runs a program with the rights DevEx has. Windows never changes the
// rights of a running program.
func execute(ctx context.Context, env []string, name string, args ...string) (stdout, stderr string, err error) {
	scope := sdk.ScopeUser
	if sdk.NewPrivilegeResolver().Elevated {
		scope = sdk.ScopeSystem
	}
	var out, diagnostics bytes.Buffer
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: scope}, Name: name, Args: args, Env: env,
	}, sdk.OperationIO{Stdout: &out, Stderr: &diagnostics})
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return decode(out.Bytes()), decode(diagnostics.Bytes()), err
}

func runProgram(ctx context.Context, name string, args ...string) (output string, code int, err error) {
	stdout, stderr, err := execute(ctx, []string{"WSL_UTF8=1"}, name, args...)
	var exit sdk.NativeExitStatus
	if errors.As(err, &exit) {
		code, err = exit.ExitCode(), nil
	}
	return strings.TrimSpace(stdout + "\n" + stderr), code, err
}

// decode reads text in UTF-16, which the wsl.exe of Windows itself writes also
// when WSL_UTF8 is set.
func decode(data []byte) string {
	if !bytes.Contains(data, []byte{0}) {
		return string(data)
	}
	units := make([]uint16, len(data)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(data[2*i:])
	}
	return strings.TrimPrefix(string(utf16.Decode(units)), "\ufeff")
}

const scriptInput = "DEVEX_WINDOWS_FEATURE_INPUT"

// A script gets its input as JSON from the environment, so a name never becomes
// part of its text, and reports in Base64, because Windows PowerShell writes
// text in the console's code page. PSModulePath is reset because one inherited
// from PowerShell 7 lists modules that Windows PowerShell can't load.
const scriptStart = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$WarningPreference = 'SilentlyContinue'
$env:PSModulePath = $PSHOME + '\Modules'
function Send($value) {
	$json = ConvertTo-Json -InputObject $value -Compress -Depth 4
	[Console]::Out.WriteLine('DEVEX ' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($json)))
}
$request = ConvertFrom-Json -InputObject $env:` + scriptInput + `
`

func runScript(ctx context.Context, script string, input, output any) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	stdout, stderr, err := execute(ctx, []string{scriptInput + "=" + string(encoded)}, powershell(), "-NoProfile", "-NonInteractive", "-Command", scriptStart+script)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return sdk.QueryError("Windows PowerShell", stderr, err)
	}
	lines := bufio.NewScanner(strings.NewReader(stdout))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		if report, ok := strings.CutPrefix(lines.Text(), "DEVEX "); ok {
			data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(report))
			if err != nil {
				return fmt.Errorf("read the script's output: %w", err)
			}
			return json.Unmarshal(data, output)
		}
	}
	return errors.New("Windows PowerShell stopped before the end of the script") //nolint:staticcheck // Starts with a name.
}
