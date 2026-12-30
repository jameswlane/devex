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

// userHasMiseNPM reports whether mise in user's home provides npm.
func userHasMiseNPM(user *sdk.UserIdentity) bool {
	return slices.ContainsFunc(miseShimDirs(runtime.GOOS, sdk.EnvForHome(user.HomeDir), user.HomeDir), func(dir string) bool {
		return hasExecutable(dir, "npm")
	})
}

func sameDir(a, b string) bool {
	left, err := os.Stat(a)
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
		return nil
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
