package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// runsAsInvokingUser reports whether req changes files of the account behind
// sudo: its own site-packages, or its virtual environment or mise's Python.
func runsAsInvokingUser(user *sdk.UserIdentity, req sdk.Request) bool {
	var settings PipSettings
	_ = json.Unmarshal(req.Settings, &settings) // the provider reports bad input
	items := make([]PipItem, len(req.Items))
	for i, raw := range req.Items {
		_ = json.Unmarshal(raw, &items[i])
	}
	if userMode, _ := resolvePipInstallFlags(&sdk.CommandContext{Options: req.Options}, items, settings); userMode {
		return true
	}
	getenv := sdk.EnvForHome(user.HomeDir)
	path, err := exec.LookPath("pip")
	if err != nil {
		return findMiseShim(getenv, user.HomeDir, "pip") != ""
	}
	// sudo can keep the user's PATH.
	return strings.HasPrefix(path, user.HomeDir+string(filepath.Separator)) &&
		(isVirtualEnvActive() || isMisePath(getenv, user.HomeDir, path))
}

// needsSudo reports whether a change that is not limited to the user goes
// through sudo. An active virtual environment and mise's Python belong to the
// user, and sudo would look for the tool on its own PATH and change another one.
// That other one is what a request for the system scope means.
func needsSudo(cc *sdk.CommandContext, userMode bool, tool string) bool {
	if cc != nil && cc.Options.Scope == string(sdk.ScopeSystem) {
		return true
	}
	return !userMode && !isVirtualEnvActive() && !usesMise(tool)
}

func usesMise(tool string) bool {
	home, _ := os.UserHomeDir()
	path, err := exec.LookPath(tool)
	if err != nil {
		return findMiseShim(os.Getenv, home, tool) != ""
	}
	return isMisePath(os.Getenv, home, path)
}

// isMisePath reports whether the tool at path is one that mise in home manages.
func isMisePath(getenv func(string) string, home, path string) bool {
	for _, shims := range miseShimDirs(runtime.GOOS, getenv, home) {
		// An activated shell has the runtime's own folder on PATH, not the shims.
		installs := filepath.Join(filepath.Dir(shims), "installs") + string(filepath.Separator)
		if sameDir(filepath.Dir(path), shims) || strings.HasPrefix(path, installs) {
			return true
		}
	}
	return false
}

// isVirtualEnvActive checks if a virtual environment is currently active, or if
// pip comes from one.
func isVirtualEnvActive() bool {
	if os.Getenv("VIRTUAL_ENV") != "" || os.Getenv("CONDA_DEFAULT_ENV") != "" {
		return true
	}
	path, err := exec.LookPath("pip")
	if err != nil {
		return false
	}
	root := filepath.Dir(filepath.Dir(path))
	for _, marker := range []string{"pyvenv.cfg", "conda-meta"} {
		if _, err := os.Stat(filepath.Join(root, marker)); err == nil {
			return true
		}
	}
	return false
}
