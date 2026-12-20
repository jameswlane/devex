package types_test

import (
	"errors"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Shell action validation", func() {
	DescribeTable("rejects raw rc appends", func(target string) {
		err := (types.InstallCommand{Shell: "echo init >> " + target}).Validate()
		Expect(err).To(MatchError(ContainSubstring("use declarative shell_init or path")))
	}, Entry("bash", "~/.bashrc"), Entry("zsh", "$HOME/.zshrc"), Entry("profile", `"$HOME/.profile"`), Entry("bash profile", "${HOME}/.bash_profile"), Entry("fish", "~/.config/fish/config.fish"), Entry("quoted home", `"$HOME"/.bashrc`))
	It("checks install options and permits unrelated file writes", func() {
		opt := types.InstallOption{Hooks: types.Hooks{PostInstall: []types.InstallCommand{{Shell: "echo bad >> ~/.bashrc"}}}}
		Expect(opt.ValidateShellActions()).To(HaveOccurred())
		Expect((types.InstallCommand{Shell: "echo log >> ~/.local/share/app.log"}).Validate()).To(Succeed())
		Expect((types.InstallCommand{ShellInit: map[string]string{"bash": `eval "$(zoxide init bash)"`}, Path: []string{"/opt/nvim/bin"}}).Validate()).To(Succeed())
	})
})

var _ = Describe("Consent validation for user configuration", func() {
	DescribeTable("rejects raw access to protected configuration", func(raw string) {
		Expect((types.InstallCommand{Shell: raw}).Validate()).To(HaveOccurred())
		Expect((types.InstallCommand{Command: raw}).Validate()).To(HaveOccurred())
	},
		Entry("overwrite rc", "echo init > ~/.zshrc"),
		Entry("tee rc", "echo init | tee ~/.bashrc"),
		Entry("edit another app", `sed -i s/a/b/ "$HOME/.config/other/config"`),
		Entry("quoted home", `cp example "${HOME}"/.config/other/config`),
		Entry("xdg config", `mkdir -p "$XDG_CONFIG_HOME/other"`),
		Entry("absolute home", "rm /home/example/.gitconfig"),
		Entry("windows config", `echo init >> %USERPROFILE%\.gitconfig`),
	)
	It("checks structured copy destinations on app hooks and install options", func() {
		command := types.InstallCommand{Copy: &types.CopyCommand{Source: "example", Destination: "~/.config/other/config"}}
		Expect(command.Validate()).To(HaveOccurred())
		app := types.CrossPlatformApp{
			Name:    "app",
			Install: []types.InstallOption{{Provider: "apt", Hooks: types.Hooks{PostInstall: []types.InstallCommand{command}}}},
		}
		Expect(app.Install[0].ValidateShellActions()).To(HaveOccurred())
		Expect(app.Validate()).To(HaveOccurred())
	})
	It("defers option checks for a provider whose policy is unknown, and refuses them at install time (#1032)", func() {
		// No pinned provider declares winget's policy, as when the registry
		// is unreachable on first run or serves no catalog for it yet.
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "apt", CatalogKnown: true}))
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal([]byte(`
name: Antigravity
install:
  - provider: winget
    platforms: [windows]
    winget:
      packages: [Google.AntigravityIDE]
      options:
        flags: [--scope=user]
`), &app)).To(Succeed())
		opt := app.Install[0]
		Expect(opt.ValidateShellActions()).To(Succeed())
		_, err := opt.ResolvePackages()
		Expect(errors.Is(err, providers.ErrMissingPolicy)).To(BeTrue(), "got %v", err)
		Expect(err).To(MatchError(ContainSubstring("devex plugin update package-manager-winget")))
	})
})
