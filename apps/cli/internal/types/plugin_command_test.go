package types_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("ParsePluginCommand", func() {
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
