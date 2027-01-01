package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("Upgrading pinned and plugin-step entries", func() {
	var (
		out, diagnostics bytes.Buffer
		repo             *mocks.MockRepository
		recorder         *maintenanceRecorder
		installs         []string
		installErr       error
		catalog          types.CrossPlatformApp
	)
	all := []string{"linux", "macos", "windows"}
	hookDriven := func(binary, version string) types.CrossPlatformApp {
		options := map[string]any{}
		if version != "" {
			options["version"] = version
		}
		return types.CrossPlatformApp{Name: "IDE", Category: "Tools", Default: true, Install: []types.InstallOption{{
			Provider: "curlpipe", Platforms: all, Scope: "user",
			Hooks:  types.Hooks{PostInstall: []types.InstallCommand{{Scope: "user", Shell: "install " + version}}},
			Config: map[string]any{"installed_binary": binary, "options": options},
		}}}
	}
	run := func(args ...string) error {
		settings := config.CrossPlatformSettings{Terminal: config.TerminalApplicationsConfig{Utilities: []types.CrossPlatformApp{catalog}}}
		cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, nil)
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		cmd.SetArgs(append([]string{catalog.Name}, args...))
		return cmd.Execute()
	}
	recorded := func() string {
		app, err := channels.InstalledDefinition(repo, catalog)
		Expect(err).NotTo(HaveOccurred())
		return app.SelectedOption().HookVersion()
	}
	var binary string

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		out.Reset()
		diagnostics.Reset()
		repo = mocks.NewMockRepository()
		installs, installErr = nil, nil
		recorder = &maintenanceRecorder{}
		binary = testhelper.Executable(testhost.TempDir(GinkgoT()), "ide")
		Expect(os.WriteFile(binary, []byte("x"), 0o755)).To(Succeed()) //nolint:gosec // presence needs an executable

		oldPrepare, oldInstall, oldExecutor := prepareApplicationInstallers, installApplication, maintenanceExecutor
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, maintenanceExecutor = oldPrepare, oldInstall, oldExecutor
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installs = append(installs, app.SelectedOption().Hooks.PostInstall[0].Shell)
			return installErr
		}
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			return recorder, nil
		}
	})
	install := func(app types.CrossPlatformApp) {
		Expect(inventory.RegisterInstalled(context.Background(), repo, app, nil)).To(Succeed())
	}

	It("keeps the checksum of an upgraded download in the install record (#852)", func() {
		catalog = types.CrossPlatformApp{Name: "IDE", Category: "Tools", Default: true, Install: []types.InstallOption{{
			Provider: "appimage", Platforms: all, Scope: "user",
			Config: map[string]any{"url": "https://example.invalid/latest/ide.AppImage", "installed_binary": "ide"},
		}}}
		Expect(inventory.Record(context.Background(), repo, catalog, inventory.RecordOptions{Checksum: "sha256:old"})).To(Succeed())
		checksum := func() string {
			receipt, _ := inventory.ReadReceipt(repo, catalog.Name)
			return receipt.Checksum
		}

		recorder.results = []sdk.Result{{Item: "IDE", Status: sdk.StatusAlreadyInstalled}}
		Expect(run()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("IDE is already up to date"))
		Expect(checksum()).To(Equal("sha256:old"))

		recorder.results = []sdk.Result{{Item: "IDE", Status: sdk.StatusUpgraded, Changes: []sdk.Change{{Kind: "appimage", Detail: map[string]any{"checksum": "sha256:new"}}}}}
		Expect(run()).To(Succeed())
		Expect(checksum()).To(Equal("sha256:new"))

		recorder.results[0].Changes[0].Detail["checksum"] = "sha256:newest"
		recorder.results = append(recorder.results, sdk.Result{Item: "other", Status: sdk.StatusFailed, Error: "no connection"})
		Expect(run()).To(MatchError(ContainSubstring("no connection")))
		Expect(checksum()).To(Equal("sha256:newest"), "upgraded before another app in the run failed")
	})

	DescribeTable("records the version a package manager upgraded to, so inventory reports no difference", func(provider string, config map[string]any, results []sdk.Result, recorded, drift string) {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		catalog = types.CrossPlatformApp{Name: "Editor", Category: "Tools", Default: true, Install: []types.InstallOption{{Provider: provider, Platforms: all, Config: config}}}
		installed := "1.0"
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			var item sdk.PackagesItem
			Expect(json.Unmarshal(req.Items[0], &item)).To(Succeed())
			return sdk.Response{Results: []sdk.Result{{Item: item.ID, Status: sdk.StatusInstalled, Version: installed}}}, nil
		}))
		install(catalog)

		installed = "2.0"
		recorder.results = results
		if err := run(); drift == "" {
			Expect(err).NotTo(HaveOccurred(), diagnostics.String())
		}
		receipt, _ := inventory.ReadReceipt(repo, catalog.Name)
		Expect(receipt.Version).To(Equal(recorded))
		result, err := inventory.Build(context.Background(), repo, inventory.Options{})
		Expect(err).NotTo(HaveOccurred())
		if drift == "" {
			Expect(result.Drift).To(BeEmpty())
		} else {
			Expect(result.Drift).To(HaveExactElements(HaveField("Detail", ContainSubstring(drift))))
		}
	},
		Entry("apt", "apt", map[string]any{"packages": []string{"editor"}}, []sdk.Result{{Item: "editor", Status: sdk.StatusUpgraded}}, "2.0", ""),
		Entry("apt with a repository", "apt", map[string]any{"packages": []string{"editor"}, "ppa": "ppa:editor/stable"}, []sdk.Result{{Item: "Editor", Status: sdk.StatusUpgraded}}, "2.0", ""),
		Entry("snap", "snap", map[string]any{"packages": []string{"editor"}}, []sdk.Result{{Item: "editor", Status: sdk.StatusUpgraded}}, "2.0", ""),
		Entry("several packages, one of them already current", "apt", map[string]any{"packages": []string{"editor", "editor-data"}}, []sdk.Result{{Item: "editor", Status: sdk.StatusAlreadyInstalled}, {Item: "editor-data", Status: sdk.StatusUpgraded}}, "2.0, 2.0", ""),
		Entry("a failed upgrade, whose record stays", "apt", map[string]any{"packages": []string{"editor"}}, []sdk.Result{{Item: "editor", Status: sdk.StatusFailed, Error: "no connection"}}, "1.0", "version 1.0 was installed by DevEx"),
	)

	It("records no version rather than the old one when the new one can't be read", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		catalog = types.CrossPlatformApp{Name: "Editor", Category: "Tools", Default: true, Install: []types.InstallOption{{Provider: "apt", Platforms: all, Config: map[string]any{"packages": []string{"editor"}}}}}
		installed := "1.0"
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			if installed == "" {
				return sdk.Response{}, errors.New("the package database is locked")
			}
			return sdk.Response{Results: []sdk.Result{{Item: "editor", Status: sdk.StatusInstalled, Version: installed}}}, nil
		}))
		install(catalog)

		installed = ""
		recorder.results = []sdk.Result{{Item: "editor", Status: sdk.StatusUpgraded}}
		Expect(run()).To(Succeed())
		installed = "2.0"
		result, err := inventory.Build(context.Background(), repo, inventory.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Drift).To(BeEmpty(), "the upgrade isn't a difference")
	})

	It("preserves the configuration source through hook upgrades", func() {
		install(hookDriven(binary, "1.0"))
		catalog = hookDriven(binary, "2.0")
		Expect(repo.Set(inventory.ConfigKey(catalog.Name), "team.yaml")).To(Succeed())
		Expect(run()).To(Succeed())
		Expect(inventory.ReadConfig(repo, catalog.Name)).To(Equal("team.yaml"))
	})
	It("reruns the catalog's hooks when the installed version differs from the pin (#729, #911)", func() {
		install(hookDriven(binary, "1.0"))
		catalog = hookDriven(binary, "2.0")
		Expect(run()).To(Succeed(), diagnostics.String())
		Expect(installs).To(Equal([]string{"install 2.0"}))
		Expect(out.String()).To(ContainSubstring("Upgraded IDE: 1.0 -> 2.0\n"))
		Expect(recorded()).To(Equal("2.0"))

		out.Reset()
		Expect(run()).To(Succeed())
		Expect(installs).To(HaveLen(1), "a current app is left alone")
		Expect(out.String()).To(ContainSubstring("IDE is already at 2.0, the version the catalog pins\n"))
	})

	It("reruns them once for an install recorded before entries declared a version", func() {
		install(hookDriven(binary, ""))
		catalog = hookDriven(binary, "2.0")
		Expect(run()).To(Succeed(), diagnostics.String())
		Expect(out.String()).To(ContainSubstring("Upgraded IDE: an unrecorded version -> 2.0\n"))
		Expect(run()).To(Succeed())
		Expect(installs).To(HaveLen(1))
	})

	It("keeps the recorded version when the hooks fail, so the next upgrade retries", func() {
		install(hookDriven(binary, "1.0"))
		catalog = hookDriven(binary, "2.0")
		installErr = errors.New("checksum mismatch")
		Expect(run()).To(MatchError(ContainSubstring("IDE upgrade to 2.0: checksum mismatch")))
		Expect(out.String()).NotTo(ContainSubstring("Upgraded"))
		Expect(recorded()).To(Equal("1.0"))

		installErr = nil
		Expect(run()).To(Succeed(), diagnostics.String())
		Expect(recorded()).To(Equal("2.0"))
	})

	It("shows the change without running hooks in a dry run", func() {
		install(hookDriven(binary, "1.0"))
		catalog = hookDriven(binary, "2.0")
		Expect(run("--dry-run")).To(Succeed(), diagnostics.String())
		Expect(out.String()).To(ContainSubstring("Install hooks: IDE: 1.0 -> 2.0\n"))
		Expect(installs).To(BeEmpty())
		Expect(recorded()).To(Equal("1.0"))
	})

	It("does not install an app that is not there", func() {
		catalog = hookDriven(filepath.Join(GinkgoT().TempDir(), "absent"), "2.0")
		Expect(run()).To(Succeed(), diagnostics.String())
		Expect(out.String()).To(ContainSubstring("IDE is not installed; nothing to upgrade\n"))
		Expect(installs).To(BeEmpty())
	})

	It("says why hooks without a version cannot be upgraded, and what to run", func() {
		install(hookDriven(binary, ""))
		catalog = hookDriven(binary, "")
		Expect(run()).To(MatchError(And(ContainSubstring("declare no version"), ContainSubstring(`devex uninstall --app "IDE" --keep-data`))))
		Expect(installs).To(BeEmpty())
	})

	pluginStep := func(upgrade string, selfUpdating bool) types.CrossPlatformApp {
		options := map[string]any{}
		if upgrade != "" {
			options["upgrade_command"] = upgrade
		}
		return types.CrossPlatformApp{Name: "Engine", Category: "Tools", Default: true, Install: []types.InstallOption{{
			ID: "native", Provider: types.InstallMethodPlugin, Platforms: all, SelfUpdating: selfUpdating,
			Config: map[string]any{"packages": []string{"package-manager-engine", "ensure-installed"}, "options": options},
		}}}
	}

	It("runs a plugin step's upgrade_command, also for an app installed when it was marked self-updating (#781)", func() {
		install(pluginStep("", true))
		catalog = pluginStep("package-manager-dnf upgrade engine engine-cli", false)
		Expect(run("--dry-run")).To(Succeed(), diagnostics.String())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-dnf "upgrade" "engine" "engine-cli"`))
		Expect(recorder.calls).To(BeEmpty())

		Expect(run()).To(Succeed(), diagnostics.String())
		Expect(recorder.calls).To(Equal([]string{"package-manager-dnf upgrade engine engine-cli"}))
		Expect(out.String()).To(ContainSubstring("Engine upgrade succeeded\n"))
		Expect(out.String()).NotTo(ContainSubstring("manages its own updates"))
	})

	It("reports a plugin step that fails or declares no upgrade", func() {
		catalog = pluginStep("package-manager-dnf upgrade engine", false)
		recorder.fail = "package-manager-dnf"
		Expect(run()).To(MatchError(ContainSubstring("Engine upgrade: manager failed")))

		catalog = pluginStep("", false)
		Expect(run()).To(MatchError(ContainSubstring("declares no upgrade_command")))
	})

	It("takes self_updating from the catalog for a package installed when it was marked self-updating (#781)", func() {
		app := func(selfUpdating bool) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: "Engine", Category: "Tools", Install: []types.InstallOption{{
				Provider: "apt", Platforms: all, SelfUpdating: selfUpdating, Config: map[string]any{"packages": []string{"engine"}},
			}}}
		}
		install(app(true))
		catalog = app(false)
		Expect(run()).To(Succeed(), diagnostics.String())
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade engine"}))
	})

	It("does not claim success for an item the plugin left alone or failed", func() {
		catalog = types.CrossPlatformApp{Name: "Tool", Category: "Tools", Install: []types.InstallOption{{Provider: "deb", Config: map[string]any{"url": "https://example.test/tool.deb", "packages": []string{"tool"}}}}}
		for status, message := range map[sdk.ResultStatus]string{
			sdk.StatusAlreadyInstalled: "Tool is already up to date\n",
			sdk.StatusNotInstalled:     "Tool is not installed; nothing to upgrade\n",
			sdk.StatusSkipped:          "Tool was not upgraded\n",
		} {
			out.Reset()
			recorder.results = []sdk.Result{{Item: "Tool", Status: status}}
			Expect(run()).To(Succeed(), diagnostics.String())
			Expect(out.String()).To(ContainSubstring(message))
			Expect(out.String()).NotTo(ContainSubstring("succeeded"))
		}
		out.Reset()
		recorder.results = []sdk.Result{{Item: "Tool", Status: sdk.StatusFailed, Error: "no space left"}}
		Expect(run()).To(MatchError(ContainSubstring("no space left")))
		Expect(out.String()).NotTo(ContainSubstring("succeeded"))
	})
})
