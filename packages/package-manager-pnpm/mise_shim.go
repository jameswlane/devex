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

// Move every alias of the failed shim directory behind the fallback. An
// absolute path to the tool alone would still leave its interpreter shadowed.
func moveShimLast(ctx context.Context, name, dir string, probeErr error, candidates []string) error {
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
	if !found {
		for _, candidate := range candidates {
			if filepath.IsAbs(candidate) && !isMiseShimDir(candidate) && hasExecutable(candidate, name) {
				keep = append([]string{candidate}, keep...)
				found = true
				break
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !found {
		return probeErr
	}
	return os.Setenv("PATH", strings.Join(append(keep, last...), string(os.PathListSeparator)))
}

func skipBrokenMiseShim(ctx context.Context, name string, settings PNPMSettings, candidates []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := exec.LookPath(name)
	if err != nil || !isMiseShimDir(filepath.Dir(path)) {
		return nil //nolint:nilerr // a command that is not on PATH has no shim to skip
	}
	if name == "node" {
		// Do not replace the working pnpm selected from this directory.
		pnpm, _ := exec.LookPath("pnpm")
		if sameDir(filepath.Dir(pnpm), filepath.Dir(path)) {
			return nil
		}
	}
	cmd := sdk.NewCommandContext(ctx, path, "--version")
	cmd.Env = buildPNPMEnv(settings)
	output, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	probeErr := fmt.Errorf("set a version in mise or put a working %s on PATH: %w: %s", name, err, strings.TrimSpace(string(output)))
	err = moveShimLast(ctx, name, filepath.Dir(path), probeErr, candidates)
	if name == "node" && ctx.Err() == nil {
		// A standalone pnpm needs no node, and reports a missing one itself.
		return nil
	}
	return err
}
