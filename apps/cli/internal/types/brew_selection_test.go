package types_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Homebrew formula and Cask selection", func() {
	It("carries --cask from brew options.flags into the resolved option and legacy config", func() {
		app := types.CrossPlatformApp{
			Name: "ghostty",
			Install: []types.InstallOption{{
				Provider: "brew",
				Config: map[string]any{
					"packages": []string{"ghostty"},
					"options":  map[string]any{"flags": []string{"--cask"}},
				},
			}},
		}
		Expect(app.SelectedOption().Flags()).To(Equal([]string{"--cask"}))
		legacy := app.ToLegacyAppConfig()
		Expect(legacy.Options).To(Equal([]string{"--cask"}))
		Expect(legacy.PackageQueryCommand()).To(Equal("brew install '--cask' 'ghostty'"))
	})

	DescribeTable("carries the selector into query and removal commands",
		func(app types.AppConfig, command, want string) {
			Expect(app.WithKindSelector(command)).To(Equal(want))
		},
		Entry("bare name", types.AppConfig{InstallMethod: "brew", Options: []string{"--cask"}}, "ghostty", "ghostty --cask"),
		Entry("full brew command", types.AppConfig{InstallMethod: "brew", Options: []string{"--cask"}}, "brew uninstall ghostty", "brew uninstall ghostty --cask"),
		Entry("command already selects", types.AppConfig{InstallMethod: "brew", Options: []string{"--cask"}}, "--formula docker", "--formula docker"),
		Entry("no selector", types.AppConfig{InstallMethod: "brew"}, "git", "git"),
		Entry("other installer", types.AppConfig{InstallMethod: "snap", Options: []string{"--cask"}}, "nvim", "nvim"),
		Entry("selector only in install_command", types.AppConfig{InstallMethod: "brew", InstallCommand: "--cask docker"}, "docker", "docker --cask"),
		Entry("empty command", types.AppConfig{InstallMethod: "brew", Options: []string{"--cask"}}, "", ""),
		Entry("zypper uninstall_command with a pattern option", types.AppConfig{InstallMethod: "zypper", Packages: []string{"apparmor"}, Options: []string{"--type=pattern"}}, "apparmor", "apparmor --type=pattern"),
		Entry("zypper short pattern option", types.AppConfig{InstallMethod: "zypper", Options: []string{"-t", "pattern"}}, "zypper remove apparmor", "zypper remove apparmor --type=pattern"),
		Entry("zypper pattern only in install_command", types.AppConfig{InstallMethod: "zypper", InstallCommand: "-t pattern apparmor"}, "apparmor", "apparmor --type=pattern"),
		Entry("zypper command already selects", types.AppConfig{InstallMethod: "zypper", Options: []string{"--type=pattern"}}, "-t package apparmor", "-t package apparmor"),
		Entry("winget scope option", types.AppConfig{InstallMethod: "winget", Packages: []string{"Docker.DockerDesktop"}, Options: []string{"--scope=machine"}}, "Docker.DockerDesktop", "Docker.DockerDesktop --scope=machine"),
		Entry("winget scope only in install_command", types.AppConfig{InstallMethod: "winget", InstallCommand: "Docker.DockerDesktop --scope machine"}, "Docker.DockerDesktop", "Docker.DockerDesktop --scope=machine"),
		Entry("winget command already scoped", types.AppConfig{InstallMethod: "winget", Options: []string{"--scope=machine"}}, "--scope=user Git.Git", "--scope=user Git.Git"),
		Entry("unscoped winget", types.AppConfig{InstallMethod: "winget", InstallCommand: "Git.Git"}, "Git.Git", "Git.Git"),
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
		Expect(app.PackageQueryCommand()).To(Equal("devel_basis --type=pattern"))
		request, err := types.ResolvePackageInstall("zypper", app.PackageQueryCommand(), nil, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Options).To(Equal([]string{"--type=pattern"}))
	})

	It("selects the Cask for installed queries of legacy commands", func() {
		app := types.AppConfig{InstallMethod: "brew", InstallCommand: "ghostty", Options: []string{"--cask"}}
		Expect(app.PackageQueryCommand()).To(Equal("ghostty --cask"))
		structured := types.AppConfig{InstallMethod: "brew", Packages: []string{"docker"}, Options: []string{"--formula"}}
		Expect(structured.PackageQueryCommand()).To(Equal("brew install '--formula' 'docker'"))
	})
})
