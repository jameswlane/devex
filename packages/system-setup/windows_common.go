package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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

func powershellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// windowsRecordHead starts every record, so --restore refuses a record that
// belongs to another command.
type windowsRecordHead struct {
	Version int    `json:"version"`
	Command string `json:"command"`
}

// writeWindowsRecord writes record to path, or to a new file in the backup
// folder when path is empty, and returns the path.
func writeWindowsRecord(paths sdk.Paths, path, command string, record any) (string, error) {
	if path == "" {
		dir := filepath.Join(paths.Backups(), "system")
		if err := settingsfile.MakePrivateDir(dir); err != nil {
			return "", fmt.Errorf("create backup directory: %w", err)
		}
		path = filepath.Join(dir, fmt.Sprintf("%s-%s.json", command, time.Now().Format("20060102-150405.000000000")))
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode the %s record: %w", command, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("write the %s record: %w", command, err)
	}
	return path, nil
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
