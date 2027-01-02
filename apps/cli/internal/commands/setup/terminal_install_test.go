package setup

import (
	"context"
	"errors"
	"fmt"
	"io"

	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Setup terminal handoff", func() {
	It("preserves pending work in the wizard summary and gives failures precedence", func() {
		m := &SetupModel{step: StepComplete}
		m.installation.pendingInstalls = true
		m.installation.terminalReport = "Run as administrator: Chrome\ndevex install -- 'Chrome'\n"
		Expect(m.CompletionReport()).To(ContainSubstring(m.installation.terminalReport))
		Expect(m.CompletionReport()).NotTo(ContainSubstring("successfully set up"))
		Expect(m.CompletionReport()).To(ContainSubstring("Your environment is configured for"))
		Expect(m.CompletionError()).To(MatchError(tui.ErrPendingInstalls))
		m.recordInstallationErrors(errors.New("editor failed"))
		Expect(m.CompletionReport()).To(ContainSubstring(m.installation.terminalReport))
		Expect(m.CompletionError()).To(MatchError(ContainSubstring("editor failed")))
	})
	It("finishes the rest of setup in the wizard when apps are left", func() {
		original := runAppInstallation
		DeferCleanup(func() { runAppInstallation = original })
		runAppInstallation = func(_ context.Context, _ []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings, report io.Writer, _ func() error, _ func([]types.CrossPlatformApp) error) error {
			fmt.Fprintln(report, "Run as administrator: Chrome")
			return tui.ErrPendingInstalls
		}
		m := newOhMyZshTestModel(GinkgoT().TempDir(), "zsh", false)
		m.repo = mocks.NewMockRepository()
		// The stubbed initialization failure shows that finalization ran.
		m.pluginOnce.Do(func() { m.pluginError = errors.New("plugins offline") })
		sdktest.CaptureStdout(GinkgoT(), m.installSelectedApps)

		Expect(m.installation.terminalReport).To(ContainSubstring("Chrome"))
		Expect(m.installation.getErrors()).To(ConsistOf(ContainSubstring("plugins offline")))
	})

	It("drops a running Docker check when the last Docker app leaves the plan", func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		m := newOhMyZshTestModel(GinkgoT().TempDir(), "zsh", false)
		m.repo = mocks.NewMockRepository()
		canceled := false
		m.selections.planCancel = func() { canceled = true }
		m.selections.planChecking = true
		running := m.selections.planGeneration
		Expect(m.refreshConfirmation()).To(BeNil())
		Expect(canceled).To(BeTrue())
		Expect(m.selections.planChecking).To(BeFalse())
		Expect(m.selections.planGeneration).NotTo(Equal(running))
	})

	Describe("Windows Confirmation screen terminal split", func() {
		winApp := func(name string, channels ...string) types.CrossPlatformApp {
			opts := make([]types.InstallOption, 0, len(channels))
			for i, provider := range channels {
				opts = append(opts, types.InstallOption{
					Provider:  provider,
					Platforms: []string{"windows"},
					Official:  i == 0,
					Config:    map[string]any{"packages": []string{name + "-" + provider}},
				})
			}
			return types.CrossPlatformApp{Name: name, Default: true, Install: opts}
		}

		newWindowsModel := func(apps ...types.CrossPlatformApp) *SetupModel {
			return &SetupModel{
				step: StepGitConfig,
				system: SystemInfo{
					shells:           []string{"powershell"},
					detectedPlatform: platform.DetectionResult{OS: "windows", Distribution: "windows"},
				},
				git: GitConfiguration{
					gitFullName: "Ada Lovelace",
					gitEmail:    "ada@example.com",
				},
				selections: UISelections{
					selectedChannels: map[string]string{},
				},
				repo:     mocks.NewMockRepository(),
				settings: config.CrossPlatformSettings{ApplicationOverrides: apps},
			}
		}

		BeforeEach(func() {
			DeferCleanup(types.PinCatalogOSForTesting("windows"))
			origSplit, origPlan, origCheck := splitsByTerminal, planTerminalInstalls, installedAppsCheck
			DeferCleanup(func() {
				splitsByTerminal = origSplit
				planTerminalInstalls = origPlan
				installedAppsCheck = origCheck
			})
			splitsByTerminal = true
			installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool {
				return map[string]bool{}
			}
		})

		It("shows missing Docker prerequisites and deferred containers on confirmation", func() {
			original := checkDesktop
			DeferCleanup(func() { checkDesktop = original })
			checkDesktop = func(context.Context, string, string) []dockerdesktop.Check {
				return []dockerdesktop.Check{{Name: "WSL 2", Outcome: dockerdesktop.Failed, Message: "Run wsl --update."}}
			}
			desktop := winApp("Docker", "winget")
			desktop.Install[0].SystemRequirements.DockerDesktop = true
			planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, preview bool) tui.TerminalPlan {
				Expect(preview).To(BeTrue())
				return tui.TerminalPlan{Ready: apps[:1], Waiting: []string{"Redis"}, WaitReason: "Start Docker Desktop."}
			}
			m, cmd := newWindowsModel(desktop, winApp("Redis", "docker")).nextStep()
			after, _ := m.Update(cmd())
			view := after.(*SetupModel).renderInstallPlan()
			Expect(view).To(ContainSubstring("Cannot install: Run wsl --update."))
			Expect(view).To(ContainSubstring("Total: 0 apps to install, 1 deferred, 1 cannot install"))
			Expect(view).To(ContainSubstring("waiting for Docker. Install Docker Desktop"))
			Expect(view).NotTo(ContainSubstring("another terminal"))
			warnings := map[string]string{}
			desktopWarnings(context.Background(), []types.CrossPlatformApp{desktop}, map[string]bool{"Docker": true}, warnings)
			Expect(warnings).To(BeEmpty())
		})

		It("computes refused and deferred apps asynchronously before Enter can confirm without recording failures", func() {
			var previewFlags []bool
			planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, preview bool) tui.TerminalPlan {
				previewFlags = append(previewFlags, preview)
				return tui.TerminalPlan{
					Ready:   []types.CrossPlatformApp{apps[0]},
					Present: []string{"AlreadyThere"},
					Other:   []string{"AdminApp"},
					Blocked: []string{"BlockedApp"},
					Refused: []tui.AppResult{{Name: "BrokenApp", Outcome: tui.OutcomeFailed, Err: errors.New("hook needs two terminals")}},
				}
			}

			m := newWindowsModel(
				winApp("ReadyApp", "winget"),
				winApp("AlreadyThere", "winget"),
				winApp("AdminApp", "winget"),
				winApp("BlockedApp", "winget"),
				winApp("BrokenApp", "winget"),
			)

			// Entering Confirmation starts an async check without blocking the UI.
			updated, cmd := m.nextStep()
			Expect(updated.step).To(Equal(StepConfirmation))
			Expect(cmd).NotTo(BeNil())
			Expect(previewFlags).To(BeEmpty())

			// Enter cannot confirm while the check is still running.
			enterModel, enterCmd := updated.handleEnter()
			Expect(enterModel.step).To(Equal(StepConfirmation))
			Expect(enterCmd).To(BeNil())
			Expect(updated.View().Content).To(ContainSubstring("Checking installed applications"))

			// Running the command computes the split in preview mode.
			msg := cmd()
			Expect(previewFlags).To(Equal([]bool{true}))

			after, _ := updated.Update(msg)
			m = after.(*SetupModel)
			view := m.View().Content
			Expect(view).To(ContainSubstring("cannot install: hook needs two terminals"))
			Expect(view).To(ContainSubstring("deferred to a follow-up command (needs another terminal)"))
			Expect(view).To(ContainSubstring("deferred to a follow-up command (dependency needs another terminal)"))
			Expect(view).To(ContainSubstring("AlreadyThere"))
			Expect(view).To(ContainSubstring("already installed, will skip"))
			Expect(view).To(ContainSubstring("Total: 1 apps to install, 1 already installed, 2 deferred, 1 cannot install"))

			// Preview must not record failures or outcomes.
			Expect(m.HasErrors()).To(BeFalse())
			Expect(m.installation.outcomes).To(BeNil())

			// Once ready, Enter can proceed to installation.
			confirmed, installCmd := m.handleEnter()
			Expect(confirmed.step).To(Equal(StepInstalling))
			Expect(installCmd).NotTo(BeNil())
		})

		It("recomputes on Space, d, c, and going back, ignoring late results for older plans", func() {
			var planned [][]string
			var channelsSeen []string
			planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
				names := make([]string, 0, len(apps))
				var plan tui.TerminalPlan
				for _, app := range apps {
					names = append(names, app.Name)
					channelsSeen = append(channelsSeen, app.Name+":"+app.SelectedChannel())
					if app.Name == "AdminApp" {
						plan.Other = append(plan.Other, app.Name)
					} else {
						plan.Ready = append(plan.Ready, app)
					}
				}
				planned = append(planned, names)
				return plan
			}

			m := newWindowsModel(
				winApp("AdminApp", "winget", "scoop"),
				winApp("ReadyApp", "winget"),
			)
			m, cmd1 := m.nextStep()
			Expect(cmd1).NotTo(BeNil())

			// Before cmd1 finishes, Space excludes AdminApp and starts a newer check.
			u, cmd2 := m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			m = u.(*SetupModel)
			Expect(cmd2).NotTo(BeNil())

			// Deliver newer check first, then stale older check: stale result must be ignored.
			msg2 := cmd2()
			msg1 := cmd1()
			u, _ = m.Update(msg2)
			m = u.(*SetupModel)
			Expect(m.View().Content).To(ContainSubstring("Total: 1 apps to install"))
			Expect(m.View().Content).NotTo(ContainSubstring("deferred"))

			u, _ = m.Update(msg1)
			m = u.(*SetupModel)
			Expect(m.View().Content).To(ContainSubstring("Total: 1 apps to install"))
			Expect(m.View().Content).NotTo(ContainSubstring("deferred"))

			// Re-include AdminApp with Space, then switch channel with 'c'.
			u, cmd3 := m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			m = u.(*SetupModel)
			u, _ = m.Update(cmd3())
			m = u.(*SetupModel)
			Expect(m.View().Content).To(ContainSubstring("1 deferred"))

			u, cmd4 := m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
			m = u.(*SetupModel)
			Expect(cmd4).NotTo(BeNil())
			u, _ = m.Update(cmd4())
			m = u.(*SetupModel)
			Expect(channelsSeen).To(ContainElement("AdminApp:scoop"))

			// 'd' skips all defaults and clears deferred totals.
			u, cmd5 := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
			m = u.(*SetupModel)
			Expect(cmd5).NotTo(BeNil())
			u, _ = m.Update(cmd5())
			m = u.(*SetupModel)
			Expect(m.View().Content).To(ContainSubstring("Total: 0 apps to install"))
			Expect(m.View().Content).NotTo(ContainSubstring("deferred"))

			// Going back invalidates an in-flight check.
			u, cmd6 := m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
			m = u.(*SetupModel)
			Expect(cmd6).NotTo(BeNil())
			m, _ = m.prevStep()
			Expect(m.step).To(Equal(StepGitConfig))
			u, _ = m.Update(cmd6())
			m = u.(*SetupModel)
			Expect(m.installation.deferredApps).To(BeEmpty())
			Expect(planned).NotTo(BeEmpty())
		})

		It("stops a check that is replaced or left, and limits its time", func() {
			var checks []context.Context
			installedAppsCheck = func(ctx context.Context, _ []types.CrossPlatformApp) map[string]bool {
				checks = append(checks, ctx)
				return nil
			}
			planTerminalInstalls = func(ctx context.Context, _ []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
				Expect(ctx.Err()).To(MatchError(context.Canceled))
				return tui.TerminalPlan{}
			}
			m, first := newWindowsModel(winApp("ReadyApp", "winget")).nextStep()
			u, second := m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			first()
			m, _ = u.(*SetupModel).prevStep()
			second()
			Expect(m.step).To(Equal(StepGitConfig))
			Expect(checks).To(HaveLen(2))
			for _, ctx := range checks {
				Expect(ctx.Err()).To(MatchError(context.Canceled))
				_, limited := ctx.Deadline()
				Expect(limited).To(BeTrue())
			}
		})

		It("starts nothing with n while a check runs, and stops the check on quit", func() {
			var check context.Context
			installedAppsCheck = func(ctx context.Context, _ []types.CrossPlatformApp) map[string]bool {
				check = ctx
				return nil
			}
			planTerminalInstalls = func(ctx context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
				Expect(ctx.Err()).To(MatchError(context.Canceled))
				return tui.TerminalPlan{Ready: apps}
			}
			m, pending := newWindowsModel(winApp("ReadyApp", "winget")).nextStep()
			u, cmd := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
			Expect(u.(*SetupModel).step).To(Equal(StepConfirmation))
			Expect(cmd).To(BeNil())
			_, quit := u.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
			Expect(quit()).To(Equal(tea.Quit()))
			pending()
			Expect(check.Err()).To(MatchError(context.Canceled))
		})

		It("starts the installation with n like Enter does", func() {
			m := newWindowsModel(winApp("ReadyApp", "winget"))
			m.system.detectedPlatform.OS = "linux"
			m.step = StepConfirmation
			u, cmd := m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
			Expect(u.(*SetupModel).step).To(Equal(StepInstalling))
			Expect(cmd).NotTo(BeNil())
		})

		It("states when every application in the plan is refused or deferred", func() {
			planTerminalInstalls = func(_ context.Context, _ []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
				return tui.TerminalPlan{
					Other:   []string{"AdminApp"},
					Refused: []tui.AppResult{{Name: "BrokenApp", Outcome: tui.OutcomeFailed, Err: errors.New("cannot split hooks")}},
				}
			}

			m := newWindowsModel(
				winApp("AdminApp", "winget"),
				winApp("BrokenApp", "winget"),
			)
			m, cmd := m.nextStep()
			Expect(cmd).NotTo(BeNil())
			u, _ := m.Update(cmd())
			m = u.(*SetupModel)

			view := m.View().Content
			Expect(view).To(ContainSubstring("Total: 0 apps to install, 1 deferred, 1 cannot install"))
			Expect(view).To(ContainSubstring("Every application in this plan is refused or deferred to another terminal."))
		})

		It("keeps Confirmation synchronous on Linux and macOS without calling planTerminalInstalls", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			splitsByTerminal = false
			called := false
			planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
				called = true
				return tui.TerminalPlan{}
			}

			m := newWindowsModel(types.CrossPlatformApp{
				Name: "bat", Default: true,
				Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bat"}}}},
			})
			m.system.detectedPlatform = platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}
			m, cmd := m.nextStep()
			Expect(m.step).To(Equal(StepConfirmation))
			Expect(cmd).To(BeNil())
			Expect(called).To(BeFalse())
		})
	})
})
