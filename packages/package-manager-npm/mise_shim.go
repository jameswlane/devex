package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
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

// userHasMiseNPM reports whether mise in user's home provides npm in this
// directory. It asks mise, because the shim stays behind when mise has no
// Node.js left, and then runs the system npm.
func userHasMiseNPM(ctx context.Context, user *sdk.UserIdentity) bool {
	getenv := sdk.EnvForHome(user.HomeDir)
	shims := miseShimDirs(runtime.GOOS, getenv, user.HomeDir)
	if !slices.ContainsFunc(shims, func(dir string) bool { return hasExecutable(dir, "npm") }) {
		return false
	}
	path := append(miseBinDirs(runtime.GOOS, getenv, user.HomeDir), os.Getenv("PATH"))
	env := []string{"PATH=" + strings.Join(path, string(os.PathListSeparator))}
	for _, name := range []string{"MISE_DATA_DIR", "MISE_CONFIG_DIR", "MISE_GLOBAL_CONFIG_FILE", "MISE_NODE_VERSION"} {
		if value := getenv(name); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser},
		Name:      "mise",
		Args:      []string{"which", "npm"},
		Dir:       sdk.InvokingUserDir(ctx),
		Env:       env,
	}, sdk.OperationIO{}) == nil
}

func sameDir(a, b string) bool {
	left, err := os.Stat(a) // #nosec G703 -- only compares two folders
	if err != nil {
		return false
	}
	right, err := os.Stat(b)
	return err == nil && os.SameFile(left, right)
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

func probeMiseShim(ctx context.Context, path, name string, settings NPMSettings, dirs []string) error {
	cmd := sdk.NewCommandContext(ctx, path, "--version")
	cmd.Env = buildNPMEnv(settings, dirs)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	return fmt.Errorf("set a version in mise or put a working %s on PATH: %w: %s", name, err, strings.TrimSpace(string(output)))
}

// checkNodeShim moves a dead node shim behind a working node. Without one it
// leaves PATH alone: npm may bring its own node, and reports a missing one.
func checkNodeShim(ctx context.Context, settings NPMSettings) error {
	node, err := exec.LookPath("node")
	if err != nil || !isMiseShimDir(filepath.Dir(node)) {
		return nil //nolint:nilerr // npm may bring its own node, and reports a missing one
	}
	// Keep a working mise npm ahead of the system npm.
	npm, _ := exec.LookPath("npm")
	if sameDir(filepath.Dir(npm), filepath.Dir(node)) {
		return nil
	}
	if probeErr := probeMiseShim(ctx, node, "node", settings, nil); probeErr != nil {
		_ = moveShimLast(ctx, "node", filepath.Dir(node), probeErr)
	}
	return ctx.Err()
}
