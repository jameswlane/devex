package installers

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Typed package installation", func() {
	DescribeTable("encodes structured v2 package requests without losing identifiers or option values",
		func(method, command string, packages, options, wantPackages []string, wantOptions map[string]any, wantScope string) {
			executor := &recordingPluginExecutor{}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: context.Background()}
			Expect(installer.InstallPackages(context.Background(), command, packages, options)).To(Succeed())
			Expect(executor.name).To(Equal("package-manager-" + method))
			Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
			Expect(executor.req.Options.Scope).To(Equal(wantScope))
			items := decodePackagesItems(executor.req)
			Expect(items).To(HaveLen(len(wantPackages)))
			for i, pkg := range wantPackages {
				Expect(items[i].ID).To(Equal(pkg))
				Expect(items[i].Packages).To(Equal([]string{pkg}))
				if wantOptions == nil {
					Expect(items[i].Options).To(BeEmpty())
				} else {
					Expect(items[i].Options).To(Equal(wantOptions))
				}
			}
		},
		Entry("legacy Snap classic", "snap", "sudo snap install nvim --classic", nil, nil, []string{"nvim"}, map[string]any{"classic": true}, ""),
		Entry("multiple identifiers", "snap", "", []string{"nvim", "ghostty"}, []string{"--classic"}, []string{"nvim", "ghostty"}, map[string]any{"classic": true}, ""),
		Entry("separate channel value", "snap", `nvim --channel "latest/edge"`, nil, nil, []string{"nvim"}, map[string]any{"channel": "latest/edge"}, ""),
		Entry("literal option value", "snap", "", []string{"nvim"}, []string{"--channel", `track with spaces;$(literal)'"`}, []string{"nvim"}, map[string]any{"channel": `track with spaces;$(literal)'"`}, ""),
		Entry("literal backslashes", "deb", `"C:\Program Files\archive.deb"`, nil, nil, []string{`C:\Program Files\archive.deb`}, nil, ""),
		Entry("quoted archive", "deb", `sudo apt install "./archive with spaces.deb"`, nil, nil, []string{"./archive with spaces.deb"}, nil, ""),
		Entry("typed manager name is a package", "apt", "", []string{"apt", "sudo"}, nil, []string{"apt", "sudo"}, nil, ""),
		Entry("winget package ID", "winget", "Anthropic.ClaudeCode", nil, nil, []string{"Anthropic.ClaudeCode"}, nil, ""),
		Entry("winget machine scope", "winget", "", []string{"Docker.DockerDesktop"}, []string{"--scope=machine"}, []string{"Docker.DockerDesktop"}, map[string]any{"scope": "machine"}, "machine"),
	)

	DescribeTable("rejects malformed requests before execution", func(command string, packages, options []string) {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "snap", pluginBootstrap: executor}
		Expect(installer.InstallPackages(context.Background(), command, packages, options)).To(HaveOccurred())
		Expect(executor.calls).To(BeZero())
	},
		Entry("missing channel value", "nvim --channel", nil, nil),
		Entry("unknown option", "nvim --unknown", nil, nil),
		Entry("boolean value", "nvim --classic=true", nil, nil),
		Entry("ambiguous representations", "nvim", []string{"ghostty"}, nil),
		Entry("flag as identifier", "", []string{"--classic"}, nil),
		Entry("empty identifier", "", []string{""}, nil),
		Entry("executable without verb", "snap nvim", nil, nil),
		Entry("sudo without verb", "sudo snap nvim", nil, nil),
		Entry("unterminated quote", `nvim --channel "edge`, nil, nil),
		Entry("manager without packages", "sudo snap install", nil, nil),
		Entry("empty request", "", nil, nil),
	)

	It("uses only identifiers for structured discovery and removal", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: executor}
		app := types.AppConfig{InstallMethod: "apt", Packages: []string{"apt", "sudo"}}
		installed, err := installer.IsInstalled(app.PackageQueryCommand())
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(itemIDs(executor.req)).To(Equal([]string{"apt", "sudo"}))
		Expect(installer.Uninstall(app.PackageQueryCommand(), nil)).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(itemIDs(executor.req)).To(Equal([]string{"apt", "sudo"}))
	})

	It("preserves Snap options in shipped neovim and ghostty definitions", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "snap", pluginBootstrap: executor}
		count := 0
		for _, name := range []string{"neovim", "ghostty"} {
			data, err := os.ReadFile(filepath.Join("../../config/applications/development", name+".yaml"))
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())
			var visit func(types.OSConfig)
			visit = func(config types.OSConfig) {
				if config.InstallMethod == "snap" {
					Expect(installer.InstallPackages(context.Background(), config.InstallCommand, config.Packages, config.Options)).To(Succeed())
					items := decodePackagesItems(executor.req)
					Expect(items).NotTo(BeEmpty())
					Expect(items[0].Options).To(HaveKeyWithValue("classic", true))
					Expect(items[0].ID).NotTo(Equal("snap"))
					Expect(items[0].ID).NotTo(Equal("sudo"))
					count++
				}
				for _, alternative := range config.Alternatives {
					visit(alternative)
				}
			}
			visit(app.Linux)
		}
		Expect(count).To(BeNumerically(">=", 3))
	})
})
