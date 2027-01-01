package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func run(ctx context.Context, scope sdk.OperationScope, out io.Writer, args ...string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Name: "choco", Args: args, Privilege: sdk.OperationPrivilege{Scope: scope}, Unattended: true},
		sdk.OperationIO{Stdout: out, Stderr: os.Stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	switch sdk.ExitStatus(err) {
	case 350, 1604:
		return fmt.Errorf("restart Windows first, then retry choco %s: %w", args[0], err)
	}
	return err
}

func checkVersion(ctx context.Context, scope sdk.OperationScope) error {
	var out bytes.Buffer
	if err := run(ctx, scope, &out, "--version"); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("check Chocolatey version: %w", err)
	}
	v, err := semver.StrictNewVersion(strings.TrimSpace(out.String()))
	if err != nil || v.Major() < 2 {
		return errors.New("use Chocolatey CLI 2 or later: choco list in 1.x can return remote packages")
	}
	return nil
}

func query(ctx context.Context, scope sdk.OperationScope, cmd string, items []item) error {
	if len(items) == 0 {
		items = []item{{Packages: []string{""}}}
	}
	for _, it := range items {
		for _, id := range it.Packages {
			args := []string{cmd}
			if id != "" {
				args = append(args, id)
			}
			args = append(args, "--yes", "--no-progress")
			if cmd == search {
				args = append(args, "--source", it.Source)
			}
			// With useEnhancedExitCodes enabled, list and search return 2 for no matches.
			if err := run(ctx, scope, os.Stdout, args...); err != nil && sdk.ExitStatus(err) != 2 {
				return err
			}
		}
	}
	return nil
}

func installed(ctx context.Context, scope sdk.OperationScope, id string) (string, error) {
	var out bytes.Buffer
	err := run(ctx, scope, &out, "list", id, "--exact", "--limit-output", "--yes", "--no-progress")
	if err != nil && sdk.ExitStatus(err) != 2 {
		return "", fmt.Errorf("check %s: %w", id, err)
	}
	// The alwaysIncludeHeaders feature adds a header line.
	line := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out.String()), "Id|Version"))
	if line == "" {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	name, v, ok := strings.Cut(line, "|")
	if !ok || !strings.EqualFold(name, id) || v == "" || strings.ContainsAny(v, " \t\r\n|") {
		return "", fmt.Errorf("unexpected choco list output for %s", id)
	}
	return v, nil
}

func apply(ctx context.Context, scope sdk.OperationScope, cmd string, it item) (sdk.Result, error) {
	result := sdk.Result{Item: it.ID, Status: sdk.StatusAlreadyInstalled}
	if cmd == sdk.CommandIsInstalled {
		result.Status = sdk.StatusInstalled
	}
	var missing []string
	for _, id := range it.Packages {
		before, err := installed(ctx, scope, id)
		if err != nil {
			return result, err
		}
		if cmd == sdk.CommandIsInstalled {
			if before == "" {
				result.Status = sdk.StatusNotInstalled
			}
			continue
		}
		if verb(cmd) == sdk.CommandInstall && before != "" {
			continue
		}
		if cmd == sdk.CommandUninstall && before == "" {
			missing = append(missing, id)
			continue
		}
		if cmd == sdk.CommandUpgrade && before == "" {
			return result, fmt.Errorf("%s is not installed", id)
		}
		if err := change(ctx, &result, verb(cmd), id, before, it.Source); err != nil {
			return result, err
		}
	}
	// Skip removed packages, so that an uninstall that failed halfway can run again.
	if len(missing) == len(it.Packages) {
		return result, fmt.Errorf("%s is not installed", strings.Join(missing, ", "))
	}
	return result, nil
}

var done = map[string]sdk.ResultStatus{
	sdk.CommandInstall:   sdk.StatusInstalled,
	sdk.CommandUninstall: sdk.StatusRemoved,
	sdk.CommandUpgrade:   sdk.StatusUpgraded,
}

// A package script can also fail with 2, and 0/0 means that the feed doesn't have
// the package. Only this summary, without failures, says that nothing was due.
var noUpgrade = regexp.MustCompile(`(?im)^Chocolatey upgraded 0/[1-9]\d* packages\.\s*$`)

// With --yes, Chocolatey skips an uninstaller it can't run silently. It then
// drops the package and exits with 0, but the application stays installed.
const appKept = "Skipping auto uninstaller - Installer type was not detected"

func change(ctx context.Context, result *sdk.Result, cmd, id, before, source string) error {
	args := []string{cmd, id, "--yes", "--no-progress", "--use-package-exit-codes"}
	switch cmd {
	case sdk.CommandInstall:
		// Without the stop, a restart code hides a dependency that failed before.
		args = append(args, "--source", source, "--stop-on-first-failure")
	case sdk.CommandUpgrade:
		// An unreachable feed is otherwise only a warning.
		args = append(args, "--source", source, "--stop-on-first-failure", "--fail-on-not-installed", "--fail-on-unfound")
	case sdk.CommandUninstall:
		// Otherwise Chocolatey forgets a package whose uninstaller failed.
		args = append(args, "--fail-on-autouninstaller")
	}
	var out bytes.Buffer
	err := run(ctx, sdk.ScopeSystem, io.MultiWriter(os.Stdout, &out), args...)
	code := sdk.ExitStatus(err)
	restart := code == 3010 || code == 1641
	switch {
	case err == nil, restart:
	case cmd == sdk.CommandUninstall && (code == 1605 || code == 1614):
		// The uninstaller reports that the product is already gone.
	case cmd == sdk.CommandUpgrade && code == 2 && noUpgrade.Match(out.Bytes()):
	default:
		return fmt.Errorf("choco %s %s failed: %w", cmd, id, err)
	}
	if cmd == sdk.CommandUninstall && bytes.Contains(out.Bytes(), []byte(appKept)) {
		return fmt.Errorf("choco removed the package %s, but its application is still installed. Remove it in Windows Settings under Installed apps", id)
	}
	// Chocolatey keeps the restart code of a dependency when the package itself
	// fails after it, so check the package for every accepted code.
	after, checkErr := installed(ctx, sdk.ScopeSystem, id)
	if checkErr != nil {
		return checkErr
	}
	switch {
	case cmd == sdk.CommandUninstall && after != "":
		return fmt.Errorf("%s is still installed after choco uninstall (exit code %d)", id, code)
	case cmd != sdk.CommandUninstall && after == "":
		return fmt.Errorf("%s is not installed after choco %s (exit code %d)", id, cmd, code)
	case cmd == sdk.CommandUpgrade && before == after:
		if restart || !noUpgrade.Match(out.Bytes()) {
			return fmt.Errorf("%s is still at %s after choco upgrade (exit code %d)", id, after, code)
		}
		fmt.Printf("%s is already up to date (it may be pinned)\n", id)
		return nil
	}
	if restart {
		fmt.Fprintf(os.Stderr, "Notice: Restart Windows to finish changes to %s.\n", id)
		result.Data = []byte(fmt.Sprintf(`{"restart_required":true,"exit_code":%d}`, code))
	}
	result.Status = done[cmd]
	result.Changes = append(result.Changes, sdk.Change{Kind: "package", Name: id, Action: string(result.Status)})
	return nil
}
