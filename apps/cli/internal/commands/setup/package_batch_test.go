//go:build !windows

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// Setup specs must not run real package managers unless they opt in.
var _ = BeforeEach(func() {
	original := preparePackageBatch
	preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
		return tui.PackageBatch{}, nil
	}
	DeferCleanup(func() { preparePackageBatch = original })
})

var _ = Describe("Automated setup package batching", func() {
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

	It("sends one batched install request to the apt provider, then runs each app's own lifecycle", func() {
		sdktest.NewRecorder(GinkgoT())
		var calls []sdk.Request
		restore := installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, req)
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
		DeferCleanup(restore)
		preparePackageBatch = tui.PreparePackageBatch
		// Test mode reports the apt installer plugin as available.
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		batched := map[string]bool{}
		installAutomatedApp = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			batched[app.Name] = installers.PackagesInstalled(ctx, app.Name)
			return nil
		}

		apps := []types.CrossPlatformApp{aptApp("bat", "bat"), aptApp("fzf", "fzf"), aptApp("GitHub CLI", "gh"), aptApp("jq", "jq"), aptApp("databases", "sqlite3 libsqlite3-0")}
		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), apps, map[string]bool{"jq": true}, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())

		// The install batch is followed by version probes for the receipts.
		Expect(calls).To(HaveLen(5))
		for _, probe := range (calls)[2:] {
			Expect(probe.Command).To(Equal(sdk.CommandIsInstalled))
		}
		Expect(calls[0].Command).To(Equal(sdk.CommandIsInstalled))
		Expect(calls[1].Command).To(Equal(sdk.CommandInstall))
		Expect(itemIDs(calls[1])).To(Equal([]string{"bat", "fzf", "databases"}))
		Expect(string(calls[1].Settings)).NotTo(ContainSubstring("skip_update"))
		Expect(batched).To(Equal(map[string]bool{"bat": true, "fzf": true, "databases": true}))
		results := map[string]tui.AppOutcome{}
		for _, result := range outcomes.Results() {
			results[result.Name] = result.Outcome
		}
		Expect(results).To(Equal(map[string]tui.AppOutcome{"bat": tui.OutcomeInstalled, "fzf": tui.OutcomeInstalled, "GitHub CLI": tui.OutcomeSkipped, "jq": tui.OutcomeSkipped, "databases": tui.OutcomeInstalled}))
	})

	It("fails an app whose batched provider step failed instead of installing it without sources", func() {
		sdktest.NewRecorder(GinkgoT())
		sourceErr := errors.New("failed to add GPG key")
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{BatchErrors: map[string]error{"GitHub CLI": sourceErr}}, nil
		}
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		var ran []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			return nil
		}

		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{aptApp("GitHub CLI", "gh"), aptApp("bat", "bat")}, nil, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())

		Expect(err).NotTo(HaveOccurred())
		Expect(ran).To(Equal([]string{"bat"}))
		Expect(failures).To(Equal([]string{"failed to install GitHub CLI: " + sourceErr.Error()}))
		results := map[string]tui.AppOutcome{}
		for _, result := range outcomes.Results() {
			results[result.Name] = result.Outcome
		}
		Expect(results).To(Equal(map[string]tui.AppOutcome{"GitHub CLI": tui.OutcomeFailed, "bat": tui.OutcomeInstalled}))
	})

	It("orders a prerequisite named by its install command first and never installs the dependent after it fails", func() {
		sdktest.NewRecorder(GinkgoT())
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		var ran []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ran = append(ran, app.Name)
			if app.Name == "GitHub CLI" {
				return errors.New("dpkg failed")
			}
			return nil
		}
		dependent := aptApp("gh-extension", "gh-ext")
		dependent.DependsOn = []string{"gh"}
		model := &SetupModel{system: SystemInfo{detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}}}

		ordered := planApps(model.orderByDependencies([]planItem{{app: dependent}, {app: aptApp("GitHub CLI", "gh")}}))
		Expect(ordered[0].Name).To(Equal("GitHub CLI"))

		failures, err := installAutomatedApps(context.Background(), ordered, nil, tui.NewOutcomeRecorder(), config.CrossPlatformSettings{}, mocks.NewMockRepository())
		Expect(err).NotTo(HaveOccurred())
		Expect(ran).To(Equal([]string{"GitHub CLI"}))
		Expect(failures).To(ContainElement("failed to install gh-extension: dependency GitHub CLI failed"))
	})

	DescribeTable("never installs a dependent whose in-run prerequisite failed",
		func(prepFails bool) {
			sdktest.NewRecorder(GinkgoT())
			prereqErr := errors.New("prerequisite failed")
			preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
				if prepFails {
					return tui.PackageBatch{BatchErrors: map[string]error{"prereq": prereqErr}}, nil
				}
				return tui.PackageBatch{}, nil
			}
			original := installAutomatedApp
			DeferCleanup(func() { installAutomatedApp = original })
			var ran []string
			installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
				ran = append(ran, app.Name)
				if app.Name == "prereq" {
					return prereqErr
				}
				return nil
			}
			dependent := aptApp("dependent", "dep-pkg")
			dependent.DependsOn = []string{"prereq"}

			outcomes := tui.NewOutcomeRecorder()
			failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{aptApp("prereq", "prereq-pkg"), dependent, aptApp("bat", "bat")}, nil, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())

			Expect(err).NotTo(HaveOccurred())
			Expect(ran).NotTo(ContainElement("dependent"))
			Expect(ran).To(ContainElement("bat"))
			Expect(failures).To(ContainElement("failed to install dependent: dependency prereq failed"))
			results := map[string]tui.AppOutcome{}
			for _, result := range outcomes.Results() {
				results[result.Name] = result.Outcome
			}
			Expect(results).To(Equal(map[string]tui.AppOutcome{"prereq": tui.OutcomeFailed, "dependent": tui.OutcomeFailed, "bat": tui.OutcomeInstalled}))
		},
		Entry("when the prerequisite fails in preparation", true),
		Entry("when the prerequisite's own install fails", false),
	)

	It("prepares sources via add-repository before installing an app behind a scheduling barrier", func() {
		sdktest.NewRecorder(GinkgoT())
		var calls []sdk.Request
		restore := installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, req)
			status := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				status = sdk.StatusNotInstalled
			}
			ids := itemIDs(req)
			results := make([]sdk.Result, 0, len(ids))
			for _, id := range ids {
				res := sdk.Result{Item: id, Status: status}
				if req.Command == "add-repository" {
					res.Data = json.RawMessage(`{"lists":"refreshed"}`)
				}
				results = append(results, res)
			}
			return sdk.Response{Results: results}, nil
		})
		DeferCleanup(restore)
		preparePackageBatch = tui.PreparePackageBatch
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })

		gh := types.CrossPlatformApp{
			Name: "GitHub CLI", Description: "GitHub CLI test app", Category: "Development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Hooks:    types.Hooks{PreInstall: []types.InstallCommand{{Shell: "true"}}},
				Config: map[string]any{
					"packages": []string{"gh"},
					"sources": []map[string]any{{
						"name":            "github-cli",
						"uri":             "https://cli.github.com/packages",
						"suites":          []string{"stable"},
						"components":      []string{"main"},
						"key_url":         "https://cli.github.com/packages/githubcli-archive-keyring.gpg",
						"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
					}},
				},
			}},
		}
		var sawAddRepo bool
		var sawRefreshed bool
		installAutomatedApp = func(ctx context.Context, _ types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			for _, call := range calls {
				if call.Command == "add-repository" {
					sawAddRepo = true
				}
			}
			sawRefreshed = installers.ProviderListsRefreshed(ctx, "apt")
			return nil
		}

		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{gh}, nil, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())

		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())
		Expect(sawAddRepo).To(BeTrue())
		Expect(sawRefreshed).To(BeTrue())
	})

	It("stops Docker and fails its dependents in automated setup when Docker daemon repair fails (#777)", func() {
		sdktest.NewRecorder(GinkgoT())
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return false, true }))
		DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))

		var providerCalls []sdk.Request
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			providerCalls = append(providerCalls, req)
			return sdk.Response{}, nil
		}))
		DeferCleanup(tui.SetRunPluginCommandForTesting(func(context.Context, string) error {
			return errors.New("docker.service failed to start")
		}))
		preparePackageBatch = tui.PreparePackageBatch
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)

		original := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = original })
		var ranApps []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			ranApps = append(ranApps, app.Name)
			return nil
		}

		docker := types.CrossPlatformApp{
			Name: "Docker", Category: "Development Tools", Description: "Docker Engine",
			Verify: types.Verify{Binary: "docker"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"packages": []string{"docker-ce"},
					"sources":  []map[string]any{{"name": "docker", "uri": "https://download.docker.com/linux/ubuntu"}},
				},
			}},
		}
		postgres := types.CrossPlatformApp{
			Name: "PostgreSQL", Category: "Databases", Description: "PostgreSQL",
			DependsOn: []string{"Docker"},
			Install: []types.InstallOption{{
				Provider:  "docker",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"postgres:16"}},
			}},
		}

		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{docker, postgres}, nil, outcomes, config.CrossPlatformSettings{}, mocks.NewMockRepository())
		Expect(err).NotTo(HaveOccurred())
		Expect(providerCalls).To(BeEmpty())
		Expect(ranApps).To(BeEmpty())
		Expect(failures).To(ContainElement(ContainSubstring("docker.service failed to start")))
		Expect(failures).To(ContainElement(ContainSubstring("dependency Docker failed")))
	})
})
