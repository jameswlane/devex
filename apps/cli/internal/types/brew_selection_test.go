package types_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Package kind selection", func() {
	It("keeps brew cask and tap fields in ProviderConfig without legacy options.flags", func() {
		app := types.CrossPlatformApp{
			Name: "ghostty",
			Install: []types.InstallOption{{
				Provider: "brew",
				Config: map[string]any{
					"packages": []string{"ghostty"},
					"cask":     true,
				},
			}},
		}
		Expect(app.SelectedOption().Flags()).To(BeEmpty())
		legacy := app.ToLegacyAppConfig()
		Expect(legacy.Options).To(BeEmpty())
		Expect(legacy.ProviderConfig).To(HaveKeyWithValue("cask", true))
		Expect(types.HasStructuredProviderFields(legacy.ProviderConfig)).To(BeTrue())
		Expect(legacy.PackageQueryCommand()).To(Equal("brew install 'ghostty'"))
		_, err := types.ResolvePackageInstall("brew", "--cask ghostty", nil, nil)
		Expect(err).To(HaveOccurred())
	})

	DescribeTable("carries the selector into query and removal commands for zypper and winget",
		func(app types.AppConfig, command, want string) {
			Expect(app.WithKindSelector(command)).To(Equal(want))
		},
		Entry("brew leaves command unchanged", types.AppConfig{InstallMethod: "brew", Options: []string{"--cask"}}, "ghostty", "ghostty"),
		Entry("other installer", types.AppConfig{InstallMethod: "snap", Options: []string{"--cask"}}, "nvim", "nvim"),
		Entry("empty command", types.AppConfig{InstallMethod: "zypper", Options: []string{"--type=pattern"}}, "", ""),
		Entry("zypper uninstall_command with a pattern option", types.AppConfig{InstallMethod: "zypper", Packages: []string{"apparmor"}, Options: []string{"--type=pattern"}}, "apparmor", "zypper remove '--type=pattern' apparmor"),
		Entry("zypper short pattern option", types.AppConfig{InstallMethod: "zypper", Options: []string{"-t", "pattern"}}, "zypper remove apparmor", "zypper remove apparmor '--type=pattern'"),
		Entry("zypper pattern only in install_command", types.AppConfig{InstallMethod: "zypper", InstallCommand: "-t pattern apparmor"}, "apparmor", "zypper remove '--type=pattern' apparmor"),
		Entry("zypper command already selects", types.AppConfig{InstallMethod: "zypper", Options: []string{"--type=pattern"}}, "-t package apparmor", "-t package apparmor"),
		Entry("winget scope option", types.AppConfig{InstallMethod: "winget", Packages: []string{"Docker.DockerDesktop"}, Options: []string{"--scope=machine"}}, "Docker.DockerDesktop", "winget remove '--scope=machine' Docker.DockerDesktop"),
		Entry("winget scope only in install_command", types.AppConfig{InstallMethod: "winget", InstallCommand: "Docker.DockerDesktop --scope machine"}, "Docker.DockerDesktop", "winget remove '--scope=machine' Docker.DockerDesktop"),
		Entry("winget command already scoped", types.AppConfig{InstallMethod: "winget", Options: []string{"--scope=machine"}}, "--scope=user Git.Git", "--scope=user Git.Git"),
		Entry("unscoped winget", types.AppConfig{InstallMethod: "winget", InstallCommand: "Git.Git"}, "Git.Git", "Git.Git"),
	)

	DescribeTable("preserves bare package names that match manager tokens or verbs",
		func(method, option, command string) {
			app := types.AppConfig{InstallMethod: method, Options: []string{option}}
			resolved, err := types.ResolvePackageInstall(method, app.WithKindSelector(command), nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved).To(Equal(types.PackageInstallRequest{
				Packages: []string{command},
				Options:  []string{option},
			}))
		},
		Entry("zypper manager name", "zypper", "--type=package", "zypper"),
		Entry("zypper remove verb", "zypper", "--type=package", "remove"),
		Entry("zypper install verb", "zypper", "--type=package", "install"),
		Entry("zypper sudo prefix", "zypper", "--type=package", "sudo"),
		Entry("winget manager name", "winget", "--scope=machine", "winget"),
	)

	It("checks a structured winget package at the scope that installed it", func() {
		structured := types.AppConfig{InstallMethod: "winget", Packages: []string{"Docker.DockerDesktop"}, Options: []string{"--scope=machine"}}
		Expect(structured.PackageQueryCommand()).To(Equal("winget install '--scope=machine' 'Docker.DockerDesktop'"))
		request, err := types.ResolvePackageInstall("winget", structured.PackageQueryCommand(), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request).To(Equal(types.PackageInstallRequest{Packages: []string{"Docker.DockerDesktop"}, Options: []string{"--scope=machine"}}))
		unscoped := types.AppConfig{InstallMethod: "winget", Packages: []string{"Git.Git"}}
		Expect(unscoped.PackageQueryCommand()).To(Equal("winget install 'Git.Git'"))
	})

	It("selects the zypper pattern for installed queries of legacy commands", func() {
		app := types.AppConfig{InstallMethod: "zypper", InstallCommand: "devel_basis", Options: []string{"--type=pattern"}}
		Expect(app.PackageQueryCommand()).To(Equal("zypper remove '--type=pattern' devel_basis"))
		request, err := types.ResolvePackageInstall("zypper", app.PackageQueryCommand(), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Options).To(Equal([]string{"--type=pattern"}))
	})
})
