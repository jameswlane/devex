package installers

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

type realPluginSchemaExecutor struct {
	v2ProcessExecutor
	pluginName     string
	store          *pluginschema.Store
	pluginSettings map[string]map[string]any
}

func newRealPluginSchemaExecutor(homeDir, pluginName, binPath string) *realPluginSchemaExecutor {
	e := &realPluginSchemaExecutor{
		v2ProcessExecutor: v2ProcessExecutor{path: binPath},
		pluginName:        pluginName,
	}
	e.store = pluginschema.NewStore(homeDir, e)
	return e
}

func (e *realPluginSchemaExecutor) Schemas() *pluginschema.Store { return e.store }

func (e *realPluginSchemaExecutor) PluginSettings(pluginName string) map[string]any {
	if e.pluginSettings == nil {
		return nil
	}
	return e.pluginSettings[pluginName]
}

func (e *realPluginSchemaExecutor) InstalledPlugins(_ context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{
		e.pluginName: {
			PluginInfo: sdk.PluginInfo{
				Name:    e.pluginName,
				Version: "1.0.0",
				Schemas: []string{"item", "settings"},
			},
			Path: e.path,
		},
	}
}

func (e *realPluginSchemaExecutor) RunInstalledPlugin(ctx context.Context, name string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	return e.RunPlugin(ctx, name, req)
}

var _ = Describe("Homebrew structured provider dispatch and schema validation", func() {
	It("carries shipped Cask and tapped definitions through the real Brew plugin to native argv", func() {
		if sdk.NewPrivilegeResolver().Elevated {
			// Brew runs user-scoped operations; an elevated process (such as
			// GitHub Actions windows-latest) cannot de-elevate by security
			// policy. Linux, macOS, and non-elevated Windows runs cover this.
			Skip("the Brew plugin subprocess requires a non-elevated process for user-scope operations")
		}
		path := buildPluginBinary(context.Background(), "../../../../packages/package-manager-brew", "brew-plugin")

		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		// An inherited DEVEX_DATA_DIR wins over XDG_DATA_HOME; keep the plugin's
		// tap ownership file out of the developer's real data directory.
		GinkgoT().Setenv("DEVEX_DATA_DIR", GinkgoT().TempDir())
		exec := newRealPluginSchemaExecutor(GinkgoT().TempDir(), "package-manager-brew", path)
		installer := &PluginBasedInstaller{method: "brew", pluginBootstrap: exec, ctx: context.Background()}

		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		for _, rel := range []string{"development/ghostty.yaml", "development/iterm2.yaml", "development/docker.yaml"} {
			data, err := os.ReadFile(filepath.Join("../../config/applications", rel))
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())
			app, err = app.WithChannel("brew")
			Expect(err).NotTo(HaveOccurred())
			opt := app.SelectedOption()
			Expect(opt.Provider).To(Equal("brew"))
			Expect(installer.UsesStructuredItem(context.Background(), opt.Config)).To(BeTrue())

			Expect(installer.InstallItem(context.Background(), app.Name, opt.Config)).To(Succeed())

			installed, err := installer.IsInstalledItem(app.Name, opt.Config)
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(BeTrue())

			_, err = installer.UninstallItem(context.Background(), app.Name, opt.Config)
			Expect(err).NotTo(HaveOccurred())
		}

		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "--cask", "ghostty"}},
			{Args: []string{"list", "--versions", "--cask", "ghostty"}},
			{Args: []string{"list", "--versions", "--cask", "ghostty"}},
			{Args: []string{"uninstall", "--cask", "ghostty"}},
			{Args: []string{"install", "--cask", "iterm2"}},
			{Args: []string{"list", "--versions", "--cask", "iterm2"}},
			{Args: []string{"list", "--versions", "--cask", "iterm2"}},
			{Args: []string{"uninstall", "--cask", "iterm2"}},
			{Args: []string{"install", "--cask", "docker-desktop"}},
			{Args: []string{"list", "--versions", "--cask", "docker-desktop"}},
			{Args: []string{"list", "--versions", "--cask", "docker-desktop"}},
			{Args: []string{"uninstall", "--cask", "docker-desktop"}},
		}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())

		// Shipped tapped catalog entry taps before install and untaps DevEx-owned tap on uninstall.
		recorder.Reset()
		opencodeData, err := os.ReadFile(filepath.Join("../../config/applications/ai-agents/opencode.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var opencode types.CrossPlatformApp
		Expect(yaml.Unmarshal(opencodeData, &opencode)).To(Succeed())
		opt := opencode.SelectedOption()
		Expect(opt.Provider).To(Equal("brew"))
		Expect(installer.UsesStructuredItem(context.Background(), opt.Config)).To(BeTrue())

		recorder.Script("brew", []string{"tap-info", "--json", "anomalyco/tap"}, sdktest.Response{Stdout: `[{"remote":"https://github.com/anomalyco/homebrew-tap"}]`})
		Expect(installer.InstallItem(context.Background(), opencode.Name, opt.Config)).To(Succeed())
		recorder.Script("brew", []string{"tap"}, sdktest.Response{Stdout: "anomalyco/tap\n"})
		_, err = installer.UninstallItem(context.Background(), opencode.Name, opt.Config)
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{
			{Args: []string{"tap"}},
			{Args: []string{"tap", "anomalyco/tap"}},
			{Args: []string{"tap-info", "--json", "anomalyco/tap"}},
			{Args: []string{"install", "anomalyco/tap/opencode-v2"}},
			{Args: []string{"list", "--versions", "--formula", "anomalyco/tap/opencode-v2"}},
			{Args: []string{"uninstall", "anomalyco/tap/opencode-v2"}},
			{Args: []string{"list", "--full-name"}},
			{Args: []string{"tap"}},
			{Args: []string{"tap-info", "--json", "anomalyco/tap"}},
			{Args: []string{"untap", "anomalyco/tap"}},
		}))

		// Shipped tapped cask (Orca) queries bare cask token while keeping the tap-qualified name for install/uninstall.
		recorder.Reset()
		orcaData, err := os.ReadFile(filepath.Join("../../config/applications/ai-agents/orca.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var orca types.CrossPlatformApp
		Expect(yaml.Unmarshal(orcaData, &orca)).To(Succeed())
		orcaOpt := orca.SelectedOption()
		Expect(orcaOpt.Provider).To(Equal("brew"))
		Expect(installer.UsesStructuredItem(context.Background(), orcaOpt.Config)).To(BeTrue())

		recorder.Script("brew", []string{"tap-info", "--json", "stablyai/orca"}, sdktest.Response{Stdout: `[{"remote":"https://github.com/stablyai/homebrew-orca"}]`})
		Expect(installer.InstallItem(context.Background(), orca.Name, orcaOpt.Config)).To(Succeed())
		installed, err := installer.IsInstalledItem(orca.Name, orcaOpt.Config)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		recorder.Script("brew", []string{"tap"}, sdktest.Response{Stdout: "stablyai/orca\n"})
		_, err = installer.UninstallItem(context.Background(), orca.Name, orcaOpt.Config)
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{
			{Args: []string{"tap"}},
			{Args: []string{"tap", "stablyai/orca"}},
			{Args: []string{"tap-info", "--json", "stablyai/orca"}},
			{Args: []string{"install", "--cask", "stablyai/orca/orca"}},
			{Args: []string{"list", "--versions", "--cask", "orca"}},
			{Args: []string{"list", "--versions", "--cask", "orca"}},
			{Args: []string{"uninstall", "--cask", "stablyai/orca/orca"}},
			{Args: []string{"list", "--full-name"}},
			{Args: []string{"tap"}},
			{Args: []string{"tap-info", "--json", "stablyai/orca"}},
			{Args: []string{"untap", "stablyai/orca"}},
		}))
	})

	It("rejects a typo in plugins.package-manager-brew against the real Brew plugin settings schema", func() {
		path := buildPluginBinary(context.Background(), "../../../../packages/package-manager-brew", "brew-plugin")
		exec := newRealPluginSchemaExecutor(GinkgoT().TempDir(), "package-manager-brew", path)

		// CheckSettings (used by `devex config validate` and `devex install`) catches `tapss`.
		checker := pluginschema.NewChecker(exec.Schemas())
		findings := checker.CheckSettings(context.Background(), "plugins.yaml", map[string]map[string]any{
			"package-manager-brew": {
				"tapss": []any{map[string]any{"name": "corp/tools"}},
			},
		})
		Expect(findings).To(HaveLen(1))
		Expect(findings[0].Unvalidated).To(BeFalse())
		Expect(findings[0].Field).To(Equal("plugins.package-manager-brew/tapss"))
		Expect(findings[0].Message).To(ContainSubstring(`did you mean "taps"?`))

		// Valid brew settings pass CheckSettings cleanly.
		validFindings := checker.CheckSettings(context.Background(), "plugins.yaml", map[string]map[string]any{
			"package-manager-brew": {
				"taps":           []any{map[string]any{"name": "corp/tools", "url": "https://git.corp.example/tools.git"}},
				"analytics":      false,
				"no_auto_update": true,
				"cask_options":   []any{"--appdir=/Applications", "--require-sha"},
			},
		})
		Expect(validFindings).To(BeEmpty())

		// Pre-dispatch ValidateProviderRequest also rejects the typo before calling the plugin.
		exec.pluginSettings = map[string]map[string]any{
			"package-manager-brew": {
				"tapss": []map[string]any{{"name": "corp/tools"}},
			},
		}
		item, err := BuildProviderItem("git", map[string]any{"packages": []string{"git"}})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{item}

		_, err = dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-brew", req, false)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`does not understand "tapss"`))
	})

	It("validates every shipped brew catalog entry against the real Brew plugin schema and dry-run", func() {
		path := buildPluginBinary(context.Background(), "../../../../packages/package-manager-brew", "brew-plugin")
		exec := newRealPluginSchemaExecutor(GinkgoT().TempDir(), "package-manager-brew", path)
		checker := pluginschema.NewChecker(exec.Schemas())

		matches, err := filepath.Glob("../../config/applications/*/*.yaml")
		Expect(err).NotTo(HaveOccurred())

		var dryRunItems []json.RawMessage
		checkedOpts := 0
		for _, file := range matches {
			data, readErr := os.ReadFile(file)
			Expect(readErr).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed(), file)
			for i, opt := range app.Install {
				if opt.Provider != "brew" {
					continue
				}
				findings := checker.CheckProviderSection(context.Background(), file, app.Name, "install[brew]", "brew", opt.Config)
				Expect(findings).To(BeEmpty(), "%s option %d (%s)", file, i, opt.OptionID())
				raw, buildErr := BuildProviderItem(app.Name, opt.Config)
				Expect(buildErr).NotTo(HaveOccurred())
				dryRunItems = append(dryRunItems, raw)
				checkedOpts++
			}
		}
		Expect(checkedOpts).To(BeNumerically(">=", 50))

		req := sdk.NewRequest(sdk.CommandInstall)
		req.Options.DryRun = true
		req.Items = dryRunItems
		resp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-brew", req, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(checkedOpts))
		for _, res := range resp.Results {
			Expect(res.Status).To(Equal(sdk.StatusPlanned))
		}
	})
})
