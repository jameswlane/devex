// Package presence answers whether an application's declared executable is
// already on this machine, whichever provider installed it.
package presence

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// defaultSystemBinaryDirs lists standard Unix system binary directories that a
// non-root user's PATH often omits (for example /usr/sbin/dockerd from
// Debian's docker.io package).
var defaultSystemBinaryDirs = []string{"/usr/local/sbin", "/usr/sbin", "/sbin"}

// SetSystemBinaryDirsForTesting replaces the fallback system binary
// directories checked by LookupCommand and DefaultLookPath and returns a
// restore function.
func SetSystemBinaryDirsForTesting(dirs []string) func() {
	prev := defaultSystemBinaryDirs
	defaultSystemBinaryDirs = dirs
	return func() { defaultSystemBinaryDirs = prev }
}

// DefaultLookPath resolves file on PATH and, on non-Windows hosts, falls back
// to the standard system binary directories (/usr/local/sbin, /usr/sbin, /sbin)
// for bare command names.
func DefaultLookPath(file string) (string, error) {
	return LookupCommand(file, nil, nil, "")
}

// LookupCommand resolves name using lookPath (or exec.LookPath when nil),
// falling back to fallbackDirs (or defaultSystemBinaryDirs when both lookPath
// and fallbackDirs are nil) for bare command names on non-Windows hosts.
func LookupCommand(name string, lookPath func(string) (string, error), fallbackDirs []string, systemOS string) (string, error) {
	if lookPath == nil {
		lookPath = exec.LookPath
		if fallbackDirs == nil {
			fallbackDirs = defaultSystemBinaryDirs
		}
	}
	if found, err := lookPath(name); err == nil {
		return found, nil
	}
	if runtime.GOOS == "windows" || systemOS == "windows" || len(fallbackDirs) == 0 || hasPathSeparator(name) {
		return "", exec.ErrNotFound
	}
	for _, dir := range fallbackDirs {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if isExecutable(candidate) {
			return candidate, nil
		}
	}
	return "", exec.ErrNotFound
}

func hasPathSeparator(name string) bool {
	return strings.ContainsAny(name, `/\`) || name == "." || name == ".."
}

// BinaryInstalled reports whether a resolved install option's executable
// (its installed_binary, else the app-level verify.binary) exists: on PATH,
// or where installers commonly put it before the current shell has it on
// PATH: ~/.local/bin, ~/bin, the option's declared post-install path entries
// and the directory its installer recorded. A name with a path separator is
// checked at that path.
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
	if name == "docker" && dockerdesktop.Installed() {
		return true
	}
	if name == "brew" && homebrew.Present() {
		return true
	}
	var dirs []string
	if opt.Provider == "brew" {
		// Homebrew can be newer than this terminal and its PATH.
		if dir := homebrew.Find(); dir != "" {
			dirs = append(dirs, dir)
		}
	}
	if home, err := utils.GetHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"))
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
	return InRecordedDir(opt)
}

// InRecordedDir reports whether opt's executable is in the directory its
// post_install hook recorded in options.install_dir_file. An installer that
// picks its own directory, such as Harn's with $XDG_BIN_DIR, needs the record:
// that directory may not be on PATH.
func InRecordedDir(opt types.InstallOption) bool {
	file, name := opt.InstallDirFile(), opt.InstalledBinary()
	if file == "" || name == "" || hasPathSeparator(name) {
		return false
	}
	data, err := os.ReadFile(expandHome(file))
	if err != nil {
		return false
	}
	dir := strings.TrimRight(string(data), "\r\n")
	if !filepath.IsAbs(dir) {
		return false
	}
	// Joining a name would clean link/.. away; resolve it as the shell did.
	dir, err = filepath.EvalSymlinks(dir)
	return err == nil && hasExecutableInDir(dir, name)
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
	info, err := os.Stat(path) //nolint:gosec // only checks that an executable exists there, never opens it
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
		if home, err := utils.GetHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}
