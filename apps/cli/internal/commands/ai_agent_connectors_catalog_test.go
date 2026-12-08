package commands_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var _ = Describe("AI Agent Connectors catalog", func() {
	var (
		settings   config.CrossPlatformSettings
		connectors map[string]types.CrossPlatformApp
		files      []string
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))

		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettings(homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded

		connectors = map[string]types.CrossPlatformApp{}
		files = nil
		Expect(fs.WalkDir(shipconfig.Files, "applications/ai-agent-connectors", func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return walkErr
			}
			data, readErr := fs.ReadFile(shipconfig.Files, path)
			if readErr != nil {
				return readErr
			}
			var app types.CrossPlatformApp
			if unmarshalErr := yaml.Unmarshal(data, &app); unmarshalErr != nil {
				return unmarshalErr
			}
			connectors[app.Name] = app
			files = append(files, filepath.Base(path))
			return nil
		})).To(Succeed())
		sort.Strings(files)
	})

	It("ships and strictly validates every connector as an opt-in AI Agent Connectors entry", func() {
		Expect(files).To(Equal([]string{
			"agoragentic.yaml",
			"amp-acp.yaml",
			"claude-agent-acp.yaml",
			"codex-acp.yaml",
			"deepagents-acp.yaml",
			"glm-acp-agent.yaml",
			"minimax-code-acp.yaml",
			"pi-acp.yaml",
		}))

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "diagnostics: %+v", result.Diagnostics)
		Expect(result.Warnings).To(BeZero())

		ubuntu := platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64",
		}
		for name, app := range connectors {
			Expect(app.Default).To(BeFalse(), name)
			Expect(app.Category).To(Equal("AI Agent Connectors"), name)
			opt, ok := app.SelectedOptionForPlatform("linux", ubuntu)
			Expect(ok).To(BeTrue(), name)
			Expect(opt.Official).To(BeTrue(), name)
			Expect(opt.InstalledBinary()).NotTo(BeEmpty(), name)
			Expect(opt.ConfigFiles).To(BeEmpty(), name)
			Expect(opt.CleanupFiles()).To(BeEmpty(), name)
		}
	})

	DescribeTable("plans each connector with the agent it wraps on Ubuntu 24.04",
		func(name, wantMethod, wantTarget, wantUninstall string, wantDeps []string) {
			app, ok := connectors[name]
			Expect(ok).To(BeTrue(), name)
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64",
			})
			Expect(ok).To(BeTrue(), name)
			Expect(opt.Provider).To(Equal(wantMethod))
			if wantMethod == "mise" {
				Expect(miseSpecs(opt)).To(Equal(wantTarget))
				Expect(miseRemovedTools(opt)).To(Equal(wantUninstall))
			} else {
				Expect(opt.DownloadURL()).To(Equal(wantTarget))
				Expect(opt.UninstallCommand()).To(Equal(wantUninstall))
			}
			Expect(opt.DependsOn).To(Equal(wantDeps))
			for _, dep := range wantDeps {
				if dep == "mise" {
					continue // bootstrapped by the mise plugin, not a catalog app
				}
				_, err := settings.GetApplicationByName(dep)
				Expect(err).NotTo(HaveOccurred(), "%s depends on %q, which must be a catalog app", name, dep)
			}

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(ContainElement(name))

			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"install", "--dry-run", name})
			Expect(cmd.Execute()).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring("Would install " + name))
		},
		Entry("GLM Agent", "GLM Agent", "mise", "node@24 npm:glm-acp-agent@latest", "npm:glm-acp-agent", []string{"mise"}),
		Entry("Agoragentic", "Agoragentic", "mise", "node@24 npm:agoragentic-mcp@latest", "npm:agoragentic-mcp", []string{"mise"}),
		Entry("pi-acp", "pi-acp", "mise", "node@24 npm:pi-acp@latest", "npm:pi-acp", []string{"Pi", "mise"}),
		Entry("Claude Agent ACP", "Claude Agent ACP", "mise", "node@24 npm:@agentclientprotocol/claude-agent-acp@latest", "npm:@agentclientprotocol/claude-agent-acp", []string{"Claude Code", "mise"}),
		Entry("Codex ACP", "Codex ACP", "mise", "node@24 npm:@agentclientprotocol/codex-acp@latest", "npm:@agentclientprotocol/codex-acp", []string{"Codex CLI", "mise"}),
		Entry("MiniMax Code ACP", "MiniMax Code ACP", "mise", "node@24 npm:@minimax-ai/code-acp@latest", "npm:@minimax-ai/code-acp", []string{"MiniMax Code", "mise"}),
		Entry("DeepAgents ACP", "DeepAgents ACP", "mise", "node@24 npm:deepagents-acp@latest", "npm:deepagents-acp", []string{"mise"}),
		Entry("amp-acp", "amp-acp", "mise", "github:tao12345666333/amp-acp@latest", "github:tao12345666333/amp-acp", []string{"mise", "Amp"}),
	)

	DescribeTable("installs each wrapped agent before its connector, only when it is missing (#721)",
		func(name, binary, agent string) {
			ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
			for _, plat := range []string{"linux", "macos"} {
				linuxOpt, ok := connectors[name].SelectedOptionForPlatform("linux", ubuntu)
				Expect(ok).To(BeTrue(), name)
				Expect(linuxOpt.Hooks.PostInstall).To(BeEmpty(), name)
				macOpt, ok := connectors[name].SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})
				Expect(ok).To(BeTrue(), name)
				Expect(macOpt.Hooks.PostInstall).To(BeEmpty(), name)
				if plat == "macos" {
					DeferCleanup(types.PinCatalogOSForTesting("darwin"))
				}
				bin := GinkgoT().TempDir()
				GinkgoT().Setenv("PATH", bin)
				// Node on PATH must not count as the wrapped npm agent.
				node := "node"
				if runtime.GOOS == "windows" {
					node += ".cmd"
				}
				Expect(os.WriteFile(filepath.Join(bin, node), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
				plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
				Expect(err).NotTo(HaveOccurred(), plat)
				Expect(plan.DependencyOrder).To(ContainElement(agent), plat)
				Expect(slices.Index(plan.DependencyOrder, agent)).To(BeNumerically("<", slices.Index(plan.DependencyOrder, name)), plat)
				// The connector's own mise command installs node@24.
				Expect(plan.DependencyOrder).NotTo(ContainElement("Node.js"), plat)

				shim := binary
				if runtime.GOOS == "windows" {
					shim += ".cmd"
				}
				Expect(os.WriteFile(filepath.Join(bin, shim), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
				plan, err = agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
				Expect(err).NotTo(HaveOccurred(), plat)
				Expect(plan.DependencyOrder).NotTo(ContainElement(agent), plat)
				Expect(plan.DependencyOrder).To(ContainElement(name), plat)
			}
		},
		Entry("pi-acp", "pi-acp", "pi", "Pi"),
		Entry("Claude Agent ACP", "Claude Agent ACP", "claude", "Claude Code"),
		Entry("Codex ACP", "Codex ACP", "codex", "Codex CLI"),
		Entry("MiniMax Code ACP", "MiniMax Code ACP", "mcode", "MiniMax Code"),
		Entry("amp-acp", "amp-acp", "amp", "Amp"),
	)

	DescribeTable("plans connector upgrades and uninstalls without touching the wrapped agent or config",
		func(name, wantUpgrade, wantUninstall string) {
			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"upgrade", "--dry-run", "--non-interactive", name})
			Expect(cmd.Execute()).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring(wantUpgrade))

			repo := mocks.NewMockRepository()
			Expect(repo.AddApp(name)).To(Succeed())
			out.Reset()
			cmd = commands.NewRootCmd("test", repo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"uninstall", "--app", name, "--dry-run"})
			Expect(cmd.Execute()).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring("Would uninstall " + name + " via " + wantUninstall))
			Expect(out.String()).NotTo(ContainSubstring("Would remove configuration"))
		},
		Entry("GLM Agent", "GLM Agent", `devex-plugin-package-manager-mise "upgrade" "GLM Agent"`, "mise: package-manager-mise removes its catalog item"),
		Entry("pi-acp", "pi-acp", `devex-plugin-package-manager-mise "upgrade" "pi-acp"`, "mise: package-manager-mise removes its catalog item"),
		Entry("Claude Agent ACP", "Claude Agent ACP", `devex-plugin-package-manager-mise "upgrade" "Claude Agent ACP"`, "mise: package-manager-mise removes its catalog item"),
		Entry("Codex ACP", "Codex ACP", `devex-plugin-package-manager-mise "upgrade" "Codex ACP"`, "mise: package-manager-mise removes its catalog item"),
		Entry("MiniMax Code ACP", "MiniMax Code ACP", `devex-plugin-package-manager-mise "upgrade" "MiniMax Code ACP"`, "mise: package-manager-mise removes its catalog item"),
		Entry("DeepAgents ACP", "DeepAgents ACP", `devex-plugin-package-manager-mise "upgrade" "DeepAgents ACP"`, "mise: package-manager-mise removes its catalog item"),
		Entry("Agoragentic", "Agoragentic", `devex-plugin-package-manager-mise "upgrade" "Agoragentic"`, "mise: package-manager-mise removes its catalog item"),
		Entry("amp-acp", "amp-acp", `devex-plugin-package-manager-mise "upgrade" "amp-acp"`, "mise: package-manager-mise removes its catalog item"),
	)
})
