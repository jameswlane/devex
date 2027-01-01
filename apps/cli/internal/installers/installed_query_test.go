package installers

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"gopkg.in/yaml.v3"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type fakeInstalledQueryExecutor struct {
	plugins map[string]sdk.PluginMetadata
	resp    sdk.Response
	err     error
	calls   int
	lastReq sdk.Request
}

func (f *fakeInstalledQueryExecutor) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return f.plugins
}

func (f *fakeInstalledQueryExecutor) RunInstalledPlugin(_ context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	f.calls++
	f.lastReq = req
	return f.resp, f.err
}

var _ = Describe("InstalledOnHost (#1272)", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
	})

	aptApp := func(name string, pkgs ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name,
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": pkgs},
			}},
		}
	}

	It("refuses to trust a Visual Studio shell reported by a package-only plugin", func() {
		cfg := types.ProviderConfig([]string{"Microsoft.VisualStudio.Community"}, nil)
		cfg["visual_studio"] = map[string]any{"components": []string{"android"}}
		raw, err := BuildProviderItem("IDE", cfg)
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandIsInstalled)
		req.Items = append(req.Items, raw)
		for _, compatible := range []bool{false, true} {
			plugins := testhelper.NewWingetSource(GinkgoT().TempDir(), compatible)
			installed, known := installedOnHostWithExecutor(context.Background(), plugins, "IDE", "winget", cfg, req)
			Expect(known).To(Equal(compatible))
			Expect(installed).To(Equal(compatible))
		}
	})
	It("never updates an older plugin to answer whether Visual Studio is installed", func() {
		cfg := types.ProviderConfig([]string{"Microsoft.VisualStudio.Community"}, nil)
		cfg["visual_studio"] = map[string]any{"components": []string{"android"}}
		raw, err := BuildProviderItem("IDE", cfg)
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandIsInstalled)
		req.Items = append(req.Items, raw)
		plugins := &updatingWinget{WingetSource: testhelper.NewWingetSource(GinkgoT().TempDir(), false)}
		_, known := installedOnHostWithExecutor(context.Background(), plugins, "IDE", "winget", cfg, req)
		Expect(known).To(BeFalse())
		Expect(plugins.updates).To(BeZero())
	})
	It("validates Build Essential against the real Visual Studio item schema", func() {
		data, err := fs.ReadFile(os.DirFS("../../config/applications/development"), "build-essential.yaml")
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		Expect(app.SelectedOption().IsVisualStudio()).To(BeTrue())
		ctx := context.Background()
		path := buildPluginBinary(ctx, "../../../../packages/package-manager-winget", "winget-plugin")
		exec := newRealPluginSchemaExecutor(GinkgoT().TempDir(), wingetPluginName, path)
		req, err := BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
		Expect(err).NotTo(HaveOccurred())
		Expect(CheckVisualStudio(ctx, exec, req, true)).To(Succeed())
	})

	DescribeTable("queries the selected scope (#1619)", func(provider, scope, flag, want string) {
		opt := types.InstallOption{Provider: provider, Scope: scope, Config: map[string]any{"packages": []string{"cowsay==6.1"}}}
		if flag != "" {
			DeferCleanup(types.PinCatalogOSForTesting("windows"))
			opt.Config = types.ProviderConfig([]string{"Git.Git"}, map[string]any{"flags": []string{flag}})
		}
		DeferCleanup(SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			Expect(req.Options.Scope).To(Equal(want))
			Expect(string(req.Items[0])).NotTo(ContainSubstring(`"flags"`))
			return sdk.Response{Results: []sdk.Result{{Item: "Tool", Status: sdk.StatusInstalled}}}, nil
		}))
		installed, known := InstalledOnHost(context.Background(), types.CrossPlatformApp{Name: "Tool", Install: []types.InstallOption{opt}})
		Expect(known && installed).To(BeTrue())
	},
		Entry("pip user install", "pip", "user", "", "user"),
		Entry("pip default", "pip", "", "", ""),
		Entry("winget flag overrides the entry", "winget", "user", "--scope=machine", "machine"),
	)

	It("returns unknown for builtin methods and empty provider sections without calling a plugin", func() {
		called := false
		DeferCleanup(SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			called = true
			return sdk.Response{}, nil
		}))

		for _, app := range []types.CrossPlatformApp{
			{Name: "mise", Install: []types.InstallOption{{Provider: types.InstallMethodPlugin, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"package-manager-mise", "ensure-installed"}}}}},
			{Name: "custom", Install: []types.InstallOption{{Provider: "script", Platforms: []string{"linux"}, Config: map[string]any{"options": map[string]any{"command": "echo hi"}}}}},
			{Name: "empty", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}}}},
		} {
			installed, known := InstalledOnHost(context.Background(), app)
			Expect(installed).To(BeFalse(), app.Name)
			Expect(known).To(BeFalse(), app.Name)
		}
		Expect(called).To(BeFalse())
	})

	It("returns unknown in testMode when no test runner is registered", func() {
		DeferCleanup(SetProviderRequestRunnerForTesting(nil))
		EnableTestMode()
		DeferCleanup(DisableTestMode)

		installed, known := InstalledOnHost(context.Background(), aptApp("zstd", "zstd"))
		Expect(installed).To(BeFalse())
		Expect(known).To(BeFalse())
	})

	It("maps plugin result statuses and honors StatusNotInstalled even with an error", func() {
		app := aptApp("zstd", "zstd")

		DeferCleanup(SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			Expect(provider).To(Equal("apt"))
			Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
			Expect(req.Items).To(HaveLen(1))
			var item map[string]any
			Expect(json.Unmarshal(req.Items[0], &item)).To(Succeed())
			Expect(item).To(HaveKeyWithValue("id", "zstd"))
			return sdk.Response{Results: []sdk.Result{{Item: "zstd", Status: sdk.StatusInstalled}}}, nil
		}))
		installed, known := InstalledOnHost(context.Background(), app)
		Expect(installed).To(BeTrue())
		Expect(known).To(BeTrue())

		SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{{Item: "zstd", Status: sdk.StatusAlreadyInstalled}}}, nil
		})
		installed, known = InstalledOnHost(context.Background(), app)
		Expect(installed).To(BeTrue())
		Expect(known).To(BeTrue())

		SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{{Item: "zstd", Status: sdk.StatusNotInstalled}}}, errors.New("exit status 1")
		})
		installed, known = InstalledOnHost(context.Background(), app)
		Expect(installed).To(BeFalse())
		Expect(known).To(BeTrue())

		SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{{Item: "zstd", Status: sdk.StatusFailed}}}, errors.New("dpkg failed")
		})
		installed, known = InstalledOnHost(context.Background(), app)
		Expect(installed).To(BeFalse())
		Expect(known).To(BeFalse())
	})

	It("retries the installed winget executable under the host check deadline (#1556)", func() {
		exec := &fakeInstalledQueryExecutor{
			plugins: map[string]sdk.PluginMetadata{
				"package-manager-winget": {PluginInfo: sdk.PluginInfo{Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}}},
			},
			err: errors.New("exit status 0x8a150001"),
		}
		ResetUnansweredPluginsForTesting()
		DeferCleanup(ResetUnansweredPluginsForTesting)
		installed, known := installedOnHostWithExecutor(context.Background(), exec, "Browser", "winget", nil, sdk.NewRequest(sdk.CommandIsInstalled))
		Expect(installed || known).To(BeFalse())
		Expect(exec.calls).To(Equal(3))
	})

	It("requires an installed plugin advertising is-installed and respects requires-installed-binary", func() {
		app := aptApp("SQLite Libraries", "libsqlite3-dev", "sqlite3")
		req, err := BuildProviderRequest(sdk.CommandIsInstalled, []types.CrossPlatformApp{app})
		Expect(err).NotTo(HaveOccurred())

		// Missing plugin -> unknown, never invoked.
		missingExec := &fakeInstalledQueryExecutor{}
		installed, known := installedOnHostWithExecutor(context.Background(), missingExec, app.Name, "apt", app.SelectedOption().Config, req)
		Expect(installed).To(BeFalse())
		Expect(known).To(BeFalse())
		Expect(missingExec.calls).To(Equal(0))

		// Plugin without is-installed command -> unknown, never invoked.
		noCmdExec := &fakeInstalledQueryExecutor{
			plugins: map[string]sdk.PluginMetadata{
				"package-manager-apt": {PluginInfo: sdk.PluginInfo{Name: "package-manager-apt"}},
			},
		}
		installed, known = installedOnHostWithExecutor(context.Background(), noCmdExec, app.Name, "apt", app.SelectedOption().Config, req)
		Expect(installed).To(BeFalse())
		Expect(known).To(BeFalse())
		Expect(noCmdExec.calls).To(Equal(0))

		// Plugin requiring installed_binary with none declared -> unknown, never invoked.
		curlpipeExec := &fakeInstalledQueryExecutor{
			plugins: map[string]sdk.PluginMetadata{
				"package-manager-curlpipe": {PluginInfo: sdk.PluginInfo{
					Name:         "package-manager-curlpipe",
					Commands:     []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}},
					Capabilities: []string{sdk.CapabilityRequiresInstalledBinary},
				}},
			},
		}
		installed, known = installedOnHostWithExecutor(context.Background(), curlpipeExec, "Ollama", "curlpipe", map[string]any{"url": "https://example.invalid/install.sh"}, req)
		Expect(installed).To(BeFalse())
		Expect(known).To(BeFalse())
		Expect(curlpipeExec.calls).To(Equal(0))

		// Installed plugin advertising is-installed -> invoked and multi-package result honored.
		aptExec := &fakeInstalledQueryExecutor{
			plugins: map[string]sdk.PluginMetadata{
				"package-manager-apt": {PluginInfo: sdk.PluginInfo{
					Name:     "package-manager-apt",
					Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}},
				}},
			},
			resp: sdk.Response{Results: []sdk.Result{{Item: app.Name, Status: sdk.StatusNotInstalled}}},
		}
		installed, known = installedOnHostWithExecutor(context.Background(), aptExec, app.Name, "apt", app.SelectedOption().Config, req)
		Expect(installed).To(BeFalse())
		Expect(known).To(BeTrue())
		Expect(aptExec.calls).To(Equal(1))
	})
})

// updatingWinget counts the updates that an online check could start.
type updatingWinget struct {
	*testhelper.WingetSource
	updates int
}

func (w *updatingWinget) UpdatePluginForItems(context.Context, string, string, sdk.Request) (bool, error) {
	w.updates++
	return false, nil
}
