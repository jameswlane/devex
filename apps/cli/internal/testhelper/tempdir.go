package testhelper

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/onsi/ginkgo/v2"
)

// ResolveTempDir points the platform's temporary directory environment
// variables at the symlink-free, long-path form of os.TempDir(). On macOS it
// lives under /var -> /private/var, and on Windows runners TMP/TEMP often use
// 8.3 short names (e.g. RUNNER~1) that filepath.EvalSymlinks expands; without
// this, resolved paths would not match paths specs construct under TempDir().
// Call it from the suite's Test function, before RunSpecs; it affects the whole
// test process.
func ResolveTempDir() {
	resolved, err := filepath.EvalSymlinks(os.TempDir())
	if err == nil {
		_ = os.Setenv("TMPDIR", resolved)
		if runtime.GOOS == "windows" {
			_ = os.Setenv("TMP", resolved)
			_ = os.Setenv("TEMP", resolved)
		}
	}
}

// Symlink skips only when the Windows token lacks the create-symlink privilege.
// All other errors must fail the fixture.
func Symlink(target, link string) error {
	err := os.Symlink(target, link)
	if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
		ginkgo.Skip("Windows account lacks permission to create symlinks")
	}
	return err
}
