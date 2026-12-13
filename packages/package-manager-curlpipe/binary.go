package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// binaryInstalled reports whether an item's installed_binary exists: on PATH,
// or in the directories script installers commonly use but the current shell
// may not have on PATH yet (~/.local/bin, ~/bin) and the item's destination.
// A name with a path separator is checked as that path.
func binaryInstalled(name, destination string) bool {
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
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
		dirs = append(dirs, filepath.Join(home, ".local", "share", name, "bin"), filepath.Join(home, ".local", "share", name))
		if targetOS == "darwin" {
			dirs = append(dirs, filepath.Join(home, "Library", name, "bin"), filepath.Join(home, "Library", name))
		}
		if targetOS == "windows" {
			dirs = append(dirs, filepath.Join(home, "AppData", "Local", name, "bin"), filepath.Join(home, "AppData", "Local", name))
		}
	}
	if xdgData := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdgData != "" {
		dirs = append(dirs, filepath.Join(xdgData, name, "bin"), filepath.Join(xdgData, name))
	}
	if targetOS == "windows" {
		if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
			dirs = append(dirs, filepath.Join(localAppData, name, "bin"), filepath.Join(localAppData, name))
		}
	}
	if name == "pnpm" {
		if pnpmHome := strings.TrimSpace(os.Getenv("PNPM_HOME")); pnpmHome != "" {
			dirs = append(dirs, filepath.Join(pnpmHome, "bin"), pnpmHome)
		}
	}
	if destination != "" {
		dirs = append(dirs, expandHome(destination))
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

func expandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}
