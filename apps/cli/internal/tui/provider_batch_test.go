//go:build !windows

package tui

import (
	"context"
	"encoding/json"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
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
				results = append(results, sdk.Result{Item: env.ID, Status: status})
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

	It("batches eligible apt apps into one install request and maps per-item outcomes", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
			providerApp("ripgrep", "apt", "ripgrep"),
		}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusNotInstalled},
					{Item: "jq", Status: sdk.StatusInstalled},
					{Item: "ripgrep", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			return sdk.Response{Results: []sdk.Result{
				{Item: "GitHub CLI", Status: sdk.StatusInstalled},
				{Item: "ripgrep", Status: sdk.StatusFailed, Error: "unable to locate package"},
			}}, errors.New("ripgrep failed")
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.Preinstalled).To(HaveKey("jq"))
		Expect(batch.BatchInstalled).To(HaveKey("GitHub CLI"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("ripgrep"))
		Expect(batch.BatchErrors["ripgrep"]).To(MatchError(ContainSubstring("unable to locate package")))

		// Exactly one is-installed call and one install call.
		Expect(recorded).To(HaveLen(2))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[0].req.Items).To(HaveLen(3))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(recorded[1].req.Items).To(HaveLen(2))
		// Provider section (including sources) was forwarded verbatim without CLI inspection.
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"id":"GitHub CLI"`))
		Expect(string(recorded[1].req.Items[0])).To(ContainSubstring(`"https://cli.github.com/packages"`))
	})

	It("batches an apt dependency chain and apps with config files, themes, or post-install hooks", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
			providerApp("curl", "apt", "curl"),
		}
		// Dependency chain: GitHub CLI -> jq -> curl; plus config files, themes, and post-install hooks.
		apps[0].DependsOn = []string{"jq"}
		apps[0].Install[0].ConfigFiles = []types.ConfigFile{{Source: "a", Destination: "b"}}
		apps[0].Install[0].Hooks.PostInstall = []types.InstallCommand{{Shell: "echo post"}}
		apps[1].DependsOn = []string{"curl"}
		apps[2].Install[0].Themes = []types.Theme{{Name: "dark"}}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).To(HaveKey("GitHub CLI"))
		Expect(batch.BatchInstalled).To(HaveKey("jq"))
		Expect(batch.BatchInstalled).To(HaveKey("curl"))
		Expect(batch.RefreshedProviders).To(HaveKey("apt"))

		// One is-installed query + one combined install request carrying all 3 apps.
		Expect(recorded).To(HaveLen(2))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(recorded[1].req.Items).To(HaveLen(3))
	})

	It("mixes batch-eligible and ineligible apt apps with at most one update", func() {
		// Eligible: eza (with source), github-cli (with source + config files).
		// Ineligible: hooked (has pre-install hook + source), dependent (depends on hooked),
		// conflictA & conflictB (conflict with each other).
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
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{}, nil
			}
			results := make([]sdk.Result, 0, len(req.Items))
			for _, raw := range req.Items {
				var env struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(raw, &env)
				res := sdk.Result{Item: env.ID, Status: sdk.StatusInstalled}
				if req.Command == "add-repository" {
					res.Changes = []sdk.Change{{Kind: "apt-source", Action: "created", Name: "/etc/apt/sources.list.d/hooked-src.sources"}}
				}
				results = append(results, res)
			}
			return sdk.Response{Results: results}, nil
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())

		// Eligible apps joined the combined batch.
		Expect(batch.BatchInstalled).To(HaveKey("eza"))
		Expect(batch.BatchInstalled).To(HaveKey("github-cli"))
		// Ineligible apps stayed out of the combined batch.
		Expect(batch.BatchInstalled).NotTo(HaveKey("hooked"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("dependent"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("conflict-a"))
		Expect(batch.BatchInstalled).NotTo(HaveKey("conflict-b"))
		Expect(batch.RefreshedProviders).To(HaveKey("apt"))

		// Call sequence: is-installed, add-repository (skip_update:true for hooked), install (for eza + github-cli with update:true).
		Expect(recorded).To(HaveLen(3))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal("add-repository"))
		Expect(string(recorded[1].req.Settings)).To(ContainSubstring(`"skip_update":true`))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(recorded[2].req.Items).To(HaveLen(2))
		Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"update":true`))
	})

	It("refreshes once before per-app installs when the combined install call fails without results", func() {
		apps := []types.CrossPlatformApp{
			providerAppWithSources("GitHub CLI", "apt", []string{"gh"}, []map[string]any{
				{"name": "github-cli", "uri": "https://cli.github.com/packages"},
			}),
			providerApp("jq", "apt", "jq"),
		}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{}, nil
			case sdk.CommandInstall:
				return sdk.Response{}, errors.New("plugin crashed")
			}
			return sdk.Response{}, nil
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).To(BeEmpty())
		Expect(batch.BatchErrors).To(BeEmpty())
		Expect(recorded).To(HaveLen(3))
		Expect(recorded[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(recorded[2].req.Command).To(Equal("update"))
	})

	It("fails the apps that would install one at a time when that fallback refresh fails", func() {
		apps := []types.CrossPlatformApp{providerApp("jq", "apt", "jq"), providerApp("ripgrep", "apt", "ripgrep")}
		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandInstall:
				return sdk.Response{}, errors.New("plugin crashed")
			case "update":
				return sdk.Response{}, errors.New("mirror unreachable")
			}
			return sdk.Response{}, nil
		}

		batch, err := PreparePackageBatch(context.Background(), apps, &MockRepository{}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchErrors["jq"]).To(MatchError(ContainSubstring("mirror unreachable")))
		Expect(batch.BatchErrors["ripgrep"]).To(MatchError(ContainSubstring("mirror unreachable")))
	})

	It("runs one up-front update when all apt apps are ineligible and none has sources, then sends skip_update on per-app installs", func() {
		appA := providerApp("app-a", "apt", "pkg-a")
		appA.Conflicts = []string{"app-b"}
		appB := providerApp("app-b", "apt", "pkg-b")

		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		defer si.cancel()
		err := si.InstallApps(context.Background(), []types.CrossPlatformApp{appA, appB}, config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())

		// Calls: is-installed, one update, then two per-app installs each with skip_update:true.
		Expect(recorded).To(HaveLen(4))
		Expect(recorded[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(recorded[1].req.Command).To(Equal("update"))
		Expect(recorded[2].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(recorded[2].req.Settings)).To(ContainSubstring(`"skip_update":true`))
		Expect(recorded[3].req.Command).To(Equal(sdk.CommandInstall))
		Expect(string(recorded[3].req.Settings)).To(ContainSubstring(`"skip_update":true`))
	})

	It("fails only the app whose source failed in TUI and still schedules and installs the other app", func() {
		badApp := providerAppWithSources("bad-app", "apt", []string{"bad"}, []map[string]any{{"name": "bad-src"}})
		badApp.Conflicts = []string{"good-app"}
		goodApp := providerAppWithSources("good-app", "apt", []string{"good"}, []map[string]any{{"name": "good-src"}})

		handler = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			switch req.Command {
			case sdk.CommandIsInstalled:
				return sdk.Response{}, nil
			case "add-repository":
				return sdk.Response{Results: []sdk.Result{
					{Item: "bad-app", Status: sdk.StatusFailed, Error: "bad key fingerprint"},
					{Item: "good-app", Status: sdk.StatusInstalled},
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

		// good-app was still scheduled and installed with skip_update:true, while bad-app was not installed.
		var installIDs []string
		for _, call := range recorded {
			if call.req.Command == sdk.CommandInstall {
				Expect(string(call.req.Settings)).To(ContainSubstring(`"skip_update":true`))
				for _, raw := range call.req.Items {
					var env struct {
						ID string `json:"id"`
					}
					_ = json.Unmarshal(raw, &env)
					installIDs = append(installIDs, env.ID)
				}
			}
		}
		Expect(installIDs).To(Equal([]string{"good-app"}))
		_, goodErr := repo.GetApp("good-app")
		Expect(goodErr).NotTo(HaveOccurred())
		_, badErr := repo.GetApp("bad-app")
		Expect(badErr).To(HaveOccurred())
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
})
