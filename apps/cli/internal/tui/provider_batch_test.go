//go:build !windows

package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func providerApp(name, provider string, packages ...string) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name: name,
		Install: []types.InstallOption{{
			Provider: provider,
			Config:   map[string]any{"packages": packages},
		}},
	}
}

func providerAppWithSources(name, provider string, packages []string, sources []map[string]any) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name: name,
		Install: []types.InstallOption{{
			Provider: provider,
			Config: map[string]any{
				"packages": packages,
				"sources":  sources,
			},
		}},
	}
}

func reqItemIDs(req sdk.Request) []string {
	ids := make([]string, 0, len(req.Items))
	for _, raw := range req.Items {
		var env struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &env)
		ids = append(ids, env.ID)
	}
	return ids
}

var _ = Describe("Provider-agnostic batching and installed queries", func() {
	var (
		recorded []struct {
			provider string
			req      sdk.Request
		}
		handler func(context.Context, string, sdk.Request) (sdk.Response, error)
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT())
		recorded = nil
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			results := make([]sdk.Result, 0, len(req.Items))
			for _, raw := range req.Items {
				var env struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &env)
				status := sdk.StatusInstalled
				if req.Command == sdk.CommandIsInstalled {
					status = sdk.StatusNotInstalled
				}
				res := sdk.Result{Item: env.ID, Status: status}
				if req.Command == "add-repository" {
					res.Data = json.RawMessage(`{"lists":"refreshed"}`)
				}
				results = append(results, res)
			}
			return sdk.Response{Results: results}, nil
		}
		orig := runProviderRequest
		runProviderRequest = func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			recorded = append(recorded, struct {
				provider string
				req      sdk.Request
			}{provider: provider, req: req})
			return handler(ctx, provider, req)
		}
		DeferCleanup(func() { runProviderRequest = orig })

		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
	})

	It("reinstalls through the selected channel when another channel left the binary behind", func() {
		ctx := context.Background()
		repo := mocks.NewMockRepository()
		app := providerApp("probe", "apt", "probe")
		app.Verify.Binary = "sudo" // recorder's executable
		Expect(BinaryPresent(app.SelectedOption())).To(BeTrue())
		apps := []types.CrossPlatformApp{app}
		Expect(repo.Set(lifecycleKey(app.Name), "incomplete:curlpipe")).To(Succeed())
		Expect(PreviewInstalledApps(ctx, repo, apps, nil, nil)).To(BeEmpty())
		si := NewStreamingInstaller(nil, repo, ctx, config.CrossPlatformSettings{})
		DeferCleanup(si.cancel)
		Expect(si.InstallApps(ctx, apps, config.CrossPlatformSettings{})).To(Succeed())
		Expect(recorded).To(HaveLen(1))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandInstall))
		Expect(recorded[0].provider).To(Equal("apt"))
		Expect(repo.Get(lifecycleKey(app.Name))).To(Equal("complete"))
		Expect(repo.GetApp(app.Name)).NotTo(BeNil())
	})

	DescribeTable("retries the package step after a failed recovery with a leftover binary", func(batch bool) {
		ctx := context.Background()
		repo := mocks.NewMockRepository()
		app := providerApp("probe", "apt", "probe")
		app.Verify.Binary = "sudo"
		apps := []types.CrossPlatformApp{app}
		key := lifecycleKey(app.Name)
		Expect(repo.Set(key, "incomplete:curlpipe")).To(Succeed())
		if batch {
			first := NewStreamingInstaller(nil, repo, ctx, config.CrossPlatformSettings{})
			DeferCleanup(first.cancel)
			original := handler
			handler = func(context.Context, string, sdk.Request) (sdk.Response, error) {
				return sdk.Response{Results: []sdk.Result{{Item: app.Name, Status: sdk.StatusFailed, Error: "interrupted"}}}, nil
			}
			Expect(first.InstallApps(ctx, apps, config.CrossPlatformSettings{})).To(HaveOccurred())
			handler, recorded = original, nil
		} else {
			StartLifecycle(repo, app)(errors.New("interrupted"))
		}
		retry := NewStreamingInstaller(nil, repo, ctx, config.CrossPlatformSettings{})
		DeferCleanup(retry.cancel)
		Expect(retry.InstallApps(ctx, apps, config.CrossPlatformSettings{})).To(Succeed())
		Expect(recorded).To(HaveLen(1))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandInstall))
		Expect(repo.Get(key)).To(Equal("complete"))
	}, Entry("plain", false), Entry("batch", true))

	download := func(name, provider string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Tools", Description: name, Install: []types.InstallOption{{
			Provider: provider,
			Scope:    "user",
			Config:   map[string]any{"url": "https://example.invalid/" + name},
		}}}
	}

	It("installs download providers per app so each item keeps its install scope", func() {
		apps := []types.CrossPlatformApp{download("one", "curlpipe"), download("two", "curlpipe"), download("three", "deb"), download("four", "deb")}
		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		DeferCleanup(si.cancel)
		Expect(si.preparePackageRun(context.Background(), apps, apps, GinkgoT().TempDir())).To(Succeed())
		for _, call := range recorded {
			Expect(call.req.Command).NotTo(Equal(sdk.CommandInstall), call.provider)
		}
	})

	It("batches flatpak apps only with apps at the same install scope (#865)", func() {
		type batch struct {
			scope    string
			packages []string
		}
		var batches []batch
		original := installPackagesWithPlugin
		installPackagesWithPlugin = func(ctx context.Context, method, _ string, packages, _ []string) error {
			_, deadline := ctx.Deadline()
			Expect(deadline).To(BeTrue(), "the batch runs under the install deadline")
			batches = append(batches, batch{scope: installers.ItemScopeForTesting(ctx), packages: packages})
			return nil
		}
		DeferCleanup(func() { installPackagesWithPlugin = original })
		flatpak := func(name, scope string) types.CrossPlatformApp {
			app := providerApp(name, "flatpak", "org.example."+name)
			app.Category, app.Description = "Tools", name
			app.Install[0].Scope = scope
			return app
		}
		run := func(apps ...types.CrossPlatformApp) *StreamingInstaller {
			batches = nil
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.preparePackageRun(context.Background(), apps, apps, GinkgoT().TempDir())).To(Succeed())
			return si
		}

		si := run(flatpak("one", "user"), flatpak("two", "system"), flatpak("three", "user"))
		Expect(batches).To(Equal([]batch{{scope: "user", packages: []string{"org.example.one", "org.example.three"}}}))
		Expect(si.batch.batchInstalled).NotTo(HaveKey("two"))

		// The first app sets the batch scope; the user apps then install
		// on their own, each at its own scope.
		si = run(flatpak("two", "system"), flatpak("one", "user"), flatpak("three", "user"))
		Expect(batches).To(BeEmpty())
		Expect(si.batch.batchInstalled).To(BeEmpty())
	})

	It("counts an app as installed only at its own install scope", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Fallback("flatpak", sdktest.Response{ExitCode: 1})
		var scopes []string
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			scopes = append(scopes, req.Options.Scope)
			status := sdk.StatusNotInstalled
			if req.Options.Scope != "user" {
				status = sdk.StatusInstalled // only the system installation has them
			}
			ids := reqItemIDs(req)
			results := make([]sdk.Result, 0, len(ids))
			for _, id := range ids {
				results = append(results, sdk.Result{Item: id, Status: status})
			}
			return sdk.Response{Results: results}, nil
		}
		scoped := map[string]string{"mine": "user", "shared": "system", "any": ""}
		apps := make([]types.CrossPlatformApp, 0, len(scoped))
		for name, scope := range scoped {
			app := providerApp(name, "flatpak", "org.example."+name)
			app.Category, app.Description = "Tools", name
			app.Install[0].Scope = scope
			apps = append(apps, app)
		}

		Expect(installedProviderApps(context.Background(), "flatpak", apps, nil)).To(Equal(map[string]bool{"shared": true, "any": true}))
		Expect(scopes).To(ConsistOf("user", "system", ""))
		// Without the plugin's item schema, flatpak itself is asked.
		Expect(InstalledApps(context.Background(), apps)).To(BeEmpty())
		Expect(recorder.Calls("flatpak")).To(ConsistOf(
			sdktest.Call{Args: []string{"info", "--user", "org.example.mine"}},
			sdktest.Call{Args: []string{"info", "--system", "org.example.shared"}},
			sdktest.Call{Args: []string{"info", "org.example.any"}},
		))
	})

	It("asks download providers whether their apps are installed", func() {
		apps := []types.CrossPlatformApp{download("one", "curlpipe"), download("three", "deb"), download("four", "appimage")}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			ids := reqItemIDs(req)
			results := make([]sdk.Result, 0, len(ids))
			for _, id := range ids {
				results = append(results, sdk.Result{Item: id, Status: sdk.StatusInstalled})
			}
			return sdk.Response{Results: results}, nil
		}
		Expect(InstalledApps(context.Background(), apps)).To(SatisfyAll(HaveKey("one"), HaveKey("three"), HaveKey("four")))
	})

	It("installs a run whose apt apps can all batch in one plugin call without a preparation call, and maps per-item outcomes", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
			providerApp("ripgrep", "apt", "ripgrep"),
		}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusNotInstalled},
					{Item: "jq", Status: sdk.StatusInstalled},
					{Item: "ripgrep", Status: sdk.StatusNotInstalled},
				}}, nil
			case "add-repository":
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
					{Item: "ripgrep", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
				}}, nil
			default:
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusInstalled},
					{Item: "ripgrep", Status: sdk.StatusFailed, Error: "unable to locate package"},
				}}, errors.New("ripgrep failed")
			}
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.Preinstalled).To(HaveKey("jq"))
		Expect(batch.BatchInstalled).To(HaveKey("GitHub CLI"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("ripgrep"))
		Expect(batch.BatchErrors["ripgrep"]).To(MatchError(ContainSubstring("unable to locate package")))

		// Call sequence: is-installed, then one combined install that writes the
		// sources and refreshes itself (no add-repository, no skip_update).
		Expect(recorded).To(HaveLen(2))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[0].req.Items).To(HaveLen(3))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"GitHub CLI", "ripgrep"}))
		Expect(string(recorded[1].req.Settings)).NotTo(ContainSubstring("skip_update"))
		// Provider section (including sources) was forwarded verbatim without CLI inspection.
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"id":"GitHub CLI"`))
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"https://cli.github.com/packages"`))
	})

	It("installs mise tools in one plugin call when the only unfinished prerequisite is the app that bootstraps mise", func() {
		miseTool := func(name, tool, version string, deps ...string) types.CrossPlatformApp {
			return types.CrossPlatformApp{
				Name:      name,
				DependsOn: deps,
				Install: []types.InstallOption{{
					Provider: "mise",
					Config:   map[string]any{"tools": []any{map[string]any{"tool": tool, "version": version}}},
				}},
			}
		}
		apps := []types.CrossPlatformApp{
			{Name: "mise", Install: []types.InstallOption{{
				Provider: "plugin",
				Config:   map[string]any{"packages": []string{"package-manager-mise", sdk.CommandEnsureInstalled}},
			}}},
			{Name: "Rust", Install: []types.InstallOption{{
				Provider: "plugin",
				Config:   map[string]any{"packages": []string{"tool-rust", "setup"}},
			}}},
			miseTool("Node.js", "node", "lts", "mise"),
			miseTool("Go", "go", "latest", "mise"),
			miseTool("Python", "python", "latest", "mise"),
			miseTool("cargo-edit", "cargo:cargo-edit", "latest", "mise", "Rust"),
		}

		// Drive the run planner directly: test mode reports only the native
		// package managers as installed plugins.
		ctx := context.Background()
		si := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si.cancel()
		Expect(si.preparePackageRun(ctx, apps, apps, "")).To(Succeed())
		Expect(si.batch.batchInstalled).To(HaveKey("Node.js"))
		Expect(si.batch.batchInstalled).To(HaveKey("Go"))
		Expect(si.batch.batchInstalled).To(HaveKey("Python"))
		// The mise app still runs its own lane; an app that also waits on a
		// different unfinished prerequisite stays per-app.
		Expect(si.batch.batchInstalled).NotTo(HaveKey("mise"))
		Expect(si.batch.batchInstalled).NotTo(HaveKey("cargo-edit"))

		var installs []sdk.Request
		for _, call := range recorded {
			if call.provider == "mise" && call.req.Command == sdk.CommandInstall {
				installs = append(installs, call.req)
			}
		}
		Expect(installs).To(HaveLen(1))
		Expect(reqItemIDs(installs[0])).To(Equal([]string{"Node.js", "Go", "Python"}))
	})

	It("sends each combined install the scope its apps' options set and keeps other scopes out (#1020)", func() {
		miseTool := func(name, scope string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{
				Provider: "mise",
				Scope:    scope,
				Config:   map[string]any{"tools": []any{map[string]any{"tool": name, "version": "latest"}}},
			}}}
		}
		aptApp := func(name, scope string) types.CrossPlatformApp {
			app := providerAppWithSources(name, "apt", []string{name}, []map[string]any{{"name": name + "-src"}})
			app.Install[0].Scope = scope
			return app
		}
		apps := []types.CrossPlatformApp{
			miseTool("node", "system"), miseTool("go", "user"), miseTool("python", "system"),
			aptApp("eza", "system"), aptApp("jq", "user"), aptApp("gh", "system"),
		}
		ctx := context.Background()
		si := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si.cancel()
		Expect(si.preparePackageRun(ctx, apps, apps, "")).To(Succeed())

		installs := map[string]sdk.Request{}
		for _, call := range recorded {
			if call.req.Command == sdk.CommandInstall {
				Expect(installs).NotTo(HaveKey(call.provider))
				installs[call.provider] = call.req
			}
		}
		Expect(reqItemIDs(installs["mise"])).To(Equal([]string{"node", "python"}))
		Expect(installs["mise"].Options.Scope).To(Equal("system"))
		Expect(reqItemIDs(installs["apt"])).To(Equal([]string{"eza", "gh"}))
		Expect(installs["apt"].Options.Scope).To(Equal("system"))
		Expect(si.batch.batchInstalled).NotTo(HaveKey("go"))
		Expect(si.batch.batchInstalled).NotTo(HaveKey("jq"))
	})

	It("keeps mise tools per-app when policy leaves out the app that bootstraps mise", func() {
		bootstrap := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{{
			Provider: "plugin",
			Config:   map[string]any{"packages": []string{"package-manager-mise", sdk.CommandEnsureInstalled}},
		}}}
		tool := func(name, id string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: []string{"mise"}, Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": id}}},
			}}}
		}
		apps := []types.CrossPlatformApp{bootstrap, tool("Go", "go"), tool("Python", "python")}

		ctx := context.Background()
		si := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si.cancel()
		Expect(si.preparePackageRun(ctx, apps, apps[1:], "")).To(Succeed())
		Expect(si.batch.batchInstalled).To(BeEmpty())
	})

	It("keeps mise tools per-app when the app that bootstraps mise fails a system requirement", func() {
		bootstrap := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{{
			Provider:           "plugin",
			Config:             map[string]any{"packages": []string{"package-manager-mise", sdk.CommandEnsureInstalled}},
			SystemRequirements: types.SystemRequirements{RequiredCommands: []string{"devex-no-such-command-860"}},
		}}}
		tool := func(name, id string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: []string{"mise"}, Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": id}}},
			}}}
		}
		apps := []types.CrossPlatformApp{bootstrap, tool("Go", "go"), tool("Python", "python")}

		ctx := context.Background()
		si := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si.cancel()
		Expect(si.preparePackageRun(ctx, apps, apps, "")).To(Succeed())
		Expect(si.batch.batchInstalled).To(BeEmpty())
	})

	It("batches mise tools when mise depends on curl and curl is not in the run or is preinstalled (#1191)", func() {
		bootstrap := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{{
			Provider:  "plugin",
			DependsOn: []string{"curl"},
			Config:    map[string]any{"packages": []string{"package-manager-mise", sdk.CommandEnsureInstalled}},
		}}}
		tool := func(name, id string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: []string{"mise"}, Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": id}}},
			}}}
		}

		// curl not in the run (e.g. already on PATH or on macOS): mise tools still batch.
		ctx := context.Background()
		apps := []types.CrossPlatformApp{bootstrap, tool("Go", "go"), tool("Python", "python")}
		si := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si.cancel()
		Expect(si.preparePackageRun(ctx, apps, apps, "")).To(Succeed())
		Expect(si.batch.batchInstalled).To(HaveKey("Go"))
		Expect(si.batch.batchInstalled).To(HaveKey("Python"))

		// curl in the run and already preinstalled: mise tools still batch.
		recorded = nil
		curl := providerApp("curl", "apt", "curl")
		handler = func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			results := make([]sdk.Result, 0, len(req.Items))
			for _, id := range reqItemIDs(req) {
				status := sdk.StatusInstalled
				if req.Command == sdk.CommandIsInstalled && provider != "apt" {
					status = sdk.StatusNotInstalled
				}
				results = append(results, sdk.Result{Item: id, Status: status})
			}
			return sdk.Response{Results: results}, nil
		}
		appsWithPreinstalledCurl := []types.CrossPlatformApp{curl, bootstrap, tool("Go", "go"), tool("Python", "python")}
		si2 := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si2.cancel()
		Expect(si2.preparePackageRun(ctx, appsWithPreinstalledCurl, appsWithPreinstalledCurl, "")).To(Succeed())
		Expect(si2.batch.preinstalled).To(HaveKey("curl"))
		Expect(si2.batch.batchInstalled).To(HaveKey("Go"))
		Expect(si2.batch.batchInstalled).To(HaveKey("Python"))
	})

	It("keeps mise tools per-app when mise depends on an unfinished curl in the run (#1191)", func() {
		curl := providerApp("curl", "apt", "curl")
		bootstrap := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{{
			Provider:  "plugin",
			DependsOn: []string{"curl"},
			Config:    map[string]any{"packages": []string{"package-manager-mise", sdk.CommandEnsureInstalled}},
		}}}
		tool := func(name, id string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: []string{"mise"}, Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": id}}},
			}}}
		}
		apps := []types.CrossPlatformApp{curl, bootstrap, tool("Go", "go"), tool("Python", "python")}

		ctx := context.Background()
		si := NewStreamingInstaller(nil, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer si.cancel()
		Expect(si.preparePackageRun(ctx, apps, apps, "")).To(Succeed())
		Expect(si.batch.batchInstalled).NotTo(HaveKey("Go"))
		Expect(si.batch.batchInstalled).NotTo(HaveKey("Python"))
		for _, call := range recorded {
			Expect(call.provider == "mise" && call.req.Command == sdk.CommandInstall).To(BeFalse())
		}
	})

	It("batches apps with config files, themes, or post-install hooks and keeps an unfinished dependency chain per app", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
			providerApp("curl", "apt", "curl"),
		}
		apps[0].DependsOn = []string{"jq"}
		apps[0].Install[0].ConfigFiles = []types.ConfigFile{{Source: "a", Destination: "b"}}
		apps[0].Install[0].Hooks.PostInstall = []types.InstallCommand{{Shell: "echo post"}}
		apps[1].DependsOn = []string{"curl"}
		apps[2].Install[0].Themes = []types.Theme{{Name: "dark"}}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		// curl has no prerequisite and batches; GitHub CLI and jq wait for
		// theirs on the scheduler path.
		Expect(batch.BatchInstalled).To(HaveKey("curl"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("jq"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("GitHub CLI"))

		Expect(recorded).To(HaveLen(3))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal("add-repository"))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[2].req)).To(Equal([]string{"curl"}))
		Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"skip_update":true`))
	})

	It("performs exactly one prep call carrying all apt apps and one combined install in a mixed run", func() {
		eza := providerAppWithSources("eza", "apt", []string{"eza"}, []map[string]any{{"name": "gierens"}})
		gh := providerAppWithSources("github-cli", "apt", []string{"gh"}, []map[string]any{{"name": "github-cli"}})
		gh.Install[0].ConfigFiles = []types.ConfigFile{{Source: "s", Destination: "d"}}

		hooked := providerAppWithSources("hooked", "apt", []string{"hooked"}, []map[string]any{{"name": "hooked-src"}})
		hooked.Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "echo pre"}}

		dependent := providerApp("dependent", "apt", "dep-pkg")
		dependent.DependsOn = []string{"hooked"}

		conflictA := providerApp("conflict-a", "apt", "pkg-a")
		conflictA.Conflicts = []string{"conflict-b"}
		conflictB := providerApp("conflict-b", "apt", "pkg-b")

		apps := []types.CrossPlatformApp{eza, gh, hooked, dependent, conflictA, conflictB}
		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())

		Expect(batch.BatchInstalled).To(HaveKey("eza"))
		Expect(batch.BatchInstalled).To(HaveKey("github-cli"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("hooked"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("dependent"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("conflict-a"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("conflict-b"))
		Expect(batch.RefreshedProviders).To(HaveKey("apt"))

		// Call sequence: is-installed, one add-repository for ALL 6 apt apps (no skip_update),
		// and one combined install for eza + github-cli with skip_update:true.
		Expect(recorded).To(HaveLen(3))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal("add-repository"))
		Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"eza", "github-cli", "hooked", "dependent", "conflict-a", "conflict-b"}))
		Expect(string(recorded[1].req.Settings)).NotTo(ContainSubstring("skip_update"))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[2].req)).To(Equal([]string{"eza", "github-cli"}))
		Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"skip_update":true`))
	})

	It("sends one add-repository prep call when all apps are per-app with no item sources (settings-only sources case) and passes skip_update to per-app installs", func() {
		appA := providerApp("app-a", "apt", "pkg-a")
		appA.Conflicts = []string{"app-b"}
		appB := providerApp("app-b", "apt", "pkg-b")

		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		defer si.cancel()
		err := si.InstallApps(context.Background(), []types.CrossPlatformApp{appA, appB}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())

		// Calls: is-installed, one add-repository carrying both per-app items (so plugin merges
		// settings.sources and refreshes once), then two per-app installs each with skip_update:true.
		Expect(recorded).To(HaveLen(4))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal("add-repository"))
		Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"app-a", "app-b"}))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"skip_update":true`))
		Expect(recorded[3].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(recorded[3].req.Settings)).To(ContainSubstring(`"skip_update":true`))
	})

	It("keeps a dependent out of the combined install so a failed prerequisite never leaves it installed alone", func() {
		prereq := providerAppWithSources("prereq", "apt", []string{"prereq-pkg"}, []map[string]any{{"name": "prereq-src"}})
		dependent := providerApp("dependent", "apt", "dep-pkg")
		dependent.DependsOn = []string{"prereq"}
		independent := providerApp("independent", "apt", "ind-pkg")
		// The dependent's unfinished prerequisite keeps it per app, so the
		// run needs the preparation call.

		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{}, nil
			case "add-repository":
				return sdk.Response{Results: []sdk.Result{
					{Item: "prereq", Status: sdk.StatusFailed, Error: "bad key fingerprint", Data: json.RawMessage(`{"lists":"refreshed"}`)},
					{Item: "dependent", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
					{Item: "independent", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
				}}, errors.New("prereq failed")
			default:
				results := make([]sdk.Result, 0, len(req.Items))
				for _, id := range reqItemIDs(req) {
					results = append(results, sdk.Result{Item: id, Status: sdk.StatusInstalled})
				}
				return sdk.Response{Results: results}, nil
			}
		}

		batch, err := PreparePackageBatch(context.Background(), []types.CrossPlatformApp{prereq, dependent, independent}, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.RefreshedProviders).To(HaveKey("apt"))
		Expect(batch.BatchInstalled).To(HaveKey("independent"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("prereq"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("dependent"))
		Expect(batch.BatchErrors["prereq"]).To(MatchError(ContainSubstring("bad key fingerprint")))

		// Combined install carried only independent (with skip_update:true);
		// the dependent waits for its prerequisite on the scheduler path.
		Expect(recorded).To(HaveLen(3))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[2].req)).To(Equal([]string{"independent"}))
		Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"skip_update":true`))
	})

	It("never sends a dependent in the combined install with its prerequisite, so a failed per-item retry can't install it alone", func() {
		prereq := providerApp("prereq", "apt", "prereq-pkg")
		dependent := providerApp("dependent", "apt", "dep-pkg")
		dependent.DependsOn = []string{"prereq"}

		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			results := make([]sdk.Result, 0, len(req.Items))
			for _, id := range reqItemIDs(req) {
				if req.Command == sdk.CommandInstall && id == "prereq" {
					results = append(results, sdk.Result{Item: id, Status: sdk.StatusFailed, Error: "dpkg failed"})
					continue
				}
				results = append(results, sdk.Result{Item: id, Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)})
			}
			return sdk.Response{Results: results}, nil
		}

		batch, err := PreparePackageBatch(context.Background(), []types.CrossPlatformApp{prereq, dependent}, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).NotTo(HaveKey("dependent"))
		for _, call := range recorded {
			if call.req.Command == sdk.CommandInstall {
				Expect(reqItemIDs(call.req)).NotTo(ContainElement("dependent"))
			}
		}
	})

	It("sends no skip_update anywhere and installs each app on its own when the prep call fails without results", func() {
		appA := providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
			{"name": "github-cli", "uri": "https://cli.github.com/packages"},
		})
		appB := providerApp("jq", "apt", "jq")
		// A conflict keeps both apps out of the batch, so the run needs the
		// preparation call.
		appB.Conflicts = []string{"GitHub CLI"}

		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{}, nil
			case "add-repository":
				return sdk.Response{}, errors.New("plugin crashed")
			default:
				results := make([]sdk.Result, 0, len(req.Items))
				for _, id := range reqItemIDs(req) {
					results = append(results, sdk.Result{Item: id, Status: sdk.StatusInstalled})
				}
				return sdk.Response{Results: results}, nil
			}
		}

		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		defer si.cancel()
		err := si.InstallApps(context.Background(), []types.CrossPlatformApp{appA, appB}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())

		// Calls: is-installed, failed add-repository (no results), then two individual installs with NO skip_update.
		Expect(recorded).To(HaveLen(4))
		Expect(recorded[1].req.Command).To(Equal("add-repository"))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(recorded[2].req.Settings)).NotTo(ContainSubstring("skip_update"))
		Expect(recorded[3].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(recorded[3].req.Settings)).NotTo(ContainSubstring("skip_update"))
	})

	It("fails all apps without marking refreshed when add-repository reports lists failed", func() {
		ripgrep := providerApp("ripgrep", "apt", "ripgrep")
		ripgrep.Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "true"}}
		apps := []types.CrossPlatformApp{providerApp("jq", "apt", "jq"), ripgrep}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == "add-repository" {
				return sdk.Response{Results: []sdk.Result{
					{Item: "jq", Status: sdk.StatusFailed, Error: "mirror unreachable", Data: json.RawMessage(`{"lists":"failed"}`)},
					{Item: "ripgrep", Status: sdk.StatusFailed, Error: "mirror unreachable", Data: json.RawMessage(`{"lists":"failed"}`)},
				}}, errors.New("mirror unreachable")
			}
			return sdk.Response{}, nil
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.RefreshedProviders).NotTo(HaveKey("apt"))
		Expect(batch.BatchErrors["jq"]).To(MatchError(ContainSubstring("mirror unreachable")))
		Expect(batch.BatchErrors["ripgrep"]).To(MatchError(ContainSubstring("mirror unreachable")))
		// No combined install was attempted.
		Expect(recorded).To(HaveLen(2))
	})

	It("fails only the app whose source failed in TUI and still schedules and installs the other app with skip_update", func() {
		badApp := providerAppWithSources("bad-app", "apt", []string{"bad"}, []map[string]any{{"name": "bad-src"}})
		badApp.Conflicts = []string{"good-app"}
		goodApp := providerAppWithSources("good-app", "apt", []string{"good"}, []map[string]any{{"name": "good-src"}})

		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{}, nil
			case "add-repository":
				return sdk.Response{Results: []sdk.Result{
					{Item: "bad-app", Status: sdk.StatusFailed, Error: "bad key fingerprint", Data: json.RawMessage(`{"lists":"refreshed"}`)},
					{Item: "good-app", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
				}}, errors.New("bad-app failed")
			default:
				return sdk.Response{Results: []sdk.Result{
					{Item: "good-app", Status: sdk.StatusInstalled},
				}}, nil
			}
		}

		repo := &MockRepository{}
		si := NewStreamingInstaller(nil, repo, context.Background(), config.CrossPlatformSettings{})
		defer si.cancel()

		err := si.InstallApps(context.Background(), []types.CrossPlatformApp{badApp, goodApp}, config.CrossPlatformSettings{})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("bad key fingerprint"))

		var installIDs []string
		for _, call := range recorded {
			if call.req.Command == sdk.CommandInstall {
				Expect(string(call.req.Settings)).To(ContainSubstring(`"skip_update":true`))
				installIDs = append(installIDs, reqItemIDs(call.req)...)
			}
		}
		Expect(installIDs).To(Equal([]string{"good-app"}))
		_, goodErr := repo.GetApp("good-app")
		Expect(goodErr).NotTo(HaveOccurred())
		_, badErr := repo.GetApp("bad-app")
		Expect(badErr).To(HaveOccurred())
	})

	It("keeps a schema failure and installs the valid apps one at a time without skip_update when the combined install returns no results (round 4 item 4)", func() {
		stale := providerAppWithSources("stale-app", "apt", []string{"stale"}, []map[string]any{{"name": "stale-src"}})
		jq := providerApp("jq", "apt", "jq")
		rg := providerApp("ripgrep", "apt", "ripgrep")

		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{}, nil
			case sdk.CommandInstall:
				if len(req.Items) == 1 {
					return sdk.Response{Results: []sdk.Result{{Item: reqItemIDs(req)[0], Status: sdk.StatusInstalled}}}, nil
				}
				// What the dispatcher returns when one item fails the schema gate
				// and the plugin crashes for the rest: only the gate's failure,
				// plus an error marked as "no results".
				return sdk.Response{Results: []sdk.Result{
					{Item: "stale-app", Status: sdk.StatusFailed, Error: `package-manager-apt 0.2.0 does not understand "sources"`},
				}}, fmt.Errorf("%w: plugin crashed", installers.ErrProviderNoResults)
			default:
				results := make([]sdk.Result, 0, len(req.Items))
				for _, id := range reqItemIDs(req) {
					results = append(results, sdk.Result{Item: id, Status: sdk.StatusInstalled})
				}
				return sdk.Response{Results: results}, nil
			}
		}

		batch, err := PreparePackageBatch(context.Background(), []types.CrossPlatformApp{stale, jq, rg}, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchErrors["stale-app"]).To(MatchError(ContainSubstring(`does not understand "sources"`)))
		Expect(batch.BatchErrors).NotTo(HaveKey("jq"))
		Expect(batch.BatchErrors).NotTo(HaveKey("ripgrep"))
		Expect(batch.RefreshedProviders).NotTo(HaveKey("apt"))
		Expect(batch.BatchInstalled).To(BeEmpty())
		// is-installed and the failed combined install only.
		Expect(recorded).To(HaveLen(2))

		recorded = nil
		repo := &MockRepository{}
		si := NewStreamingInstaller(nil, repo, context.Background(), config.CrossPlatformSettings{})
		defer si.cancel()
		err = si.InstallApps(context.Background(), []types.CrossPlatformApp{stale, jq, rg}, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(ContainSubstring(`does not understand "sources"`)))

		// The combined install crashes; jq and ripgrep then install on their own.
		var installCalls []sdk.Request
		for _, call := range recorded {
			if call.req.Command == sdk.CommandInstall {
				Expect(string(call.req.Settings)).NotTo(ContainSubstring("skip_update"))
				installCalls = append(installCalls, call.req)
			}
		}
		Expect(installCalls).To(HaveLen(3))
		Expect(installCalls[0].Items).To(HaveLen(3))
		singleIDs := make([]string, 0, len(installCalls)-1)
		for _, req := range installCalls[1:] {
			Expect(req.Items).To(HaveLen(1))
			singleIDs = append(singleIDs, reqItemIDs(req)...)
		}
		Expect(singleIDs).To(ConsistOf("jq", "ripgrep"))
		_, jqErr := repo.GetApp("jq")
		Expect(jqErr).NotTo(HaveOccurred())
		_, staleErr := repo.GetApp("stale-app")
		Expect(staleErr).To(HaveOccurred())
	})

	It("batches the catalog Docker apt entry with other apt apps in one combined install call", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:           "linux",
			Distribution: "ubuntu",
			Architecture: "amd64",
		}))

		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "docker.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var dockerApp types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &dockerApp)).To(Succeed())

		apps := []types.CrossPlatformApp{
			providerApp("git", "apt", "git"),
			dockerApp,
		}
		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).To(HaveKey("git"))
		Expect(batch.BatchInstalled).To(HaveKey("Docker"))

		// Docker's post_install group hook does not block batching, so the run
		// sends one combined install call (after the installed probe) with no
		// extra add-repository call.
		Expect(recorded).To(HaveLen(2))
		Expect(recorded[0].provider).To(Equal("apt"))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].provider).To(Equal("apt"))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"git", "Docker"}))
		Expect(string(recorded[1].req.Items[1])).To(ContainSubstring(`"suites":["{codename}"]`))
		Expect(string(recorded[1].req.Items[1])).To(ContainSubstring(`"key_fingerprint":"9DC858229FC7DD38854AE2D88D81803C0EBFCD88"`))
	})

	It("queries installed apt apps through one plugin is-installed call", func() {
		apps := []types.CrossPlatformApp{
			providerApp("git", "apt", "git"),
			providerApp("curl", "apt", "curl"),
		}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{
				{Item: "git", Status: sdk.StatusInstalled},
				{Item: "curl", Status: sdk.StatusNotInstalled},
			}}, nil
		}

		got := InstalledApps(context.Background(), apps)
		Expect(got).To(Equal(map[string]bool{"git": true}))
		Expect(recorded).To(HaveLen(1))
		Expect(recorded[0].provider).To(Equal("apt"))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
	})

	Describe("picking batch paths from plugin declarations (#900)", func() {
		pin := func(infos map[string]sdk.PluginInfo) {
			DeferCleanup(installers.SetProviderPluginInfoForTesting(infos))
		}
		aptLike := sdk.PluginInfo{
			Schemas:      []string{"item", "settings"},
			Capabilities: []string{sdk.CapabilityBatchInstall},
			Commands:     []sdk.PluginCommand{{Name: sdk.CommandAddRepository}},
		}
		mixedRun := func(provider string) []types.CrossPlatformApp {
			eza := providerAppWithSources("eza", provider, []string{"eza"}, []map[string]any{{"name": "gierens"}})
			gh := providerAppWithSources("github-cli", provider, []string{"gh"}, []map[string]any{{"name": "github-cli"}})
			hooked := providerAppWithSources("hooked", provider, []string{"hooked"}, []map[string]any{{"name": "hooked-src"}})
			hooked.Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "echo pre"}}
			return []types.CrossPlatformApp{eza, gh, hooked}
		}
		commands := func() []string {
			out := make([]string, 0, len(recorded))
			for _, call := range recorded {
				out = append(out, call.provider+" "+call.req.Command)
			}
			return out
		}

		It("prepares sources and batches items for any provider whose plugin declares it", func() {
			pin(map[string]sdk.PluginInfo{"zpm": aptLike})
			apps := mixedRun("zpm")
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.preparePackageRun(context.Background(), apps, apps, GinkgoT().TempDir())).To(Succeed())

			Expect(commands()).To(Equal([]string{"zpm " + sdk.CommandIsInstalled, "zpm " + sdk.CommandAddRepository, "zpm " + sdk.CommandInstall}))
			Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"eza", "github-cli", "hooked"}))
			Expect(reqItemIDs(recorded[2].req)).To(Equal([]string{"eza", "github-cli"}))
			Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"skip_update":true`))
			Expect(si.batch.refreshedProviders).To(HaveKey("zpm"))
		})

		It("batches items without a sources call when the plugin declares no add-repository", func() {
			itemsOnly := aptLike
			itemsOnly.Commands = nil
			pin(map[string]sdk.PluginInfo{"apt": itemsOnly})
			apps := mixedRun("apt")
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.preparePackageRun(context.Background(), apps, apps, GinkgoT().TempDir())).To(Succeed())

			Expect(commands()).To(Equal([]string{"apt " + sdk.CommandIsInstalled, "apt " + sdk.CommandInstall}))
			Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"eza", "github-cli"}))
			Expect(string(recorded[1].req.Settings)).NotTo(ContainSubstring("skip_update"))
		})

		It("installs apt apps one at a time when its plugin declares no batch-install", func() {
			noBatch := aptLike
			noBatch.Capabilities = nil
			pin(map[string]sdk.PluginInfo{"apt": noBatch})
			apps := mixedRun("apt")
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.preparePackageRun(context.Background(), apps, apps, GinkgoT().TempDir())).To(Succeed())

			Expect(commands()).To(Equal([]string{"apt " + sdk.CommandIsInstalled}))
			Expect(si.batch.batchInstalled).To(BeEmpty())
		})

		It("batches package names for a plugin that declares batch-install without the item schema", func() {
			pin(map[string]sdk.PluginInfo{"zpk": {Capabilities: []string{sdk.CapabilityBatchInstall}}, "flatpak": {}})
			var batches [][]string
			var methods []string
			original := installPackagesWithPlugin
			installPackagesWithPlugin = func(_ context.Context, method, _ string, packages, _ []string) error {
				methods = append(methods, method)
				batches = append(batches, packages)
				return nil
			}
			DeferCleanup(func() { installPackagesWithPlugin = original })
			apps := []types.CrossPlatformApp{
				providerApp("one", "zpk", "org.example.one"), providerApp("two", "zpk", "org.example.two"),
				providerApp("three", "flatpak", "org.example.three"), providerApp("four", "flatpak", "org.example.four"),
			}
			si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
			DeferCleanup(si.cancel)
			Expect(si.preparePackageRun(context.Background(), apps, apps, GinkgoT().TempDir())).To(Succeed())

			Expect(methods).To(Equal([]string{"zpk"}))
			Expect(batches).To(Equal([][]string{{"org.example.one", "org.example.two"}}))
			Expect(si.batch.batchInstalled).To(SatisfyAll(HaveKey("one"), HaveKey("two"), Not(HaveKey("three")), Not(HaveKey("four"))))
		})
	})

	It("keeps in-run dependencies when a dependency resolves to a channel with a different command (#810)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		dep, err := types.CrossPlatformApp{
			Name: "GitHub CLI",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"gh"}}},
				{ID: "alt", Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"github-cli"}}},
			},
		}.WithChannel("alt")
		Expect(err).NotTo(HaveOccurred())
		consumer := providerApp("Claude Squad", "apt", "claude-squad")
		consumer.DependsOn = []string{"gh"}
		Expect(InRunDependencies([]types.CrossPlatformApp{consumer, dep})).To(Equal(map[string][]string{
			"Claude Squad": {"GitHub CLI"},
		}))
	})

	It("forces an apt list refresh after a pre_install hook instead of sending skip_update (#841)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}))
		DeferCleanup(providers.PinForTesting(providers.Provider{
			Name:         "apt",
			Plugin:       "package-manager-apt",
			Platforms:    []string{providers.Linux},
			CatalogKnown: true,
			Catalog:      sdk.CatalogPolicy{Structured: true, RefreshLists: true},
		}))

		var (
			mu     sync.Mutex
			events []string
		)
		recordEvent := func(ev string) {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
		}

		homeDir := GinkgoT().TempDir()
		origResolver, origAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = origResolver, origAdapter
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: homeDir}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: homeDir}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}
		sdk.DefaultPrivilegeAdapter = privilegeAdapterFunc(func(_ context.Context, _ sdk.ExecutionPlan, _ sdk.OperationIO) error {
			recordEvent("pre_install:vendor-app")
			return nil
		})

		baseHandler := handler
		handler = func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			recordEvent(fmt.Sprintf("%s:%v", req.Command, reqItemIDs(req)))
			return baseHandler(ctx, provider, req)
		}

		plainApp := providerApp("jq", "apt", "jq")
		hookedApp := providerApp("vendor-app", "apt", "vendor-pkg")
		hookedApp.Install[0].Hooks.PreInstall = []types.InstallCommand{{Scope: "user", Shell: "add-vendor-repo"}}

		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{HomeDir: homeDir})
		defer si.cancel()
		Expect(si.InstallApps(context.Background(), []types.CrossPlatformApp{plainApp, hookedApp}, config.CrossPlatformSettings{HomeDir: homeDir})).To(Succeed())

		Expect(recorded).To(HaveLen(4))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandAddRepository))
		Expect(reqItemIDs(recorded[1].req)).To(Equal([]string{"jq", "vendor-app"}))

		// First app's combined install sends skip_update: true (no update).
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[2].req)).To(Equal([]string{"jq"}))
		var combinedSettings map[string]any
		Expect(json.Unmarshal(recorded[2].req.Settings, &combinedSettings)).To(Succeed())
		Expect(combinedSettings).To(Equal(map[string]any{"skip_update": true}))

		// Second app's per-app install sends update: true and skip_update: false.
		Expect(recorded[3].req.Command).To(Equal(sdk.CommandInstall))
		Expect(reqItemIDs(recorded[3].req)).To(Equal([]string{"vendor-app"}))
		var hookedSettings map[string]any
		Expect(json.Unmarshal(recorded[3].req.Settings, &hookedSettings)).To(Succeed())
		Expect(hookedSettings).To(Equal(map[string]any{"update": true, "skip_update": false}))

		// The pre_install hook ran after the up-front add-repository refresh and before vendor-app's install.
		Expect(events).To(Equal([]string{
			"is-installed:[jq vendor-app]",
			"add-repository:[jq vendor-app]",
			"install:[jq]",
			"pre_install:vendor-app",
			"install:[vendor-app]",
		}))
	})
})

type privilegeAdapterFunc func(context.Context, sdk.ExecutionPlan, sdk.OperationIO) error

func (f privilegeAdapterFunc) Run(ctx context.Context, plan sdk.ExecutionPlan, io sdk.OperationIO) error {
	return f(ctx, plan, io)
}

var _ = Describe("PreviewInstalledApps", func() {
	It("keeps tracked packages that one shared transaction installs again in the plan", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"dnf": {Capabilities: []string{sdk.CapabilityBatchInstall}}}))
		repo := mocks.NewMockRepository()
		apps := []types.CrossPlatformApp{providerApp("tree", "dnf", "tree"), providerApp("jq", "dnf", "jq")}
		for i := range apps {
			apps[i].Description, apps[i].Category = "d", "Utilities"
			Expect(repo.AddApp(apps[i].Name)).To(Succeed())
		}
		present := func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }

		Expect(PreviewInstalledApps(context.Background(), repo, apps, nil, present)).To(BeEmpty())
		Expect(PreviewInstalledApps(context.Background(), repo, apps[:1], nil, present)).To(HaveKey("tree"))
		// An app that switches channels still takes part in the transaction.
		Expect(PreviewInstalledApps(context.Background(), repo, apps, map[string]bool{"jq": true}, present)).To(BeEmpty())
		// A pre-install hook keeps every package out of the shared transaction.
		apps[1].Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "true"}}
		Expect(PreviewInstalledApps(context.Background(), repo, apps, nil, present)).To(And(HaveKey("tree"), HaveKey("jq")))
	})
})
