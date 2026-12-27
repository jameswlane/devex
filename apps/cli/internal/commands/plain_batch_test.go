//go:build !windows

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Plain install package batching", func() {
	aptApp := func(name, packages string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Description: name + " test app", Category: "Development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": strings.Fields(packages),
				},
			}},
		}
	}

	providerSourceApp := func(name, pkg, sourceName, uri string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Description: name + " test app", Category: "Development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{pkg},
					"sources": []map[string]any{{
						"name":            sourceName,
						"uri":             uri,
						"suites":          []string{"stable"},
						"components":      []string{"main"},
						"key_url":         uri + "/key.gpg",
						"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
					}},
				},
			}},
		}
	}

	itemIDs := func(req sdk.Request) []string {
		ids := make([]string, 0, len(req.Items))
		for _, raw := range req.Items {
			var env struct {
				ID string `json:"id"`
			}
			Expect(json.Unmarshal(raw, &env)).To(Succeed())
			ids = append(ids, env.ID)
		}
		return ids
	}

	type recordedCall struct {
		provider string
		req      sdk.Request
	}

	setupBatch := func(handler func(context.Context, string, sdk.Request) (sdk.Response, error)) *[]recordedCall {
		// Stub sudo on PATH so AuthorizeInstallation succeeds without host sudo.
		sdktest.NewRecorder(GinkgoT())
		var calls []recordedCall
		restoreRunner := installers.SetProviderRequestRunnerForTesting(func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, recordedCall{provider: provider, req: req})
			return handler(ctx, provider, req)
		})
		DeferCleanup(restoreRunner)
		preparePackageBatch = tui.PreparePackageBatch
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		oldPrepare, oldInstall, oldQuery := prepareApplicationInstallers, installApplication, nativeApplicationInstalled
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, nativeApplicationInstalled = oldPrepare, oldInstall, oldQuery
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
		return &calls
	}

	It("sends one batched install request to the apt provider when every app can batch, then runs each app's own lifecycle", func() {
		calls := setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "bat", Status: sdk.StatusNotInstalled},
					{Item: "fzf", Status: sdk.StatusNotInstalled},
					{Item: "GitHub CLI", Status: sdk.StatusInstalled},
					{Item: "databases", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			ids := itemIDs(req)
			results := make([]sdk.Result, 0, len(ids))
			for _, id := range ids {
				res := sdk.Result{Item: id, Status: sdk.StatusInstalled}
				if req.Command == "add-repository" {
					res.Data = json.RawMessage(`{"lists":"refreshed"}`)
				}
				results = append(results, res)
			}
			return sdk.Response{Results: results}, nil
		})

		var mu sync.Mutex
		batched := map[string]bool{}
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			mu.Lock()
			defer mu.Unlock()
			batched[app.Name] = installers.PackagesInstalled(ctx, app.Name)
			return nil
		}

		repo := mocks.NewMockRepository()
		// A stale tracking row must not turn a batch-installed app into a skip.
		Expect(repo.AddApp("bat")).To(Succeed())
		var output bytes.Buffer
		apps := []types.CrossPlatformApp{aptApp("bat", "bat"), aptApp("fzf", "fzf"), aptApp("GitHub CLI", "gh"), aptApp("databases", "sqlite3 libsqlite3-0")}
		Expect(runPlainInstall(context.Background(), &output, apps, repo, config.CrossPlatformSettings{}, nil)).To(Succeed())

		// The install batch is followed by version probes for the receipts.
		Expect(*calls).To(HaveLen(5))
		for _, probe := range (*calls)[2:] {
			Expect(probe.req.Command).To(Equal(sdk.CommandIsInstalled))
		}
		Expect((*calls)[0].provider).To(Equal("apt"))
		Expect((*calls)[0].req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect((*calls)[1].provider).To(Equal("apt"))
		Expect((*calls)[1].req.Command).To(Equal(sdk.CommandInstall))
		Expect(itemIDs((*calls)[1].req)).To(Equal([]string{"bat", "fzf", "databases"}))
		Expect(string((*calls)[1].req.Settings)).NotTo(ContainSubstring("skip_update"))
		Expect(batched).To(Equal(map[string]bool{"bat": true, "fzf": true, "databases": true}))
		Expect(output.String()).To(Equal("installing bat...\ninstalled bat\ninstalling fzf...\ninstalled fzf\nskipped GitHub CLI (already installed)\ninstalling databases...\ninstalled databases\ninstalled 3 of 4 applications\n"))
	})

	It("fails an app whose provider batch item failed instead of running its lifecycle", func() {
		setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusNotInstalled},
					{Item: "other", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			// The single combined install fails GitHub CLI's source and installs other.
			return sdk.Response{Results: []sdk.Result{
				{Item: "GitHub CLI", Status: sdk.StatusFailed, Error: "failed to add GPG key: HTTP 404"},
				{Item: "other", Status: sdk.StatusInstalled},
			}}, errors.New("GitHub CLI failed")
		})
		gh := providerSourceApp("GitHub CLI", "gh", "github-cli", "https://cli.github.com/packages")
		other := providerSourceApp("other", "other", "other", "https://example.test")
		var ran []string
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			return nil
		}

		var output bytes.Buffer
		err := runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{gh, other}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)

		Expect(err).To(MatchError(ContainSubstring("GitHub CLI")))
		Expect(ran).To(Equal([]string{"other"}))
		Expect(output.String()).To(ContainSubstring("failed GitHub CLI: failed to add GPG key: HTTP 404"))
		Expect(output.String()).To(ContainSubstring("installed 1 of 2 applications"))
	})

	It("prepares sources via one add-repository request when a scheduling barrier keeps apps out of the install batch", func() {
		var callsBeforeInstall []recordedCall
		calls := setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			return sdk.Response{Results: []sdk.Result{
				{Item: "GitHub CLI", Status: sdk.StatusInstalled, Data: json.RawMessage(`{"lists":"refreshed"}`)},
			}}, nil
		})

		gh := providerSourceApp("GitHub CLI", "gh", "github-cli", "https://cli.github.com/packages")
		gh.Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "true"}}

		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			Expect(installers.PackagesInstalled(ctx, app.Name)).To(BeFalse())
			callsBeforeInstall = append([]recordedCall(nil), (*calls)...)
			return nil
		}

		var output bytes.Buffer
		Expect(runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{gh}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)).To(Succeed())

		Expect(callsBeforeInstall).To(HaveLen(2))
		Expect(callsBeforeInstall[1].req.Command).To(Equal("add-repository"))
		Expect(itemIDs(callsBeforeInstall[1].req)).To(Equal([]string{"GitHub CLI"}))
		Expect(output.String()).To(ContainSubstring("installed GitHub CLI"))
	})

	It("fails an app behind a scheduling barrier when add-repository reports a failure", func() {
		setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			return sdk.Response{Results: []sdk.Result{
				{Item: "GitHub CLI", Status: sdk.StatusFailed, Error: "failed to add APT source"},
			}}, errors.New("add-repository failed")
		})
		gh := providerSourceApp("GitHub CLI", "gh", "github-cli", "https://cli.github.com/packages")
		gh.Install[0].Hooks.PreInstall = []types.InstallCommand{{Shell: "true"}}

		var ran []string
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			return nil
		}

		var output bytes.Buffer
		err := runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{gh}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)

		Expect(err).To(MatchError(ContainSubstring("GitHub CLI")))
		Expect(ran).To(BeEmpty())
		Expect(output.String()).To(ContainSubstring("failed GitHub CLI: failed to add APT source"))
	})

	It("sends no provider requests for an app the organization policy denies", func() {
		calls := setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			return sdk.Response{}, nil
		})
		home := GinkgoT().TempDir()
		teamDir := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte("version: '1'\napplications:\n  deny: [GitHub CLI]\n"), 0o600)).To(Succeed())
		security.ResetOrgPolicyCache()
		DeferCleanup(security.ResetOrgPolicyCache)
		policyErr := errors.New("application GitHub CLI is denied by organization policy")
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			return policyErr
		}

		gh := providerSourceApp("GitHub CLI", "gh", "github-cli", "https://cli.github.com/packages")
		var output bytes.Buffer
		err := runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{gh}, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)

		Expect(err).To(MatchError(ContainSubstring("GitHub CLI")))
		Expect(output.String()).To(ContainSubstring("failed GitHub CLI: " + policyErr.Error()))
		Expect(*calls).To(BeEmpty())
	})

	It("retries an installed app whose DevEx lifecycle did not finish", func() {
		setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "GitHub CLI", Status: sdk.StatusInstalled},
					{Item: "bat", Status: sdk.StatusInstalled},
				}}, nil
			}
			ids := itemIDs(req)
			results := make([]sdk.Result, 0, len(ids))
			for _, id := range ids {
				results = append(results, sdk.Result{Item: id, Status: sdk.StatusAlreadyInstalled})
			}
			return sdk.Response{Results: results}, nil
		})
		var ran []string
		hookErr := errors.New("post-install hook failed")
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			return hookErr
		}
		repo := mocks.NewMockRepository()
		// An earlier run installed gh's packages, then its post-install hook failed.
		Expect(tui.RecordLifecycle(repo, "GitHub CLI", false)).To(Succeed())
		apps := []types.CrossPlatformApp{aptApp("GitHub CLI", "gh"), aptApp("bat", "bat")}

		var output bytes.Buffer
		Expect(runPlainInstall(context.Background(), &output, apps, repo, config.CrossPlatformSettings{}, nil)).To(MatchError(ContainSubstring("GitHub CLI")))
		Expect(ran).To(Equal([]string{"GitHub CLI"}))
		Expect(output.String()).To(ContainSubstring("skipped bat (already installed)"))
		Expect(tui.LifecycleUnfinished(repo, "GitHub CLI")).To(BeTrue())

		// Once the hook succeeds the lifecycle is finished and later runs skip it.
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			return nil
		}
		Expect(runPlainInstall(context.Background(), &output, apps, repo, config.CrossPlatformSettings{}, nil)).To(Succeed())
		Expect(tui.LifecycleUnfinished(repo, "GitHub CLI")).To(BeFalse())
		Expect(repo.GetApp("GitHub CLI")).NotTo(BeNil())
		output.Reset()
		Expect(runPlainInstall(context.Background(), &output, apps, repo, config.CrossPlatformSettings{}, nil)).To(Succeed())
		Expect(ran).To(Equal([]string{"GitHub CLI", "GitHub CLI"}))
		Expect(output.String()).To(ContainSubstring("skipped GitHub CLI (already installed)"))
	})

	It("records the shared batch steps in each app's audit", func() {
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		DeferCleanup(func() { viper.Set(state.DBPathConfigKey, nil) })
		setupBatch(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			status := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				status = sdk.StatusNotInstalled
			}
			ids := itemIDs(req)
			results := make([]sdk.Result, 0, len(ids))
			for _, id := range ids {
				results = append(results, sdk.Result{Item: id, Status: status})
			}
			return sdk.Response{Results: results}, nil
		})
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			return nil
		}
		apps := []types.CrossPlatformApp{aptApp("bat", "bat"), aptApp("fzf", "fzf")}

		var output bytes.Buffer
		Expect(runPlainInstall(context.Background(), &output, apps, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)).To(Succeed())

		path, err := state.ConfiguredDBPath()
		Expect(err).NotTo(HaveOccurred())
		store, err := state.OpenBoltStore(path, 0o600)
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		events, err := store.ListAudit(state.AuditFilter{Mode: "plain", Event: "result"})
		Expect(err).NotTo(HaveOccurred())
		steps := map[string][]string{}
		runs := map[string]bool{}
		for _, event := range events {
			steps[event.Target] = append(steps[event.Target], event.StepID)
			runs[event.RunID] = true
		}
		for _, app := range []string{"bat", "fzf"} {
			Expect(steps[app]).To(ContainElements("install-batch", "registration", "application"), app)
		}
		Expect(runs).To(HaveLen(1))
	})

	It("leaves apps whose installer plugin is unavailable to fail on their own", func() {
		var calls []recordedCall
		restoreRunner := installers.SetProviderRequestRunnerForTesting(func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, recordedCall{provider: provider, req: req})
			return sdk.Response{}, nil
		})
		DeferCleanup(restoreRunner)
		preparePackageBatch = tui.PreparePackageBatch
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = oldPrepare, oldInstall })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			Expect(installers.PackagesInstalled(ctx, app.Name)).To(BeFalse())
			return errors.New("required plugin package-manager-apt is unavailable")
		}

		var output bytes.Buffer
		err := runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{aptApp("jq", "jq")}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)

		Expect(err).To(HaveOccurred())
		Expect(calls).To(BeEmpty())
		Expect(output.String()).To(Equal("installing jq...\nfailed jq: required plugin package-manager-apt is unavailable\ninstalled 0 of 1 applications\n"))
	})

	It("keeps an apt app out of the batch when it depends on an app whose plugin is unavailable, while still batching independent apt apps", func() {
		sdktest.NewRecorder(GinkgoT())
		var calls []recordedCall
		restoreRunner := installers.SetProviderRequestRunnerForTesting(func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, recordedCall{provider: provider, req: req})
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
		})
		DeferCleanup(restoreRunner)
		preparePackageBatch = tui.PreparePackageBatch
		// Test mode reports apt, but not mise, as available.
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)

		tool := types.CrossPlatformApp{Name: "tool", Description: "tool test app", Category: "Development", Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "node"}}}, Hooks: types.Hooks{PreInstall: []types.InstallCommand{{Shell: "true"}}}}}}
		dependent := aptApp("bat", "bat")
		dependent.DependsOn = []string{"tool"}
		independent := aptApp("fzf", "fzf")

		batch, err := preparePackageBatch(context.Background(), []types.CrossPlatformApp{tool, dependent, independent}, mocks.NewMockRepository(), config.CrossPlatformSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(batch.BatchInstalled).NotTo(HaveKey("bat"))
		Expect(batch.BatchInstalled).To(HaveKey("fzf"))
		Expect(batch.RefreshedProviders).To(HaveKey("apt"))
	})

	It("marks refreshed providers on the app context and still installs surviving apps when one app fails source prep", func() {
		sourceErr := errors.New("bad key fingerprint")
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{
				BatchErrors:        map[string]error{"bad-app": sourceErr},
				RefreshedProviders: map[string]bool{"apt": true},
			}, nil
		}
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = oldPrepare, oldInstall })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }

		var installed []string
		var sawRefreshed bool
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			sawRefreshed = installers.ProviderListsRefreshed(ctx, "apt")
			return nil
		}

		var output bytes.Buffer
		err := runPlainInstall(context.Background(), &output, []types.CrossPlatformApp{aptApp("bad-app", "bad"), aptApp("good-app", "good")}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)
		Expect(err).To(HaveOccurred())
		Expect(installed).To(Equal([]string{"good-app"}))
		Expect(sawRefreshed).To(BeTrue())
		Expect(output.String()).To(ContainSubstring("failed bad-app: bad key fingerprint"))
		Expect(output.String()).To(ContainSubstring("installed good-app"))
	})

	Context("tracked, stopped Docker on Linux (#777)", func() {
		dockerAptApp := func() types.CrossPlatformApp {
			return types.CrossPlatformApp{
				Name: "Docker", Description: "Docker Engine", Category: "Development Tools",
				Verify: types.Verify{Binary: "docker"},
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"packages": []string{"docker-ce", "docker-ce-cli"},
					},
				}},
			}
		}

		It("repairs a tracked, stopped Docker when dockerd exists and does not bypass repair failure via nativeApplicationInstalled", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return false, true }))
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))

			calls := setupBatch(func(_ context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
				return sdk.Response{}, nil
			})
			var ranInstall bool
			installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
				ranInstall = true
				return nil
			}
			var pluginCmds []string
			var repairErr error
			DeferCleanup(tui.SetRunPluginCommandForTesting(func(_ context.Context, cmd string) error {
				pluginCmds = append(pluginCmds, cmd)
				return repairErr
			}))

			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("Docker")).To(Succeed())

			// Repair fails -> must fail Docker, NOT be bypassed by nativeApplicationInstalled returning true.
			repairErr = errors.New("docker daemon failed to start")
			var out bytes.Buffer
			err := runPlainInstall(context.Background(), &out, []types.CrossPlatformApp{dockerAptApp()}, repo, config.CrossPlatformSettings{}, nil)
			Expect(err).To(MatchError(ContainSubstring("Docker")))
			Expect(out.String()).To(ContainSubstring("failed Docker: docker daemon failed to start"))
			Expect(ranInstall).To(BeFalse())
			Expect(*calls).To(BeEmpty())

			// Repair succeeds -> skipped as preinstalled without running apt or installApplication.
			repairErr = nil
			pluginCmds = nil
			out.Reset()
			Expect(runPlainInstall(context.Background(), &out, []types.CrossPlatformApp{dockerAptApp()}, repo, config.CrossPlatformSettings{}, nil)).To(Succeed())
			Expect(pluginCmds).To(Equal([]string{installers.DockerEnsureInstalledCommand}))
			Expect(out.String()).To(ContainSubstring("skipped Docker (already installed)"))
			Expect(ranInstall).To(BeFalse())
			Expect(*calls).To(BeEmpty())
		})

		It("does not let nativeApplicationInstalled skip a tracked, stopped Docker on Linux", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return false, true }))
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return false }))

			// Use the real nativeApplicationInstalled with a fake apt installer that claims packages are installed.
			oldPrepare, oldInstall, oldBatch, oldNativeInst := prepareApplicationInstallers, installApplication, preparePackageBatch, nativeInstaller
			DeferCleanup(func() {
				prepareApplicationInstallers, installApplication, preparePackageBatch, nativeInstaller = oldPrepare, oldInstall, oldBatch, oldNativeInst
			})
			prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
			preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
				return tui.PackageBatch{}, nil
			}
			nativeInstaller = func(context.Context, string) types.BaseInstaller {
				return stubInstalledQuery{installed: true}
			}
			origAuth := authorizeApplicationInstall
			authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
			DeferCleanup(func() { authorizeApplicationInstall = origAuth })

			var installed []string
			installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
				installed = append(installed, app.Name)
				return nil
			}

			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("Docker")).To(Succeed())

			var out bytes.Buffer
			Expect(runPlainInstall(context.Background(), &out, []types.CrossPlatformApp{dockerAptApp()}, repo, config.CrossPlatformSettings{}, nil)).To(Succeed())
			Expect(installed).To(Equal([]string{"Docker"}))
			Expect(out.String()).To(ContainSubstring("installed Docker"))
			Expect(out.String()).NotTo(ContainSubstring("skipped Docker"))
		})

		It("treats an installed-check timeout as not installed and installs the app, while still failing on other query errors (#1329)", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			installers.ResetUnansweredPluginsForTesting()
			DeferCleanup(installers.ResetUnansweredPluginsForTesting)

			oldPrepare, oldInstall, oldBatch, oldQuery, oldErrWriter := prepareApplicationInstallers, installApplication, preparePackageBatch, nativeApplicationInstalled, plainInstallErrWriter
			DeferCleanup(func() {
				prepareApplicationInstallers, installApplication, preparePackageBatch, nativeApplicationInstalled, plainInstallErrWriter = oldPrepare, oldInstall, oldBatch, oldQuery, oldErrWriter
			})
			prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
			preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
				return tui.PackageBatch{}, nil
			}
			origAuth := authorizeApplicationInstall
			authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
			DeferCleanup(func() { authorizeApplicationInstall = origAuth })

			var errBuf bytes.Buffer
			plainInstallErrWriter = &errBuf

			var installed []string
			installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
				installed = append(installed, app.Name)
				return nil
			}

			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) {
				return false, installers.ErrInstalledCheckTimeout
			}
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("jq")).To(Succeed())
			Expect(repo.AddApp("bat")).To(Succeed())

			var out bytes.Buffer
			apps := []types.CrossPlatformApp{aptApp("jq", "jq"), aptApp("bat", "bat")}
			Expect(runPlainInstall(context.Background(), &out, apps, repo, config.CrossPlatformSettings{}, nil)).To(Succeed())
			Expect(installed).To(Equal([]string{"jq", "bat"}))
			Expect(strings.Count(errBuf.String(), "Warning:")).To(Equal(1))

			// Other query errors still fail the app.
			installed = nil
			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) {
				return false, errors.New("corrupt dpkg database")
			}
			err := runPlainInstall(context.Background(), &out, []types.CrossPlatformApp{aptApp("jq", "jq")}, repo, config.CrossPlatformSettings{}, nil)
			Expect(err).To(MatchError(ContainSubstring("corrupt dpkg database")))
			Expect(installed).To(BeEmpty())
		})
	})
})

type stubInstalledQuery struct {
	types.BaseInstaller
	installed bool
}

func (s stubInstalledQuery) IsInstalled(string) (bool, error) { return s.installed, nil }
