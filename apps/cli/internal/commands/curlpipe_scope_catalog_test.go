package commands_test

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("curlpipe install scope in the catalog", func() {
	It("runs every script that installs into $HOME as the invoking user", func() {
		paths, err := filepath.Glob(filepath.Join("..", "..", "config", "applications", "*", "*.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(paths).NotTo(BeEmpty())

		checked := 0
		for _, path := range paths {
			data, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed(), path)

			for _, rawOpt := range app.Install {
				opt := app.ResolvedOption(rawOpt)
				if opt.Provider != "curlpipe" || opt.IsHookDrivenCurlpipe() {
					continue
				}
				if isReleaseArchive(opt.DownloadURL()) {
					continue
				}
				if !strings.Contains(opt.UninstallCommand(), "$HOME") {
					continue
				}
				checked++
				Expect(opt.Scope).To(Equal("user"), "%s (%s) installs into $HOME, so its curlpipe script must use scope: user", app.Name, opt.OptionID())
			}
		}
		Expect(checked).To(BeNumerically(">", 0))
	})

	It("installs LazyDocker on Linux as the invoking user", func() {
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "lazydocker.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal("curlpipe"))
		Expect(opt.Scope).To(Equal("user"))
		Expect(opt.DownloadURL()).To(HavePrefix("https://"))
		Expect(opt.InstallCommand()).To(BeEmpty())
	})
})

// isReleaseArchive mirrors the curlpipe plugin's rule: a GitHub release
// tarball is installed as an archive rather than run as a script.
func isReleaseArchive(url string) bool {
	return strings.HasPrefix(url, "https://github.com/") && (strings.HasSuffix(url, ".tar.gz") || strings.HasSuffix(url, ".tgz"))
}

// optionSHA256 returns the sha256 an option's provider section pins.
func optionSHA256(opt types.InstallOption) string {
	verification, _ := opt.Config["verification"].(map[string]any)
	sha, _ := verification["sha256"].(string)
	return sha
}
