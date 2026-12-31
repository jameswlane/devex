package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Compare directories, not the executables: different shims can all link to mise.
func isMiseShimDir(dir string) bool {
	home, _ := os.UserHomeDir()
	for _, candidate := range miseShimDirs(runtime.GOOS, os.Getenv, home) {
		if sameDir(dir, candidate) {
			return true
		}
	}
	return false
}

func sameDir(a, b string) bool {
	left, err := os.Stat(a) // #nosec G703 -- only compares two folders
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
}

// findMiseShim returns the mise shim directory of home that has tool, or "".
func findMiseShim(getenv func(string) string, home, tool string) string {
	for _, dir := range miseShimDirs(runtime.GOOS, getenv, home) {
		if _, err := exec.LookPath(filepath.Join(dir, tool)); err == nil {
			return dir
		}
	}
	return ""
}

// addMiseShims puts mise's shims at the end of PATH when they have tool. A shell
// that was open before mise installed the tool does not have them yet.
func addMiseShims(tool string) bool {
	if user, err := sdk.InvokingUser(); user != nil || err != nil {
		return false // root must not change the Python in that user's home
	}
	home, _ := os.UserHomeDir()
	shims := findMiseShim(os.Getenv, home, tool)
	if shims == "" {
		return false
	}
	dirs := []string{shims}
	if current := os.Getenv("PATH"); current != "" {
		dirs = []string{current, shims}
	}
	// On Windows the shims start mise by name.
	if !sdk.CommandExists("mise") {
		dirs = append(dirs, miseBinDirs(runtime.GOOS, os.Getenv, home)...)
	}
	return os.Setenv("PATH", strings.Join(dirs, string(os.PathListSeparator))) == nil
}

// miseBinDirs lists where mise's installers and winget put mise.
func miseBinDirs(goos string, getenv func(string) string, home string) []string {
	dirs := []string{filepath.Join(home, ".local", "bin")}
	if local := strings.TrimSpace(getenv("LOCALAPPDATA")); goos == "windows" && local != "" {
		winget := filepath.Join(local, "Microsoft", "WinGet")
		packages, _ := filepath.Glob(filepath.Join(winget, "Packages", "jdx.mise_*", "mise", "bin"))
		dirs = append(append(dirs, filepath.Join(winget, "Links")), packages...)
	}
	return dirs
}

// Move every alias of the failed shim directory behind the fallback. An
// absolute path to the tool alone would still leave its interpreter shadowed.
func moveShimLast(ctx context.Context, name, dir string, probeErr error) error {
	var keep, last []string
	found := false
	for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
		if sameDir(entry, dir) {
			last = append(last, entry)
			continue
		}
		if !found && filepath.IsAbs(entry) {
			if _, err := exec.LookPath(filepath.Join(entry, name)); err == nil {
				if isMiseShimDir(entry) {
					last = append(last, entry)
					continue
				}
				found = true
			}
		}
		keep = append(keep, entry)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !found {
		return probeErr
	}
	return os.Setenv("PATH", strings.Join(append(keep, last...), string(os.PathListSeparator)))
}

func skipBrokenMiseShim(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := exec.LookPath(name)
	if err != nil || !isMiseShimDir(filepath.Dir(path)) {
		return nil //nolint:nilerr // a command that is not on PATH has no shim to skip
	}

	cmd := sdk.NewCommandContext(ctx, path, "--version")
	if sdk.IsUnattended(ctx) {
		cmd.Env = append(os.Environ(), sdk.UnattendedEnv+"=1")
	}
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	probeErr := fmt.Errorf("set a version in mise or put a working %s on PATH: %w: %s", name, err, strings.TrimSpace(string(output)))
	return moveShimLast(ctx, name, filepath.Dir(path), probeErr)
}

// miseShimDirs lists where mise keeps its shims, in mise's own order:
// MISE_SHIMS_DIR, then the shims dir under MISE_DATA_DIR, XDG_DATA_HOME/mise
// on every platform, and the platform default (%LOCALAPPDATA%\mise on
// Windows, ~/.local/share/mise elsewhere).
func miseShimDirs(goos string, getenv func(string) string, home string) []string {
	var dirs []string
	if dir := strings.TrimSpace(getenv("MISE_SHIMS_DIR")); dir != "" {
		dirs = append(dirs, dir)
	}
	if dir := strings.TrimSpace(getenv("MISE_DATA_DIR")); dir != "" {
		dirs = append(dirs, filepath.Join(dir, "shims"))
	}
	if xdg := strings.TrimSpace(getenv("XDG_DATA_HOME")); xdg != "" {
		dirs = append(dirs, filepath.Join(xdg, "mise", "shims"))
	}
	if goos == "windows" {
		if local := strings.TrimSpace(getenv("LOCALAPPDATA")); local != "" {
			dirs = append(dirs, filepath.Join(local, "mise", "shims"))
		} else if home != "" {
			dirs = append(dirs, filepath.Join(home, "AppData", "Local", "mise", "shims"))
		}
	} else if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "mise", "shims"))
	}
	return dirs
}

func createWithPython(ctx context.Context, sudo bool, python, name string) error {
	if err := skipBrokenMiseShim(ctx, python); err != nil {
		return err
	}
	return sdk.ExecCommandWithContext(ctx, sudo, python, "-m", "venv", name)
}
