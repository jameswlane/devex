// Package testhost isolates specs from the machine that runs them. It does not
// import the SDK, so the SDK's own internal specs can use it too.
package testhost

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// errPrivilegeNotHeld is ERROR_PRIVILEGE_NOT_HELD, which Windows returns when
// an unelevated process creates a symlink while Developer Mode is off.
const errPrivilegeNotHeld = syscall.Errno(1314)

// SetHome points every per-user directory at home for one spec: HOME on Unix,
// plus USERPROFILE, APPDATA and LOCALAPPDATA, which Windows uses instead.
// Setting only HOME lets a spec change the real profile on Windows.
func SetHome(t interface{ Setenv(key, value string) }, home string) {
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
}

// TempDir returns a temporary directory for executables that the spec runs. It
// is removed with RemoveAll before the framework's own cleanup, which reports
// a file that Windows still holds as a spec failure.
func TempDir(t interface {
	TempDir() string
	Cleanup(func())
}) string {
	dir := t.TempDir()
	t.Cleanup(func() { RemoveAll(dir) })
	return dir
}

// RemoveAll removes path. Windows denies deleting an executable while its
// process is still exiting or a virus scanner has it open, so it retries there
// for up to five seconds. Other hosts try once.
func RemoveAll(path string) {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		err := os.RemoveAll(path)
		if err == nil || runtime.GOOS != "windows" || time.Now().After(deadline) {
			return
		}
	}
}

// Skipper is the part of a test handle that can skip or fail the current spec.
type Skipper interface {
	Helper()
	Skipf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Symlink creates a symbolic link or fails the spec. It skips the spec when
// Windows refuses to create links for this user.
func Symlink(t Skipper, target, link string) {
	t.Helper()
	err := os.Symlink(target, link)
	if err == nil {
		return
	}
	if runtime.GOOS == "windows" && errors.Is(err, errPrivilegeNotHeld) {
		t.Skipf("creating a symlink on Windows needs Developer Mode or an elevated shell")
		return
	}
	t.Fatalf("create symlink: %v", err)
}

// SkipOnWindows skips the current spec on Windows. Use it only for behavior
// that DevEx does not support there, or for a fixture that needs a POSIX host.
func SkipOnWindows(t Skipper, reason string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skipf("not run on Windows: %s", reason)
	}
}

// ExitCommand returns a native command that exits with code, for specs that
// need a real process exit error. Its path is absolute because specs often
// replace PATH.
func ExitCommand(code int) (name string, args []string) {
	script := "exit " + strconv.Itoa(code)
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe"), []string{"/d", "/c", script}
	}
	return "/bin/sh", []string{"-c", script}
}

// AbsPath turns a slash-separated absolute path into one that is absolute on
// this host. Windows needs a volume name, so /home/me becomes C:\home\me.
func AbsPath(path string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(path)
	}
	return path
}

// FileMode returns the permissions os.Stat reports for a file created with
// mode. Windows keeps only the owner's write bit.
func FileMode(mode os.FileMode) os.FileMode {
	if runtime.GOOS != "windows" {
		return mode
	}
	if mode&0o200 == 0 {
		return 0o444
	}
	return 0o666
}

// RequireOnPath skips the current spec when Windows has no name on PATH. Git
// for Windows ships sh, but its installer does not put it on PATH by default.
// Other hosts run the spec, so a missing program still fails there.
func RequireOnPath(t Skipper, name string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	if _, err := exec.LookPath(name); err != nil {
		t.Skipf("%s is not on PATH", name)
	}
}
