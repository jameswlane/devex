package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

type parityState string

const (
	parityClean          parityState = "clean"
	parityTrackedGone    parityState = "tracked-gone"
	parityTrackedPresent parityState = "tracked-present"
)

// parityExpectation names an intentional set difference between setup's
// installPlan() and agentapi.SelectApplications(). Order may differ on purpose
// (for example, setup places provider tools before sandbox prerequisites), so
// parity compares the sets of planned application names.
//
// When app is non-empty, only that application may match the entry. When app
// is empty, any application on that host with that exact diff matches (used
// for provider tools setup intentionally keeps in the plan when already
// installed so the Confirmation screen can show them as skipped).
//
// Every entry must be matched at least once during the run so stale entries
// fail alongside unexpected differences.
type parityExpectation struct {
	state       parityState
	host        string
	app         string // empty matches any app with this exact set difference
	onlySetup   []string
	onlyInstall []string
}

var intentionalPlanParityDiffs = []parityExpectation{
	// State 1 (clean) and State 2 (all tracked, provider reports not-installed):
	// amux depends on Rust (a programming language); install adds Rust, while
	// setup leaves programming languages to the user on the Languages screen.
	{state: parityClean, host: "ubuntu", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityClean, host: "fedora", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityClean, host: "arch", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityClean, host: "opensuse-tumbleweed", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityClean, host: "macos", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityTrackedGone, host: "ubuntu", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityTrackedGone, host: "fedora", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityTrackedGone, host: "arch", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityTrackedGone, host: "opensuse-tumbleweed", app: "amux", onlyInstall: []string{"Rust"}},
	{state: parityTrackedGone, host: "macos", app: "amux", onlyInstall: []string{"Rust"}},

	// State 3 (all tracked, no command on PATH, provider reports installed,
	// DockerReady=true):
	// - Setup keeps provider tools and plugin-step dependencies (curl on Linux,
	//   Docker on all hosts, mise on Windows where mise uses curlpipe rather
	//   than provider: plugin) in the plan and marks them already installed.
	// - Setup's getLanguageApps() always includes a selected language's
	//   language dependency (Erlang for Elixir) in the plan (marked installed),
	//   whereas install omits Erlang when its provider reports it installed.
	// - Setup walks through amux's language dependency (Rust) to pull in mise
	//   (and curl on Linux) even when Rust is already installed, whereas
	//   install stops at the installed Rust dependency.
	{state: parityTrackedPresent, host: "ubuntu", onlySetup: []string{"curl"}},
	{state: parityTrackedPresent, host: "ubuntu", onlySetup: []string{"Docker"}},
	{state: parityTrackedPresent, host: "ubuntu", app: "Elixir", onlySetup: []string{"Erlang", "curl"}},
	{state: parityTrackedPresent, host: "ubuntu", app: "amux", onlySetup: []string{"curl", "mise"}},

	{state: parityTrackedPresent, host: "fedora", onlySetup: []string{"curl"}},
	{state: parityTrackedPresent, host: "fedora", onlySetup: []string{"Docker"}},
	{state: parityTrackedPresent, host: "fedora", app: "Elixir", onlySetup: []string{"Erlang", "curl"}},
	{state: parityTrackedPresent, host: "fedora", app: "amux", onlySetup: []string{"curl", "mise"}},

	{state: parityTrackedPresent, host: "arch", onlySetup: []string{"curl"}},
	{state: parityTrackedPresent, host: "arch", onlySetup: []string{"Docker"}},
	{state: parityTrackedPresent, host: "arch", app: "Elixir", onlySetup: []string{"Erlang", "curl"}},
	{state: parityTrackedPresent, host: "arch", app: "amux", onlySetup: []string{"curl", "mise"}},

	{state: parityTrackedPresent, host: "opensuse-tumbleweed", onlySetup: []string{"curl"}},
	{state: parityTrackedPresent, host: "opensuse-tumbleweed", app: "Elixir", onlySetup: []string{"Erlang", "curl"}},
	{state: parityTrackedPresent, host: "opensuse-tumbleweed", app: "amux", onlySetup: []string{"curl", "mise"}},

	{state: parityTrackedPresent, host: "macos", onlySetup: []string{"Docker"}},
	{state: parityTrackedPresent, host: "macos", app: "Elixir", onlySetup: []string{"Erlang"}},
	{state: parityTrackedPresent, host: "macos", app: "amux", onlySetup: []string{"mise"}},

	{state: parityTrackedPresent, host: "windows", onlySetup: []string{"mise"}},
	{state: parityTrackedPresent, host: "windows", onlySetup: []string{"Docker"}},
	{state: parityTrackedPresent, host: "windows", app: "Elixir", onlySetup: []string{"Erlang", "mise"}},
}

func parityProviderRunner(status sdk.ResultStatus) func(context.Context, string, sdk.Request) (sdk.Response, error) {
	return func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
		results := make([]sdk.Result, 0, len(req.Items))
		for _, raw := range req.Items {
			var item struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(raw, &item)
			results = append(results, sdk.Result{Item: item.ID, Status: status})
		}
		return sdk.Response{Results: results}, nil
	}
}

func sortedSetDiff(a, b []string) (onlyA, onlyB []string) {
	for _, x := range a {
		if !slices.Contains(b, x) && !slices.Contains(onlyA, x) {
			onlyA = append(onlyA, x)
		}
	}
	for _, x := range b {
		if !slices.Contains(a, x) && !slices.Contains(onlyB, x) {
			onlyB = append(onlyB, x)
		}
	}
	slices.Sort(onlyA)
	slices.Sort(onlyB)
	return onlyA, onlyB
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	slices.Sort(out)
	return out
}

var _ = Describe("Setup and install plan parity (#1272, #1400)", func() {
	hosts := []platform.DetectionResult{
		{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"},
		{OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64"},
		{OS: "linux", Distribution: "arch", Architecture: "amd64"},
		{OS: "linux", Distribution: "opensuse-tumbleweed", DistributionLike: []string{"opensuse", "suse"}, Architecture: "amd64"},
		{OS: "macos", Distribution: "macos", Architecture: "arm64"},
		{OS: "windows", Distribution: "windows", Architecture: "amd64"},
	}

	for _, detected := range hosts {
		It("plans the same dependency sets as devex install on "+detected.Distribution, func() {
			viper.Reset()
			DeferCleanup(viper.Reset)
			home := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
			GinkgoT().Setenv("DEVEX_ENV", "dev")
			DeferCleanup(testhelper.PinFirstPartyProviders())
			DeferCleanup(types.PinCatalogOSForTesting(detected.OS))
			DeferCleanup(types.PinCatalogArchForTesting(detected.Architecture))
			DeferCleanup(types.PinCatalogPlatformForTesting(detected))
			DeferCleanup(platform.SetGraphicalDesktopForTesting(true))
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return false }))

			base := config.CrossPlatformSettings{HomeDir: home}
			Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())
			settings, err := config.LoadCrossPlatformSettings(home)
			Expect(err).NotTo(HaveOccurred())

			trackedRepo := func() *mocks.MockRepository {
				r := mocks.NewMockRepository()
				for _, a := range settings.GetAllApps() {
					Expect(r.AddApp(a.Name)).To(Succeed())
				}
				return r
			}

			expectedIndices := make([]int, 0)
			matched := map[int]int{}
			for i, exp := range intentionalPlanParityDiffs {
				if exp.host == detected.Distribution {
					expectedIndices = append(expectedIndices, i)
				}
			}

			matchExpected := func(state parityState, appName string, onlySetup, onlyInstall []string) bool {
				for _, idx := range expectedIndices {
					exp := intentionalPlanParityDiffs[idx]
					if exp.state != state {
						continue
					}
					if exp.app != "" && exp.app != appName {
						continue
					}
					if slices.Equal(sortedCopy(exp.onlySetup), onlySetup) && slices.Equal(sortedCopy(exp.onlyInstall), onlyInstall) {
						matched[idx]++
						return true
					}
				}
				return false
			}

			cleanSetupSets := map[string][]string{}
			cleanInstallSets := map[string][]string{}

			for _, st := range []struct {
				state       parityState
				tracked     bool
				dockerReady bool
				status      sdk.ResultStatus
			}{
				{parityClean, false, false, sdk.StatusNotInstalled},
				{parityTrackedGone, true, false, sdk.StatusNotInstalled},
				{parityTrackedPresent, true, true, sdk.StatusInstalled},
			} {
				restoreDocker := installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
					return st.dockerReady, true
				})
				restoreRunner := installers.SetProviderRequestRunnerForTesting(parityProviderRunner(st.status))

				compared := 0
				var unexpected []string
				for _, app := range settings.GetAllApps() {
					if !app.IsSupported() {
						continue
					}
					repo := mocks.NewMockRepository()
					if st.tracked {
						repo = trackedRepo()
					}
					model := NewSetupModel(repo, settings, detected)
					model.system.hasDesktop = true
					model.selections.skipDefaultApps = true
					model.selections.selectedLangs = map[int]bool{}
					model.selections.selectedDBs = map[int]bool{}
					model.selections.selectedAIAgents = map[string]bool{app.Name: true}
					model.selections.selectedDesktopApps = map[string]bool{app.Name: true}
					for i, l := range model.system.languages {
						if strings.EqualFold(catalogName(model.system.languageNames, l), app.Name) {
							model.selections.selectedLangs[i] = true
						}
					}
					for i, l := range model.system.databases {
						if strings.EqualFold(catalogName(model.system.databaseNames, l), app.Name) {
							model.selections.selectedDBs[i] = true
						}
					}
					if app.Default {
						model.selections.skipDefaultApps = false
						model.selections.excludedDefaults = map[string]bool{}
						for _, d := range model.getDefaultApps() {
							if d.Name != app.Name {
								model.selections.excludedDefaults[d.Name] = true
							}
						}
					}

					var setupNames []string
					for _, item := range model.installPlan() {
						setupNames = append(setupNames, item.app.Name)
					}
					if !slices.Contains(setupNames, app.Name) {
						continue
					}

					apps, _, selErr := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: []string{app.Name}, Repo: repo})
					Expect(selErr).NotTo(HaveOccurred(), app.Name)
					installNames := make([]string, 0, len(apps))
					for _, a := range apps {
						installNames = append(installNames, a.Name)
					}

					compared++
					sortedSetup := sortedCopy(setupNames)
					sortedInstall := sortedCopy(installNames)
					switch st.state {
					case parityClean:
						cleanSetupSets[app.Name] = sortedSetup
						cleanInstallSets[app.Name] = sortedInstall
					case parityTrackedGone:
						Expect(sortedSetup).To(Equal(cleanSetupSets[app.Name]), "%s %s: tracked-gone setup plan must match clean host", detected.Distribution, app.Name)
						Expect(sortedInstall).To(Equal(cleanInstallSets[app.Name]), "%s %s: tracked-gone install plan must match clean host", detected.Distribution, app.Name)
					}

					onlySetup, onlyInstall := sortedSetDiff(setupNames, installNames)
					if len(onlySetup) == 0 && len(onlyInstall) == 0 {
						continue
					}
					if !matchExpected(st.state, app.Name, onlySetup, onlyInstall) {
						unexpected = append(unexpected, fmt.Sprintf("%s %s %q: onlySetup=%v onlyInstall=%v", st.state, detected.Distribution, app.Name, onlySetup, onlyInstall))
					}
				}
				restoreRunner()
				restoreDocker()

				Expect(compared).To(BeNumerically(">=", 50), "%s %s compared too few apps", st.state, detected.Distribution)
				Expect(unexpected).To(BeEmpty(), "unexpected parity differences on %s (%s)", detected.Distribution, st.state)
			}

			var stale []string
			for _, idx := range expectedIndices {
				if matched[idx] == 0 {
					exp := intentionalPlanParityDiffs[idx]
					stale = append(stale, fmt.Sprintf("%s %s app=%q onlySetup=%v onlyInstall=%v", exp.state, exp.host, exp.app, exp.onlySetup, exp.onlyInstall))
				}
			}
			Expect(stale).To(BeEmpty(), "stale intentional parity difference entries on %s", detected.Distribution)
		})
	}
})
