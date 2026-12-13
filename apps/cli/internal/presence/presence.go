// Package presence answers whether an application's declared executable is
// already on this machine, whichever provider installed it.
package presence

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// BinaryInstalled reports whether a resolved install option's executable
// (its installed_binary, else the app-level verify.binary) exists: on PATH,
// or where installers commonly put it before the current shell has it on
// PATH: ~/.local/bin, ~/bin and the option's declared post-install path
// entries. A name with a path separator is checked at that path.
func BinaryInstalled(opt types.InstallOption) bool {
	name := opt.InstalledBinary()
	if name == "" {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return isExecutable(expandHome(name))
	}
	if _, err := exec.LookPath(name); err == nil {
		return true
	}
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs,
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, "bin"),
			filepath.Join(home, ".local", "share", name, "bin"),
			filepath.Join(home, ".local", "share", name),
		)
		if runtime.GOOS == "darwin" {
			dirs = append(dirs, filepath.Join(home, "Library", name, "bin"), filepath.Join(home, "Library", name))
		}
		if runtime.GOOS == "windows" {
			dirs = append(dirs, filepath.Join(home, "AppData", "Local", name, "bin"), filepath.Join(home, "AppData", "Local", name))
		}
	}
	if xdgData := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdgData != "" {
		dirs = append(dirs, filepath.Join(xdgData, name, "bin"), filepath.Join(xdgData, name))
	}
	if runtime.GOOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, name, "bin"), filepath.Join(localAppData, name))
		}
	}
	if name == "pnpm" {
		if pnpmHome := strings.TrimSpace(os.Getenv("PNPM_HOME")); pnpmHome != "" {
			dirs = append(dirs, filepath.Join(pnpmHome, "bin"), pnpmHome)
		}
	}
	for _, step := range opt.Hooks.PostInstall {
		for _, dir := range step.Path {
			dirs = append(dirs, expandHome(dir))
		}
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
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		for _, ext := range []string{".exe", ".cmd", ".bat", ".com"} {
			if isExecutable(filepath.Join(dir, name+ext)) {
				return true
			}
		}
	}
	return false
}

func isExecutable(path string) bool {
	info, err := os.Stat(path) // #nosec G703 -- read-only executable presence check in configured/standard user bin directories
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS == "windows" {
		ext := strings.ToLower(filepath.Ext(path))
		return ext == ".exe" || ext == ".cmd" || ext == ".bat" || ext == ".com"
	}
	return info.Mode().Perm()&0o111 != 0
}

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}
