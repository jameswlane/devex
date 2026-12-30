//go:build unix

package settingsfiletest

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// Found before a sdktest.Recorder replaces PATH.
var hostTar, hostGzip = lookPath("tar"), lookPath("gzip")

func lookPath(name string) string {
	path, _ := exec.LookPath(name)
	return path
}

// UseHostTar makes the real tar and gzip available again after
// sdktest.NewRecorder, unless the recorder has its own.
func UseHostTar(t sdktest.TestingT) {
	t.Helper()
	tools := t.TempDir()
	for name, path := range map[string]string{"tar": hostTar, "gzip": hostGzip} {
		gomega.Expect(path).NotTo(gomega.BeEmpty(), "this check needs "+name)
		gomega.Expect(os.Symlink(path, filepath.Join(tools, name))).To(gomega.Succeed())
	}
	t.Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+tools)
	t.Setenv("TAR_OPTIONS", "")
	t.Setenv("GZIP", "")
}

// CheckBackup checks that the backups of a desktop are private: in the default
// folder, in a folder the user chose, and those that an earlier DevEx made. run
// makes a backup in dir, or in the default folder when dir is empty. The result
// is the path of such an earlier backup, for a check that it can be restored.
func CheckBackup(t sdktest.TestingT, desktop, ext string, run func(dir string) (sdk.Response, error)) string {
	t.Helper()
	umask := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(umask) })
	backUp := func(dir string) string {
		response, err := run(dir)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(response.Results).To(gomega.HaveLen(1))
		gomega.Expect(response.Results[0].Changes).To(gomega.HaveLen(1))
		return response.Results[0].Changes[0].Name
	}
	expectMode := func(path string, mode os.FileMode) {
		info, err := os.Stat(path)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		gomega.Expect(info.Mode().Perm()).To(gomega.Equal(mode), path)
	}

	backups := sdk.PathsForHome("").Backups()
	folder := filepath.Join(backups, desktop)
	saved := backUp("")
	gomega.Expect(filepath.Dir(saved)).To(gomega.Equal(folder))
	expectMode(backups, 0o700)
	expectMode(folder, 0o700)
	expectMode(saved, 0o600)

	// Older releases used only the date in the name, and left both open.
	content := Read(saved)
	earlierIn := func(dir string) string {
		path := filepath.Join(dir, desktop+"-settings-2024-01-15"+ext)
		gomega.Expect(os.WriteFile(path, []byte(content), 0o600)).To(gomega.Succeed())
		gomega.Expect(os.Chmod(path, 0o644)).To(gomega.Succeed())
		gomega.Expect(os.Chmod(dir, 0o755)).To(gomega.Succeed())
		return path
	}
	earlier := earlierIn(folder)
	backUp("")
	expectMode(folder, 0o700)
	expectMode(earlier, 0o600)

	chosen := t.TempDir()
	earlier = earlierIn(chosen)
	expectMode(backUp(chosen), 0o600)
	expectMode(chosen, 0o755)
	expectMode(earlier, 0o600)
	gomega.Expect(Read(earlier)).To(gomega.Equal(content))
	return earlier
}
