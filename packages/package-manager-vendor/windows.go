package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// windowsOS runs .exe and .msi installers.
type windowsOS struct {
	// products reads the Installed apps list.
	products func() ([]product, error)
	// script runs a PowerShell script that reads input and reports one value.
	script func(ctx context.Context, script string, input, output any) error
}

func newWindows() windowsOS { return windowsOS{products: installedProducts, script: runScript} }

// product is one entry of the Installed apps list.
type product struct {
	key            string
	name           string
	version        string
	uninstall      string
	quietUninstall string
	msi            bool
	scope          sdk.OperationScope
}

func (w windowsOS) find(_ context.Context, item VendorItem) (*installation, error) {
	products, err := w.products()
	if err != nil {
		return nil, fmt.Errorf("read the Installed apps list: %w", err)
	}
	var found *installation
	for _, entry := range products {
		if !strings.EqualFold(entry.key, item.Product) && !strings.EqualFold(entry.name, item.Product) {
			continue
		}
		if found != nil && found.product.scope != entry.scope {
			return nil, fmt.Errorf("%s is installed twice, for this account and for all users; remove one in Settings > Apps > Installed apps", item.Product)
		}
		if found != nil && !strings.EqualFold(found.product.key, entry.key) {
			return nil, fmt.Errorf("%s names more than one application in the Installed apps list: %s and %s; set product to the one that is meant", item.Product, found.product.key, entry.key)
		}
		found = &installation{version: entry.version, product: entry}
	}
	return found, nil
}

func (w windowsOS) scope(_ VendorItem, requested sdk.OperationScope) (sdk.OperationScope, string) {
	if requested == sdk.ScopeSystem {
		return sdk.ScopeSystem, "it installs for every user of this PC"
	}
	return sdk.ScopeUser, ""
}

// ready refuses work that can't get the rights it needs, before a download.
func (w windowsOS) ready(ctx context.Context, item VendorItem, found *installation, scope sdk.OperationScope) error {
	if found != nil && found.product.scope != scope {
		who := "for this account only"
		if found.product.scope == sdk.ScopeSystem {
			who = "for all users"
		}
		return fmt.Errorf("%s is installed %s; set scope: %s on its catalog entry to change it", item.Product, who, found.product.scope)
	}
	elevated := sdk.NewPrivilegeResolver().Elevated
	if scope == sdk.ScopeUser && elevated {
		return sdk.NewAuthorizationRequiredError(item.name()+" installs for your account; run this command in a terminal without administrator rights", nil)
	}
	if scope == sdk.ScopeSystem && !elevated && sdk.IsUnattended(ctx) {
		return sdk.NewAuthorizationRequiredError(item.name()+" needs administrator rights and this run can't ask for them; run this command in a terminal opened with Run as administrator", nil)
	}
	return nil
}

func (w windowsOS) signedBy(item VendorItem) string {
	return "a valid signature by " + item.Publisher
}

// signatureScript reports who signed a file, and the version it holds. An .msi
// file keeps its version in a table instead of in the file's properties.
const signatureScript = `
$signature = Get-AuthenticodeSignature -LiteralPath $request.path
$certificate = ''
if ($signature.SignerCertificate) { $certificate = [Convert]::ToBase64String($signature.SignerCertificate.RawData) }
$version = ''
if ($request.msi) {
	$installer = New-Object -ComObject WindowsInstaller.Installer
	$call = [Reflection.BindingFlags]::InvokeMethod
	$database = $installer.GetType().InvokeMember('OpenDatabase', $call, $null, $installer, @([string]$request.path, 0))
	$view = $database.GetType().InvokeMember('OpenView', $call, $null, $database, @("SELECT Value FROM Property WHERE Property = 'ProductVersion'"))
	[void]$view.GetType().InvokeMember('Execute', $call, $null, $view, $null)
	$row = $view.GetType().InvokeMember('Fetch', $call, $null, $view, $null)
	if ($row) { $version = $row.GetType().InvokeMember('StringData', [Reflection.BindingFlags]::GetProperty, $null, $row, @(1)) }
} else {
	$version = (Get-Item -LiteralPath $request.path).VersionInfo.ProductVersion
}
Send @{ status = [string]$signature.Status; certificate = $certificate; version = [string]$version }
`

type signature struct {
	Status      string `json:"status"`
	Certificate []byte `json:"certificate"`
	Version     string `json:"version"`
}

func (w windowsOS) open(ctx context.Context, item VendorItem, file, checksum string) (*artifact, error) {
	// From here until the installer ends, no other program can change the file.
	lock, err := lockFile(file)
	if err != nil {
		return nil, err
	}
	opened := &artifact{path: file, close: func() { _ = lock.Close() }}
	var signed signature
	if err = unchanged(file, checksum); err != nil {
		// Another program changed the file before it was locked.
	} else if err = w.script(ctx, signatureScript, map[string]any{"path": file, "msi": item.kind() == ".msi"}, &signed); err != nil {
		err = fmt.Errorf("check the signature of the download for %s: %w", item.name(), err)
	} else if problem := signed.problem(item.Publisher); problem != "" {
		err = fmt.Errorf("nothing was installed: the download for %s %s", item.name(), problem)
	}
	if err != nil {
		opened.close()
		return nil, err
	}
	opened.version = strings.TrimSpace(signed.Version)
	return opened, nil
}

// problem says why Windows or DevEx doesn't trust a signature, or returns "".
func (s signature) problem(publisher string) string {
	if s.Status != "Valid" {
		return fmt.Sprintf("has no valid signature (Windows reports %s)", s.Status)
	}
	certificate, err := x509.ParseCertificate(s.Certificate)
	if err != nil {
		return fmt.Sprintf("has a signature DevEx can't read: %v", err)
	}
	if organization := certificate.Subject.Organization; !slices.Equal(organization, []string{publisher}) {
		return fmt.Sprintf("is signed by %q, not by %q", strings.Join(organization, ", "), publisher)
	}
	return ""
}

func msiexec() string { return systemDirectory() + `\msiexec.exe` }

func (w windowsOS) install(ctx context.Context, item VendorItem, file *artifact, scope sdk.OperationScope) (restart bool, err error) {
	if scope == sdk.ScopeSystem && !sdk.NewPrivilegeResolver().Elevated {
		// Said now, because nothing can be said once DevEx was stopped.
		fmt.Fprintf(os.Stderr, "The installer for %s runs from %s. DevEx deletes it afterwards.\n", item.name(), filepath.Dir(file.path))
	}
	args := item.installerArgs(file.replaces != nil)
	if item.kind() == ".msi" {
		return w.run(ctx, item, scope, msiexec(), append(msiInstall(file.path, scope), args...), nil)
	}
	return w.run(ctx, item, scope, file.path, args, nil)
}

func (i VendorItem) installerArgs(upgrade bool) []string {
	if upgrade && i.UpgradeArgs != nil {
		return i.UpgradeArgs
	}
	return i.InstallArgs
}

func msiInstall(file string, scope sdk.OperationScope) []string {
	args := []string{"/i", file, "/qn", "/norestart"}
	if scope == sdk.ScopeSystem {
		return append(args, "ALLUSERS=1")
	}
	return append(args, "ALLUSERS=2", "MSIINSTALLPERUSER=1")
}

func msiRemove(key string) []string {
	return []string{"/x", key, "/qn", "/norestart"}
}

// Show switches and the two verbs, never a value such as a custom MSI property
// or a path.
var (
	publicSwitch   = regexp.MustCompile("^((/|--?)[a-zA-Z][a-zA-Z0-9-]*|install|uninstall)$")
	switchWithText = regexp.MustCompile("^((/|--?)[a-zA-Z][a-zA-Z0-9-]*=).")
)

func shownArgument(arg string) string {
	if publicSwitch.MatchString(arg) {
		return arg
	}
	if match := switchWithText.FindStringSubmatch(arg); match != nil {
		return match[1] + "<hidden>"
	}
	return "<hidden>"
}

func windowsPreview(item VendorItem, command string, found *installation, scope sdk.OperationScope) string {
	program, args := "installer", item.installerArgs(command == sdk.CommandUpgrade)
	var msi []string
	if command == sdk.CommandUninstall {
		program, args = "uninstaller", item.UninstallArgs
		if found.product.msi && productCode.MatchString(found.product.key) {
			msi = msiRemove(found.product.key)
		}
	} else if item.kind() == ".msi" {
		msi = msiInstall("<download>", scope)
	}
	shown := slices.Clone(args)
	for n, arg := range shown {
		shown[n] = shownArgument(arg)
	}
	if msi != nil {
		return "Would run msiexec " + commandLine(append(msi, shown...))
	}
	if len(shown) == 0 {
		return "Would run the vendor's " + program + " for " + item.id()
	}
	return "Would run the vendor's " + program + " for " + item.id() + " with " + commandLine(shown)
}

func (w windowsOS) uninstall(ctx context.Context, item VendorItem, found *installation, scope sdk.OperationScope) (restart bool, err error) {
	entry := found.product
	if entry.msi {
		if !productCode.MatchString(entry.key) {
			return false, fmt.Errorf("%s has no valid product code; remove it in Settings > Apps > Installed apps", item.Product)
		}
		if err := item.checkMSI(item.UninstallArgs); err != nil { // an .exe can install a package too
			return false, err
		}
		return w.run(ctx, item, scope, msiexec(), append(msiRemove(entry.key), item.UninstallArgs...), nil)
	}
	command, quiet := entry.quietUninstall, true
	if command == "" {
		command, quiet = entry.uninstall, false
	}
	name, args, ok := splitUninstall(command)
	if len(item.UninstallArgs) > 0 {
		args, quiet, ok = item.UninstallArgs, true, name != ""
	}
	if !ok || !quiet {
		return false, fmt.Errorf("%s has no uninstall command that runs without a window; remove it in Settings > Apps > Installed apps", item.Product)
	}
	if slices.ContainsFunc(args, acceptsTerms.MatchString) {
		return false, fmt.Errorf("the uninstall command of %s accepts its vendor's terms, and DevEx never does that for you; remove it in Settings > Apps > Installed apps", item.Product)
	}
	// The list can name any program, and this one can get administrator rights.
	var signed signature
	if err := w.script(ctx, signatureScript, map[string]any{"path": name, "msi": false}, &signed); err != nil {
		return false, fmt.Errorf("check who signed %s: %w", name, err)
	}
	if problem := signed.problem(item.Publisher); problem != "" {
		return false, fmt.Errorf("nothing was removed: the uninstaller %s %s; remove %s in Settings > Apps > Installed apps", name, problem, item.Product)
	}
	return w.run(ctx, item, scope, name, args, signed.Certificate)
}

// productCode names an application in Windows Installer.
var productCode = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)

// uninstallArg is one argument without quotation marks, or all in them.
var uninstallArg = regexp.MustCompile(`^\s+(?:"([^"]*[^"\\])"|([^"\s]+))(?:\s|$)`)

// splitUninstall splits an uninstall command from the registry. Its program is
// quoted, or ends at the first .exe. ok is false when it can't read the
// arguments; name is then still the program.
func splitUninstall(command string) (name string, args []string, ok bool) {
	command = strings.TrimSpace(command)
	var rest string
	if quoted, found := strings.CutPrefix(command, `"`); found {
		if name, rest, ok = strings.Cut(quoted, `"`); !ok {
			return "", nil, false
		}
	} else if end := strings.Index(strings.ToLower(command), ".exe"); end > 0 {
		name, rest = command[:end+4], command[end+4:]
	}
	if name == "" {
		return "", nil, false
	}
	for rest = strings.TrimRight(rest, " \t"); rest != ""; {
		match := uninstallArg.FindStringSubmatch(rest)
		if match == nil {
			return name, nil, false
		}
		args = append(args, match[1]+match[2])
		rest = strings.TrimPrefix(rest, strings.TrimRight(match[0], " \t"))
	}
	return name, args, true
}

// elevatedScript starts one program with administrator rights. Windows shows
// its own prompt, which names the program and who signed it. Start-Process
// would turn a declined prompt into an error without its code. With a
// certificate, nobody can change the program between the check of who signed it
// and its start. It is free afterwards, because an uninstaller removes itself.
const elevatedScript = `
$lock = $null
if ($request.certificate) {
	$lock = [IO.File]::Open([string]$request.name, 'Open', 'Read', 'Read')
	$signature = Get-AuthenticodeSignature -LiteralPath $request.name
	if ($signature.Status -ne 'Valid' -or [Convert]::ToBase64String($signature.SignerCertificate.RawData) -ne $request.certificate) {
		Send @{ changed = $true }
		return
	}
}
$start = New-Object Diagnostics.ProcessStartInfo $request.name, ([string]$request.arguments)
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
} finally {
	if ($lock) { $lock.Dispose() }
}
$null = $process.Handle
$process.WaitForExit()
Send @{ code = $process.ExitCode }
`

// Exit codes that Windows installers share.
const (
	exitCanceled         = 1602
	exitFailed           = 1603
	exitRestartInitiated = 1641
	exitRestartRequired  = 3010
)

// run runs the vendor's installer or uninstaller. It asks for administrator
// rights for that program only. With a certificate, a program that gets those
// rights must still be signed with it when it starts.
func (w windowsOS) run(ctx context.Context, item VendorItem, scope sdk.OperationScope, name string, args []string, certificate []byte) (restart bool, err error) {
	code := 0
	elevated := sdk.NewPrivilegeResolver().Elevated
	if scope == sdk.ScopeSystem && (!elevated || certificate != nil) {
		if !elevated {
			fmt.Fprintf(os.Stderr, "Windows asks for administrator rights for %s. If you stop DevEx after you agree, it can stop halfway or go on without DevEx.\n", item.name())
		}
		var result struct {
			Code     int  `json:"code"`
			Declined bool `json:"declined"`
			Changed  bool `json:"changed"`
		}
		if err := w.script(ctx, elevatedScript, map[string]any{"name": name, "arguments": commandLine(args), "certificate": certificate}, &result); err != nil {
			if ctx.Err() != nil {
				// Ctrl-C can reach it through a shared terminal, but without
				// administrator rights DevEx can't stop it or wait for it.
				return false, fmt.Errorf("%w: %w", errStillRunning, err)
			}
			return false, fmt.Errorf("start %s: %w", name, err)
		}
		if result.Changed {
			return false, fmt.Errorf("another program changed %s after DevEx checked who signed it, so it did not run", name)
		}
		if result.Declined {
			return false, sdk.NewAuthorizationDeniedError("the Windows prompt for administrator rights was declined, so nothing was changed", 1223, nil)
		}
		code = result.Code
	} else if err := run(ctx, scope, name, args...); err != nil {
		var auth *sdk.AuthorizationError
		var exit sdk.NativeExitStatus
		// Any other error keeps its text, which says why the program didn't run.
		if ctx.Err() != nil || errors.As(err, &auth) || !errors.As(err, &exit) {
			return false, err
		}
		code = exit.ExitCode()
	}
	// Only a signed EXE uninstaller supplies a certificate. Chromium's setup.exe
	// returns its InstallStatus on removal (chrome/installer/util/util_constants.h).
	if certificate != nil && item.ChromiumUninstaller {
		switch code {
		case 19: // UNINSTALL_SUCCESSFUL
			return false, nil
		case 29: // UNINSTALL_REQUIRES_REBOOT
			return true, nil
		}
	}
	switch code {
	case 0:
		return false, nil
	case exitRestartInitiated, exitRestartRequired:
		return true, nil
	case exitCanceled:
		return false, fmt.Errorf("the installer for %s was canceled", item.name())
	case exitFailed:
		if scope == sdk.ScopeUser {
			return false, fmt.Errorf("the installer for %s failed with exit code %d; it may only install for every user, which needs scope: system on its catalog entry", item.name(), code)
		}
	}
	return false, fmt.Errorf("the installer for %s failed with exit code %d", item.name(), code)
}

// commandLine joins arguments the way Windows programs split them. validate
// refuses arguments with quotation marks.
func commandLine(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		if arg == "" || strings.ContainsAny(arg, " \t") {
			trailing := len(arg) - len(strings.TrimRight(arg, `\`))
			arg = `"` + arg + strings.Repeat(`\`, trailing) + `"`
		}
		words[i] = arg
	}
	return strings.Join(words, " ")
}

const scriptInput = "DEVEX_VENDOR_INPUT"

// A script gets its input as JSON from the environment, so a path never becomes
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
$request = ConvertFrom-Json -InputObject $env:DEVEX_VENDOR_INPUT
`

func runScript(ctx context.Context, script string, input, output any) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	// Windows never changes the rights of a running program, so a script keeps
	// the ones DevEx has.
	scope := sdk.ScopeUser
	if sdk.NewPrivilegeResolver().Elevated {
		scope = sdk.ScopeSystem
	}
	var stdout, stderr bytes.Buffer
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: scope},
		Name:      systemDirectory() + `\WindowsPowerShell\v1.0\powershell.exe`,
		Args:      []string{"-NoProfile", "-NonInteractive", "-Command", scriptStart + script},
		Env:       []string{scriptInput + "=" + string(encoded)},
	}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return sdk.QueryError("Windows PowerShell", stderr.String(), err)
	}
	lines := bufio.NewScanner(&stdout)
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
