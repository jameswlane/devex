package config_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Git settings config loading and validation", func() {
	var home string
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		settings = config.CrossPlatformSettings{HomeDir: home}
	})

	write := func(path, content string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}

	It("preserves key case, subsection case, and scalar text from dotfiles.yaml git list", func() {
		dir := settings.GetUserConfigDir()
		write(filepath.Join(dir, "dotfiles.yaml"), `git:
  - aliases:
      Test-2: status
    settings:
      init.defaultBranch: main
      pull.rebase: true
      http.postBuffer: 536870912
      url.GitHub.insteadOf: https://github.com/
`)
		loaded, err := config.LoadConfigDirs(context.Background(), home, []string{dir}, config.FileApplicationLoader{})
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Dotfiles.Git).To(HaveLen(1))
		Expect(loaded.Dotfiles.Git[0].Aliases).To(Equal(map[string]string{"Test-2": "status"}))
		Expect(loaded.Dotfiles.Git[0].Settings).To(Equal(types.GitSettings{
			"init.defaultBranch":   "main",
			"pull.rebase":          "true",
			"http.postBuffer":      "536870912",
			"url.GitHub.insteadOf": "https://github.com/",
		}))
	})

	It("keeps YAML merge precedence for an inherited root git section", func() {
		dir := settings.GetUserConfigDir()
		merged := "variables:\n  a: &a {git: [{aliases: {pick: status}}]}\n  b: &b {git: [{aliases: {pick: log}}]}\n<<: [*a, *b]\n"
		for content, want := range map[string]string{
			merged: "status",
			"git: [{aliases: {pick: diff}}]\n" + merged: "diff",
			"Git: [{aliases: {pick: diff}}]\n" + merged: "diff",
		} {
			write(filepath.Join(dir, "dotfiles.yaml"), content)
			loaded, err := config.LoadConfigDirs(context.Background(), home, []string{dir}, config.FileApplicationLoader{})
			Expect(err).NotTo(HaveOccurred())
			Expect(loaded.Dotfiles.Git).To(HaveLen(1))
			Expect(loaded.Dotfiles.Git[0].Aliases).To(Equal(map[string]string{"pick": want}))
		}
	})

	It("reports the real object decode error for system/git.yaml and keeps list and empty files working", func() {
		dir := settings.GetUserConfigDir()
		gitPath := filepath.Join(dir, "system", "git.yaml")

		write(gitPath, "settings:\n  pull:\n    rebase: true\n")
		_, err := config.LoadConfigDirs(context.Background(), home, []string{dir}, config.FileApplicationLoader{})
		Expect(err).To(MatchError(ContainSubstring(`settings.pull must be a single value; write nested settings as one key, such as "pull.rebase: true"`)))

		write(gitPath, "- settings:\n    init.defaultBranch: main\n- settings:\n    fetch.prune: true\n")
		loaded, err := config.LoadConfigDirs(context.Background(), home, []string{dir}, config.FileApplicationLoader{})
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Dotfiles.Git).To(HaveLen(2))
		Expect(loaded.Dotfiles.Git[0].Settings).To(Equal(types.GitSettings{"init.defaultBranch": "main"}))
		Expect(loaded.Dotfiles.Git[1].Settings).To(Equal(types.GitSettings{"fetch.prune": "true"}))

		write(gitPath, "# empty file\n")
		loaded, err = config.LoadConfigDirs(context.Background(), home, []string{dir}, config.FileApplicationLoader{})
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Dotfiles.Git).To(Equal([]types.GitConfig{{}}))
	})

	It("reports malformed Git setting keys in system/git.yaml as errors even without --strict", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "system", "git.yaml")
		write(path, "settings:\n  bad_key: true\n")
		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("Severity", config.SeverityError),
			HaveField("File", path),
			HaveField("Field", "settings"),
		)))
	})

	It("reports malformed Git setting keys in dotfiles.yaml git list as errors", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "dotfiles.yaml")
		write(path, "git:\n  - settings:\n      user.name: Alice\n")
		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("Severity", config.SeverityError),
			HaveField("File", path),
			HaveField("Field", "git[0].settings"),
		)))
	})
})
