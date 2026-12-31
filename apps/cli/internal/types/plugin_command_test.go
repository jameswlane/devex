package types_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("ParsePluginCommand", func() {
	DescribeTable("omits leading flags from command diagnostics", func(command string) {
		_, _, err := types.ParsePluginCommand(command)
		Expect(err).To(MatchError(And(ContainSubstring("plugin command"), Not(ContainSubstring("--token")), Not(ContainSubstring("sample")))))
	},
		Entry("separate value", "--token sample"),
		Entry("inline value", "--token=sample install"),
		Entry("bad syntax", `--token sample "oops`),
	)

	DescribeTable("checks request options before plugin hooks", func(flags, want string) {
		err := types.CheckInstallCommandSyntax("plugin", "tool-x install "+flags)
		Expect(err).To(MatchError(And(ContainSubstring(want), Not(ContainSubstring("sample")))))
	},
		Entry("scope", "--scope=sample", "invalid --scope"),
		Entry("duplicate option", "--dry-run --dry-run", "more than once"),
	)

	It("keeps quoted plugin words together through name and version lookup", func() {
		cmd := `"package-manager-x@1.2.3" ensure-installed --label "two words" uvicorn[standard]`
		plugin, args, err := types.ParsePluginCommand(cmd)
		Expect(err).NotTo(HaveOccurred())
		Expect(plugin).To(Equal("package-manager-x"))
		Expect(args).To(Equal([]string{"ensure-installed", "--label", "two words", "uvicorn[standard]"}))
		Expect(types.PluginCommandMinVersion(cmd)).To(Equal("1.2.3"))
		Expect(types.InstallPluginName(types.InstallMethodPlugin, cmd)).To(Equal(plugin))
	})

	It("preserves literal plugin words from packages and flags", func() {
		words := []string{"package-manager-x", "ensure-installed", "two words", `it's "quoted"`, `C:\x`, "$HOME", "", "café"}
		split, err := types.SplitCommand(types.JoinCommandWords(words))
		Expect(err).NotTo(HaveOccurred())
		Expect(split.Words).To(Equal(words))
		opt := types.InstallOption{Provider: types.InstallMethodPlugin, Config: types.ProviderConfig(words, map[string]any{"flags": []string{"--label=one two"}})}
		_, args, err := types.ParsePluginCommand(opt.InstallCommand())
		Expect(err).NotTo(HaveOccurred())
		Expect(args).To(Equal(append(words[1:], "--label=one two")))
	})

	DescribeTable("diagnoses invalid plugin syntax without exposing arguments", func(suffix, problem string) {
		_, _, err := types.ParsePluginCommand("tool-demo remove " + suffix)
		Expect(err).To(MatchError(And(ContainSubstring("tool-demo remove"), ContainSubstring(problem),
			Not(ContainSubstring("install_command")), Not(ContainSubstring("sensitive")))))
	},
		Entry("unclosed quote", `--token="sensitive value`, "unclosed quote"),
		Entry("expansion operator", "--token=${x@sensitive}", "invalid @ expansion operator"),
		Entry("pipe", "arg | sensitive", "shell syntax"),
		Entry("expansion", "$sensitive", "shell syntax"),
	)

	It("refuses malformed plugin commands before install hooks", func() {
		Expect(types.CheckInstallCommandSyntax("plugin", `tool-x install "oops`)).To(MatchError(types.ErrCommandSyntax))
	})

	It("splits the plugin name from its command and arguments", func() {
		plugin, args, err := types.ParsePluginCommand("  package-manager-mise   ensure-installed --flag ")
		Expect(err).NotTo(HaveOccurred())
		Expect(plugin).To(Equal("package-manager-mise"))
		Expect(args).To(Equal([]string{"ensure-installed", "--flag"}))
	})

	DescribeTable("rejects malformed commands",
		func(command, message string) {
			_, _, err := types.ParsePluginCommand(command)
			Expect(err).To(MatchError(ContainSubstring(message)))
		},
		Entry("empty", "", "must name a plugin and a command"),
		Entry("no command", "package-manager-mise", "must name a plugin and a command"),
		Entry("path in the name", "../bin/sh ensure-installed", "invalid plugin name"),
		Entry("upper case name", "Package-Manager-Mise ensure-installed", "invalid plugin name"),
		Entry("flag before the command", "package-manager-mise --describe ensure-installed", "must name a command before any flags"),
	)

	It("parses a plugin step's flags as options, not packages", func() {
		request, err := types.ResolvePackageInstall(types.InstallMethodPlugin, "package-manager-docker ensure-installed --add-user", nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Options).To(Equal([]string{"--add-user"}))
		Expect(request.Packages).NotTo(ContainElement(HavePrefix("-")))
		_, err = types.ResolvePackageInstall(types.InstallMethodPlugin, "package-manager-docker ensure-installed --add-user=root", nil, nil)
		Expect(err).To(HaveOccurred())
		_, err = types.ResolvePackageInstall(types.InstallMethodPlugin, "package-manager-docker ensure-installed", nil, []string{"--add-user"})
		Expect(err).To(MatchError(ContainSubstring("take their arguments in install_command")))
	})

	It("reads a minimum plugin version from the plugin name", func() {
		plugin, args, err := types.ParsePluginCommand("package-manager-docker@0.1.9 ensure-installed --add-user")
		Expect(err).NotTo(HaveOccurred())
		Expect(plugin).To(Equal("package-manager-docker"))
		Expect(args).To(Equal([]string{"ensure-installed", "--add-user"}))
		Expect(types.PluginCommandMinVersion("package-manager-docker@0.1.9 ensure-installed")).To(Equal("0.1.9"))
		Expect(types.PluginCommandMinVersion("package-manager-mise ensure-installed")).To(BeEmpty())
		Expect(types.InstallPluginName(types.InstallMethodPlugin, "package-manager-docker@0.1.9 ensure-installed")).To(Equal("package-manager-docker"))
		_, _, err = types.ParsePluginCommand("package-manager-docker@latest ensure-installed")
		Expect(err).To(MatchError(ContainSubstring("invalid minimum version")))
	})
})
