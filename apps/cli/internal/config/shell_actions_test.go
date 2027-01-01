package config_test

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Catalog shell action validation", func() {
	It("rejects raw rc writes while loading the application catalog", func() {
		root := GinkgoT().TempDir()
		dir := filepath.Join(root, "applications")
		Expect(os.Mkdir(dir, 0755)).To(Succeed())
		path := filepath.Join(dir, "example.yaml")
		data := "name: example\ndescription: example\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [example]\n  - provider: brew\n    platforms: [linux]\n    hooks:\n      post_install:\n        - shell: echo init >> ~/.zshrc\n"
		Expect(os.WriteFile(path, []byte(data), 0600)).To(Succeed())
		_, err := (config.FileApplicationLoader{}).LoadApplications([]string{root})
		Expect(err).To(MatchError(ContainSubstring("use declarative shell_init or path")))
		result, err := config.ValidateConfigDirs(context.Background(), config.CrossPlatformSettings{HomeDir: root}, []string{root}, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
	})
	It("loads the migrated zoxide and neovim actions", func() {
		root, err := filepath.Abs("../../config")
		Expect(err).NotTo(HaveOccurred())
		apps, err := (config.FileApplicationLoader{}).LoadApplications([]string{root})
		Expect(err).NotTo(HaveOccurred())
		ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
		found := 0
		for _, app := range apps {
			if app.Name == "zoxide" {
				found++
				opt, ok := app.SelectedOptionForPlatform("linux", ubuntu)
				Expect(ok).To(BeTrue())
				Expect(opt.Hooks.PostInstall).To(HaveLen(1))
				Expect(opt.Hooks.PostInstall[0].ShellInit).To(HaveKey("fish"))
			}
			if app.Name == "Neovim" {
				found++
				opt, ok := app.SelectedOptionForPlatform("linux", ubuntu)
				Expect(ok).To(BeTrue())
				Expect(opt.Hooks.PostInstall).To(HaveLen(1))
				Expect(opt.Hooks.PostInstall[0].Path).To(Equal([]string{"/opt/nvim-linux-x86_64/bin"}))
			}
		}
		Expect(found).To(Equal(2))
	})
})
