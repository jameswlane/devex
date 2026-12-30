// Package settingsfiletest checks commands that use settingsfile.
package settingsfiletest

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// CheckCommand runs a command over the given settings files of the user. The
// command must replace each one and save a private copy of it. A second run
// must change nothing.
func CheckCommand(t sdktest.TestingT, files map[string]string, run func() (sdk.Response, error)) {
	t.Helper()
	Write(files)
	result, output := runOnce(t, run)
	gomega.Expect(result.Status).To(gomega.Equal(sdk.StatusInstalled))
	gomega.Expect(result.Changes).To(gomega.HaveLen(len(files)))
	after := map[string]string{}
	for _, change := range result.Changes {
		gomega.Expect(files).To(gomega.HaveKey(change.Name))
		saved := Copies(change.Name)
		gomega.Expect(saved).To(gomega.HaveLen(1))
		gomega.Expect(Read(saved[0])).To(gomega.Equal(files[change.Name]))
		if runtime.GOOS != "windows" {
			info, err := os.Stat(saved[0])
			gomega.Expect(err).NotTo(gomega.HaveOccurred())
			gomega.Expect(info.Mode().Perm()).To(gomega.Equal(os.FileMode(0o600)))
		}
		gomega.Expect(change.Detail).To(gomega.HaveKeyWithValue("backup", saved[0]))
		gomega.Expect(output).To(gomega.ContainSubstring(saved[0]))
		after[change.Name] = Read(change.Name)
		gomega.Expect(after[change.Name]).NotTo(gomega.Equal(files[change.Name]))
	}

	result, output = runOnce(t, run)
	gomega.Expect(result.Status).To(gomega.Equal(sdk.StatusAlreadyInstalled))
	gomega.Expect(result.Changes).To(gomega.BeEmpty())
	gomega.Expect(output).NotTo(gomega.ContainSubstring("saved as"))
	for path, content := range after {
		gomega.Expect(Read(path)).To(gomega.Equal(content))
		gomega.Expect(Copies(path)).To(gomega.HaveLen(1))
	}
}

func runOnce(t sdktest.TestingT, run func() (sdk.Response, error)) (sdk.Result, string) {
	t.Helper()
	var response sdk.Response
	var err error
	output := sdktest.CaptureStdout(t, func() { response, err = run() })
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	gomega.Expect(response.Results).To(gomega.HaveLen(1))
	return response.Results[0], output
}

// Copies returns the copies that DevEx saved of the settings file at path.
func Copies(path string) []string {
	saved, err := filepath.Glob(path + ".devex-backup-*")
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return saved
}

// Write writes files, given as path and content, and creates their folders.
func Write(files map[string]string) {
	for path, content := range files {
		gomega.Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(gomega.Succeed())
		gomega.Expect(os.WriteFile(path, []byte(content), 0o600)).To(gomega.Succeed())
	}
}

// LeaveOpen lets every user read the files and folders at paths, like the
// backups of earlier DevEx releases. Checks need that to show that DevEx closes
// them, or leaves them alone.
func LeaveOpen(paths ...string) {
	for _, path := range paths {
		info, err := os.Stat(path)
		gomega.Expect(err).NotTo(gomega.HaveOccurred())
		everyone := os.FileMode(0o044)
		if info.IsDir() {
			everyone = 0o055
		}
		gomega.Expect(os.Chmod(path, info.Mode().Perm()|everyone)).To(gomega.Succeed())
	}
}

// Read returns the content of the file at path.
func Read(path string) string {
	folder, err := os.OpenRoot(filepath.Dir(path))
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	defer func() { _ = folder.Close() }()
	content, err := folder.ReadFile(filepath.Base(path))
	gomega.Expect(err).NotTo(gomega.HaveOccurred())
	return string(content)
}
