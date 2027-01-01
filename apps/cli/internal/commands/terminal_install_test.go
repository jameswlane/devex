package commands

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Plain terminal selection", func() {
	It("records a refused hook and its dependent while installing other apps (#1563)", func() {
		if runtime.GOOS != "windows" {
			Skip("Windows terminal policy")
		}
		ctx := context.Background()
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", home)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		DeferCleanup(viper.Reset)
		oldPrepare, oldInstall, oldAdapter := prepareApplicationInstallers, installApplication, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, sdk.DefaultPrivilegeAdapter = oldPrepare, oldInstall, oldAdapter
		})
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return false, nil })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		var installed []string
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
		apps := []types.CrossPlatformApp{{Name: "Editor"}, {Name: "Child", DependsOn: []string{"Editor"}}, {Name: "Ready"}}
		for i := range apps {
			apps[i].Install = []types.InstallOption{{Provider: "winget", Scope: "user", Config: types.ProviderConfig([]string{apps[i].Name}, nil)}}
		}
		apps[0].Hooks.PostInstall = []types.InstallCommand{{Shell: "echo ready"}}
		var out bytes.Buffer
		var observed []string
		err := runPlainInstallObserved(ctx, &out, apps, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil, func(name, status string, _ error) {
			observed = append(observed, name+" "+status)
		}, true)
		Expect(installed).To(Equal([]string{"Ready"}))
		Expect(err).To(HaveOccurred())
		Expect(observed).To(ConsistOf("Editor failed", "Child failed", "Ready installed"))
		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(ctx, state.RunFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Status).To(Equal(state.RunStatusFailed))
		ops, err := store.ListOperationsByRun(ctx, runs[0].ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(ops).To(ContainElement(And(HaveField("StepID", "Editor"), HaveField("Status", state.OperationStatusFailed))))
	})

	It("marks waiting Docker containers pending in JSON and MCP plans", func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		viper.Reset()
		DeferCleanup(viper.Reset)
		terminal := tui.TerminalPlan{Waiting: []string{"PostgreSQL"}, WaitReason: "Start Docker Desktop."}
		snapshot := agentapi.ExecutionSnapshot{Plan: agentapi.Plan{Apps: []agentapi.PlannedApp{{Name: "PostgreSQL", UnknownEffects: true, AlreadyInstalled: true}}}}
		desktopPlanWarnings(context.Background(), &snapshot, terminal, nil)
		app := snapshot.Plan.Apps[0]
		Expect(app.AlreadyInstalled).To(BeFalse())
		Expect(app.UnknownEffects).To(BeFalse())
		Expect(app.Effects).To(Equal([]string{"Waiting for Docker: Start Docker Desktop."}))
		Expect(snapshot.Plan.Warnings).To(ContainElement("devex install -- PostgreSQL"))
	})

	DescribeTable("keeps deferred apps pending and out of the batch", func(fail, container bool) {
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		oldPlan, oldBatch, oldPrepare, oldInstall := planTerminalInstalls, preparePackageBatch, prepareApplicationInstallers, installApplication
		DeferCleanup(func() {
			planTerminalInstalls, preparePackageBatch, prepareApplicationInstallers, installApplication = oldPlan, oldBatch, oldPrepare, oldInstall
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		apps := []types.CrossPlatformApp{{Name: "Ready"}, {Name: "Deferred"}}
		planTerminalInstalls = func(_ context.Context, all []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			if container {
				return tui.TerminalPlan{Ready: all[:1], Waiting: []string{"Deferred"}, WaitReason: "Start Docker Desktop."}
			}
			return tui.TerminalPlan{Ready: all[:1], Other: []string{"Deferred"}}
		}
		var batched []types.CrossPlatformApp
		preparePackageBatch = func(_ context.Context, selected []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) (tui.PackageBatch, error) {
			batched = selected
			return tui.PackageBatch{}, nil
		}
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			if fail {
				return errors.New("native failure")
			}
			return nil
		}
		var out bytes.Buffer
		var observed []string
		ctx := context.Background()
		err := runPlainInstallObserved(ctx, &out, apps, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil, func(name, status string, _ error) { observed = append(observed, name+" "+status) }, true)
		if container {
			Expect(out.String()).To(ContainSubstring("Waiting for Docker: Deferred"))
			Expect(observed).To(HaveLen(2))
			Expect(observed[0]).To(Equal("Deferred not_run"))
			observed = observed[1:]
		} else {
			Expect(out.String()).To(ContainSubstring("Run as administrator: Deferred"))
		}
		Expect(batched).To(Equal(apps[:1]))
		if fail {
			Expect(err).To(MatchError(ContainSubstring("native failure")))
			Expect(errors.Is(err, tui.ErrPendingInstalls)).To(BeFalse())
			Expect(observed).To(Equal([]string{"Ready failed"}))
		} else {
			Expect(errors.Is(err, tui.ErrPendingInstalls)).To(BeTrue())
			Expect(observed).To(Equal([]string{"Ready installed"}))
		}
		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(ctx, state.RunFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Status).NotTo(Equal(state.RunStatusSucceeded))
		ops, err := store.ListOperationsByRun(ctx, runs[0].ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(ops).To(ContainElement(And(HaveField("StepID", "Deferred"), HaveField("Status", state.OperationStatusPending))))
	}, Entry("after success", false, false), Entry("after failure", true, false), Entry("Docker Desktop installer fails", true, true), Entry("Docker Desktop installed but not ready", false, true))
})

var _ = Describe("Setup with an application list and apps for another terminal", func() {
	DescribeTable("still configures Git", func(gitName string) {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}))
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		viper.Set("applications", []any{"Deferred"})

		// Offline without tool-git, a Git identity cannot be written.
		viper.Set("offline", true)
		viper.Set("setup.git.name", gitName)

		oldPlan, oldPrepare := planTerminalInstalls, prepareApplicationInstallers
		DeferCleanup(func() { planTerminalInstalls, prepareApplicationInstallers = oldPlan, oldPrepare })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Other: []string{"Deferred"}}
		}

		settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{
			Name:    "Deferred",
			Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "deferred", "version": "1"}}}}},
		}}}
		cmd := NewSetupCmd(mocks.NewMockRepository(), settings)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs([]string{"--non-interactive"})
		err := cmd.Execute()

		Expect(out.String()).To(ContainSubstring("Run as administrator: Deferred"))
		if gitName != "" {
			Expect(err).To(MatchError(ContainSubstring("tool-git is not installed")))
			Expect(errors.Is(err, tui.ErrPendingInstalls)).To(BeFalse())
			return
		}
		Expect(err).To(MatchError(tui.ErrPendingInstalls))
	}, Entry("and reports the apps left", ""), Entry("and lets a Git failure decide the exit code", "Ada"))
})
