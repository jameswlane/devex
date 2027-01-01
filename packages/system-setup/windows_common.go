package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

// windowsLineMarker starts every line a script reports to DevEx. The rest of
// the line is JSON in Base64, because Windows PowerShell writes text in the
// console's code page.
const windowsLineMarker = "DEVEX "

// windowsInputVariable carries a script's input as JSON, so names and paths
// never become part of the script's text.
const windowsInputVariable = "DEVEX_SYSTEM_SETUP_INPUT"

// windowsScriptStart precedes every script. PSModulePath is reset because one
// inherited from PowerShell 7 lists modules Windows PowerShell can't load, and
// because an elevated script must not load modules from the user's own folders.
const windowsScriptStart = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
$WarningPreference = 'SilentlyContinue'
$env:PSModulePath = $PSHOME + '\Modules'
function Send($value) {
	$json = ConvertTo-Json -InputObject $value -Compress -Depth 4
	[Console]::Out.WriteLine('DEVEX ' + [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($json)))
}
try {
$request = ConvertFrom-Json -InputObject $env:DEVEX_SYSTEM_SETUP_INPUT
`

// windowsScriptEnd tells a finished script from a failed or stopped one.
const windowsScriptEnd = `
Send @{ done = $true }
} catch {
	Send @{ failed = $_.Exception.Message }
	exit 1
}
`

// windowsPowerShell returns the path of Windows PowerShell 5.1, which every
// supported Windows has. PATH is not searched: the script may run elevated.
func windowsPowerShell() string {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return root + `\System32\WindowsPowerShell\v1.0\powershell.exe`
}

// windowsReadScope is the scope of a command that only reads. Windows never
// changes the token of a running process, so it is the one DevEx already has.
func windowsReadScope() sdk.OperationScope {
	if sdk.NewPrivilegeResolver().Elevated {
		return sdk.ScopeSystem
	}
	return sdk.ScopeUser
}

// runWindowsScript runs a script and passes each line it reports to report. The
// lines that arrived before a failure are still passed on, and the failure is
// returned. A nil error means the script reached its end.
func runWindowsScript(ctx context.Context, scope sdk.OperationScope, script string, input any, report func([]byte) error) error {
	encoded, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode the script's input: %w", err)
	}
	var stdout, stderr bytes.Buffer
	runErr := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: scope},
		Name:      windowsPowerShell(),
		Args:      []string{"-NoProfile", "-NonInteractive", "-Command", windowsScriptStart + script + windowsScriptEnd},
		Env:       []string{windowsInputVariable + "=" + string(encoded)},
	}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	end, err := readWindowsReport(stdout.Bytes(), report)
	if err != nil {
		return errors.Join(runErr, err)
	}
	if runErr == nil && !end.Done {
		runErr = errors.New("PowerShell stopped before the end of the script")
	}
	if runErr == nil {
		return nil
	}
	if detail := strings.Join(strings.Fields(end.Failed+" "+stderr.String()), " "); detail != "" {
		return fmt.Errorf("%w: %s", runErr, detail)
	}
	return runErr
}

// windowsScriptOutcome is the last line of a script that was not stopped.
type windowsScriptOutcome struct {
	Done   bool   `json:"done"`
	Failed string `json:"failed"`
}

func readWindowsReport(out []byte, report func([]byte) error) (windowsScriptOutcome, error) {
	var end windowsScriptOutcome
	lines := bufio.NewScanner(bytes.NewReader(out))
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		encoded, ok := strings.CutPrefix(lines.Text(), windowsLineMarker)
		if !ok {
			continue
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return end, fmt.Errorf("read the script's output: %w", err)
		}
		if json.Unmarshal(data, &end) == nil && (end.Done || end.Failed != "") {
			break
		}
		if err := report(data); err != nil {
			return end, fmt.Errorf("read the script's output: %w", err)
		}
	}
	return end, lines.Err()
}

// checkWindowsAdmin refuses an administrator operation before DevEx writes
// anything for it. The SDK checks again when the operation starts.
func checkWindowsAdmin(what, command string) error {
	if windowsReadScope() == sdk.ScopeSystem {
		return nil
	}
	return windowsAdminError(what, command, sdk.NewAuthorizationRequiredError("this terminal has no administrator rights", nil))
}

// windowsAdminError explains a refused administrator operation. Other errors
// are returned as they are.
func windowsAdminError(what, command string, err error) error {
	var auth *sdk.AuthorizationError
	if !errors.As(err, &auth) {
		return err
	}
	return fmt.Errorf("nothing was changed: %s needs administrator rights; open a terminal with Run as administrator and run: %s: %w", what, command, err)
}

func userWindowsConfigPath(paths sdk.Paths) string {
	return filepath.Join(paths.Config, "config", "system", "windows", "config.yaml")
}

// windowsCommand is the command line that the user can paste into PowerShell.
func windowsCommand(command, flag string, settings SystemSettings) string {
	line := "devex plugin run system-setup " + command + " " + flag
	if settings.Config != "" {
		line += " --config=" + powershellQuote(settings.Config)
	}
	return line
}

// powershellQuotes doubles every character that PowerShell reads as a single
// quote, which includes the typographic ones.
var powershellQuotes = strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")

func powershellQuote(value string) string {
	return "'" + powershellQuotes.Replace(value) + "'"
}

// windowsRecordHead starts every record, so --restore refuses a record that
// belongs to another command.
type windowsRecordHead struct {
	Version int    `json:"version"`
	Command string `json:"command"`
}

// newWindowsRecord writes record to a new file in the backup folder and returns
// its path.
func newWindowsRecord(paths sdk.Paths, command string, record any) (string, error) {
	dir := filepath.Join(paths.Backups(), "system")
	if err := settingsfile.MakePrivateDir(dir); err != nil {
		return "", fmt.Errorf("create backup directory: %w", err)
	}
	path, err := settingsfile.NewBackup(dir, command+"-", ".json")
	if err != nil {
		return "", fmt.Errorf("create the %s record: %w", command, err)
	}
	if err := saveWindowsRecord(path, command, record); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

// saveWindowsRecord replaces the record at path. It renames a complete file over
// the old one, so a stopped run never leaves half a record, and a link that
// another program put there is replaced instead of followed.
func saveWindowsRecord(path, command string, record any) error {
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("encode the %s record: %w", command, err)
	}
	if err := replaceFile(path, append(data, '\n')); err != nil {
		return fmt.Errorf("write the %s record: %w", command, err)
	}
	return nil
}

func replaceFile(path string, data []byte) error {
	folder, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = folder.Close() }()
	temporary := "." + filepath.Base(path) + "." + rand.Text()
	file, err := folder.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err = errors.Join(err, file.Sync(), file.Close()); err == nil {
		err = folder.Rename(temporary, filepath.Base(path))
	}
	if err != nil {
		_ = folder.Remove(temporary)
	}
	return err
}

// finishWindowsRecord saves what really changed and says how to undo it, or
// removes the record when nothing changed. path is empty for --restore, which
// needs no record. admin says that undoing needs administrator rights.
func finishWindowsRecord(path, command string, record any, empty, admin bool) error {
	if path == "" {
		return nil
	}
	if empty {
		_ = os.Remove(path)
		return nil
	}
	if err := saveWindowsRecord(path, command, record); err != nil {
		if command == terminalCommand {
			// This record can hold passwords, so don't print it. The one from
			// before the change is still there and undoes the same changes.
			fmt.Printf("To undo these changes, run: %s\n", windowsCommand(command, "--restore="+powershellQuote(path), SystemSettings{}))
		} else if data, marshalErr := json.Marshal(record); marshalErr == nil {
			fmt.Printf("Save this as a .json file and pass it to --restore: %s\n", data)
		}
		return err
	}
	where := ""
	if admin {
		where = "open a terminal with Run as administrator and "
	}
	fmt.Printf("\nTo undo these changes, %srun: %s\n", where, windowsCommand(command, "--restore="+powershellQuote(path), SystemSettings{}))
	return nil
}

// readWindowsRecord decodes the record at path into record, whose head is head.
func readWindowsRecord(path, command string, record any, head *windowsRecordHead) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the %s record: %w", command, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(record); err != nil || head.Version != 1 || head.Command != command {
		return fmt.Errorf("%s is not a DevEx %s record", path, command)
	}
	return nil
}
