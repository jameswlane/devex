package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Automated setup dry-run organization policy", func() {
	var (
		home     string
		settings config.CrossPlatformSettings
		ubuntu   platform.DetectionResult
	)

	writePolicy := func(contents string) {
		GinkgoHelper()
		teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR")
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)

		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		ubuntu = platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))

		originalCheck := installedAppsCheck
		DeferCleanup(func() { installedAppsCheck = originalCheck })
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }

		viper.Set("dry-run", true)
		settings = config.CrossPlatformSettings{
			HomeDir: home,
			// Setup detects the real host, so these apps must install on any OS.
			ApplicationOverrides: []types.CrossPlatformApp{
				{
					Name:    "denied-one",
					Default: true,
					Install: []types.InstallOption{{
						Provider: "mise",
						Config:   map[string]any{"tools": []any{map[string]any{"tool": "denied-one", "version": "1"}}},
					}},
				},
				{
					Name:    "denied-two",
					Default: true,
					Install: []types.InstallOption{{
						Provider: "mise",
						Config:   map[string]any{"tools": []any{map[string]any{"tool": "denied-two", "version": "1"}}},
					}},
				},
			},
		}
	})

	It("fails dry-run RunAutomatedSetup naming every denied app and prints no plan", func() {
		writePolicy("version: '1'\napplications:\n  deny: [denied-one, denied-two]\n")

		var runErr error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})

		Expect(runErr).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"denied-one"`),
			ContainSubstring(`"denied-two"`),
		)))
		Expect(out).NotTo(ContainSubstring("Starting automated DevEx setup"))
	})

	It("allows dry-run RunAutomatedSetup under an approval-only policy", func() {
		_, public, err := security.GenerateApprovalKey()
		Expect(err).NotTo(HaveOccurred())
		writePolicy("version: '1'\napproval:\n  required: true\n  approvers:\n    - id: it\n      public_key: " + public + "\n")

		var runErr error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})

		Expect(runErr).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Starting automated DevEx setup"))
	})

	It("does not report a denied app that is already installed", func() {
		writePolicy("version: '1'\napplications:\n  deny: [denied-one]\n")
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool {
			return map[string]bool{"denied-one": true}
		}

		var runErr error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})

		Expect(runErr).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Starting automated DevEx setup"))
	})

	windowsApps := func() {
		GinkgoHelper()
		if runtime.GOOS != "windows" {
			Skip("Windows terminal policy")
		}
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
		resolver, adapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() { sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = resolver, adapter })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { r := resolver(); r.Elevated = false; return r }
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return false, nil })
		for i := range settings.ApplicationOverrides {
			app := &settings.ApplicationOverrides[i]
			app.Install = []types.InstallOption{{Provider: "winget", Scope: "system", Config: types.ProviderConfig([]string{"Example." + app.Name}, nil)}}
		}
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{Shell: "echo done"}}
	}

	It("keeps a confirmed app skipped and installs its dependent without checking it again", func() {
		windowsApps()
		viper.Set("dry-run", false)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		settings.ApplicationOverrides[1].Install[0].Scope = "user"
		settings.ApplicationOverrides[1].DependsOn = []string{"denied-one"}
		init, install, batch := initializeAutomatedPlugins, installAutomatedApp, preparePackageBatch
		DeferCleanup(func() { initializeAutomatedPlugins, installAutomatedApp, preparePackageBatch = init, install, batch })
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool {
			return map[string]bool{"denied-one": true}
		}
		var model *SetupModel
		initializeAutomatedPlugins = func(_ context.Context, m *SetupModel) error {
			model = m
			m.pluginOnce.Do(func() { m.pluginError = errors.New("plugins offline") })
			return nil
		}
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		var attempted []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			attempted = append(attempted, app.Name)
			return nil
		}
		sdktest.CaptureStdout(GinkgoT(), func() {
			Expect(RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)).To(MatchError(ContainSubstring("plugins offline")))
		})
		Expect(model.installation.outcomeRecorder().Results()).To(ContainElement(tui.AppResult{Name: "denied-one", Outcome: tui.OutcomeSkipped}))
		Expect(attempted).To(Equal([]string{"denied-two"}))
	})

	DescribeTable("reports a refusal once and preserves the handoff (#1563)", func(automated bool) {
		windowsApps()
		viper.Set("dry-run", false)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		repo := mocks.NewMockRepository()
		stopPlugins := func(model *SetupModel) {
			model.pluginOnce.Do(func() { model.pluginError = errors.New("plugins offline") })
		}
		var out string
		if automated {
			init := initializeAutomatedPlugins
			DeferCleanup(func() { initializeAutomatedPlugins = init })
			initializeAutomatedPlugins = func(_ context.Context, model *SetupModel) error { stopPlugins(model); return nil }
			out = sdktest.CaptureStdout(GinkgoT(), func() {
				Expect(RunAutomatedSetup(context.Background(), repo, settings)).To(HaveOccurred())
			})
		} else {
			model := newOhMyZshTestModel(home, "bash", false)
			model.repo, model.settings = repo, settings
			model.system.detectedPlatform.OS = "windows"
			stopPlugins(model)
			out = sdktest.CaptureStdout(GinkgoT(), model.installSelectedApps)
			model.step = StepComplete
			out += model.CompletionReport()
			Expect(model.CompletionError()).To(HaveOccurred())
		}
		Expect(out).To(ContainSubstring("Run as administrator: denied-two"))
		Expect(strings.Count(out, "different Windows terminals")).To(Equal(1), out)
	}, Entry("automated", true), Entry("wizard", false))

	It("does not count refused or deferred apps as already installed (#1563)", func() {
		windowsApps()
		GinkgoT().Setenv("PATH", home)
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			Expect(RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)).To(MatchError(tui.ErrPendingInstalls))
		})
		Expect(out).To(ContainSubstring("Run as administrator: denied-two"))
		Expect(out).To(ContainSubstring("deferred to a follow-up command"))
		Expect(out).To(ContainSubstring("denied-one would fail:"))
		Expect(out).NotTo(ContainSubstring("already installed"))
	})

	It("marks a refused app in the plan and gives the reason once", func() {
		originalPlan, originalSplit := planTerminalInstalls, splitsByTerminal
		DeferCleanup(func() { planTerminalInstalls, splitsByTerminal = originalPlan, originalSplit })
		splitsByTerminal = true
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Refused: []tui.AppResult{{Name: "denied-one", Outcome: tui.OutcomeFailed, Err: errors.New("hook needs two terminals")}}}
		}
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			Expect(RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)).To(MatchError(ContainSubstring("hook needs two terminals")))
		})
		Expect(out).To(MatchRegexp(`denied-one.* — cannot install\n`))
		Expect(strings.Count(out, "hook needs two terminals")).To(Equal(1), out)
	})

	DescribeTable("checks the policy after finding apps installed for the other terminal", func(plan tui.TerminalPlan, denied bool) {
		writePolicy("version: '1'\napplications:\n  deny: [denied-one]\n")
		originalPlan, originalSplit := planTerminalInstalls, splitsByTerminal
		DeferCleanup(func() { planTerminalInstalls, splitsByTerminal = originalPlan, originalSplit })
		splitsByTerminal = true
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return plan
		}

		var runErr error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			runErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})

		if denied {
			Expect(runErr).To(MatchError(ContainSubstring(`"denied-one"`)))
			Expect(out).NotTo(ContainSubstring("devex install"))
			return
		}
		Expect(runErr).NotTo(HaveOccurred())
	},
		Entry("an installed app is allowed", tui.TerminalPlan{Present: []string{"denied-one"}}, false),
		Entry("an app left to install is denied without a command", tui.TerminalPlan{Other: []string{"denied-one"}}, true),
	)

	It("denies vcs-host prerequisites in RunAutomatedApplicationList dry run before printing them", func() {
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
		viper.Set("stack", map[string]any{"vcs-host": "github"})
		writePolicy("version: '1'\napplications:\n  deny: ['GitHub CLI']\n")

		var runErr error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			runErr = RunAutomatedApplicationList(context.Background(), mocks.NewMockRepository(), loaded, nil, installNothing)
		})

		Expect(runErr).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"GitHub CLI"`),
		)))
		Expect(out).NotTo(ContainSubstring("Required by vcs-host"))
	})
})
