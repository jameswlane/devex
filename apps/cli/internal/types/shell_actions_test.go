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
	It("accepts PowerShell in shared hook YAML on every platform", func() {
		var hook types.InstallCommand
		Expect(yaml.Unmarshal([]byte("shell_init:\n  powershell: $env:DEMO = 1\n"), &hook)).To(Succeed())
		Expect(hook.Validate()).To(Succeed())
		hook.ShellInit["powershell"] += "\nsecond"
		Expect(hook.Validate()).To(MatchError(ContainSubstring("single line")))
	})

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

var _ = Describe("Alias validation (#849)", func() {
	parse := func(text string) (types.InstallCommand, error) {
		var command types.InstallCommand
		err := yaml.Unmarshal([]byte(text), &command)
		return command, err
	}
	It("reads the names and values of the configuration as they are", func() {
		command, err := parse("alias:\n  \"..\": cd ..\n  LL: \"ls -l \"\n  gs: 'git status\t-sb'\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(command.Alias).To(Equal(map[string]string{"..": "cd ..", "LL": "ls -l ", "gs": "git status\t-sb"}))
		Expect(command.Validate()).To(Succeed())
		Expect(command.HasShellActions()).To(BeTrue())
		Expect(types.InstallCommand{Shell: "true"}.HasShellActions()).To(BeFalse())
	})
	It("refuses anything but a mapping", func() {
		_, err := parse("alias: [ll]\n")
		Expect(err).To(HaveOccurred())
	})
	DescribeTable("refuses names that a shell reads in another way", func(name string) {
		Expect(types.InstallCommand{Alias: map[string]string{name: "ls"}}.Validate()).To(MatchError(ContainSubstring("invalid alias name")))
	}, Entry("empty", ""), Entry("space", "a b"), Entry("equals", "a=b"), Entry("option", "-p"), Entry("plus option", "+x"),
		Entry("slash", "a/b"), Entry("quote", "a'b"), Entry("expansion", "a$b"), Entry("separator", "a;b"), Entry("newline", "a\nb"),
		Entry("glob", "a*"), Entry("umlaut", "ä"), Entry("keyword", "case"), Entry("command of the block", "export"), Entry("dot", "."))
	DescribeTable("refuses values that don't fit on one line", func(value, reason string) {
		Expect(types.InstallCommand{Alias: map[string]string{"x": value}}.Validate()).To(MatchError(ContainSubstring(reason)))
	}, Entry("empty", "", "has no command"), Entry("blank", "  ", "has no command"), Entry("newline", "ls\ntouch x", "single line"),
		Entry("carriage return", "ls\rtouch x", "single line"), Entry("line separator", "ls\u2028x", "single line"), Entry("escape", "ls\x1b[0m", "single line"))
})

var _ = Describe("Consent validation for user configuration", func() {
	DescribeTable("rejects raw access to protected configuration", func(raw string) {
		Expect((types.InstallCommand{Shell: raw}).Validate()).To(HaveOccurred())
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
