package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// binaryHomes returns the home folders an installed check with this request
// scope looks in. Under sudo a user-scoped script ran as the user behind sudo,
// not as root. A request without a scope, as from devex status, can mean either.
func binaryHomes(scope string) ([]string, error) {
	home, _ := os.UserHomeDir()
	homes := append(make([]string, 0, 2), home)
	if scope == string(sdk.ScopeSystem) {
		return homes, nil
	}
	user, err := sdk.InvokingUser()
	if err != nil || user == nil {
		return homes, err
	}
	if scope == string(sdk.ScopeUser) {
		return []string{user.HomeDir}, nil
	}
	return append(homes, user.HomeDir), nil
}

// binaryInstalledForScope is binaryInstalled for a request with this scope.
func binaryInstalledForScope(name, destination, scope string) (bool, error) {
	homes, err := binaryHomes(scope)
	return slices.ContainsFunc(homes, func(home string) bool {
		return binaryInstalledIn(home, name, destination)
	}), err
}

// binaryInstalled reports whether an item's installed_binary exists: on PATH,
// or in the directories script installers commonly use but the current shell
// may not have on PATH yet (~/.local/bin, ~/bin) and the item's destination.
// A name with a path separator is checked as that path.
func binaryInstalled(name, destination string) bool {
	home, _ := os.UserHomeDir()
	return binaryInstalledIn(home, name, destination)
}

func binaryInstalledIn(home, name, destination string) bool {
	if name == "" {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return isExecutable(expandHome(home, name))
	}
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	var dirs []string
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
	}
	if destination != "" {
		dirs = append(dirs, expandHome(home, destination))
	}
	for _, dir := range dirs {
		if hasExecutableInDir(dir, name) {
			return true
		}
	}
	return false
}

func hasExecutableInDir(dir, name string) bool {
	if isExecutable(filepath.Join(dir, name)) {
		return true
	}
	if targetOS == "windows" && filepath.Ext(name) == "" {
		for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
			if isExecutable(filepath.Join(dir, name+ext)) {
				return true
			}
		}
	}
	return false
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if targetOS == "windows" {
		ext := strings.ToLower(filepath.Ext(path))
		return ext == ".exe" || ext == ".cmd" || ext == ".bat" || ext == ".com"
	}
	return info.Mode().Perm()&0o111 != 0
}

func expandHome(home, path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok && home != "" {
		return filepath.Join(home, rest)
	}
	return path
}
