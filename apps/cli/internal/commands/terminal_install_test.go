package commands

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"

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
	DescribeTable("keeps deferred apps pending and out of the batch and observer", func(fail bool) {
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
		Expect(out.String()).To(ContainSubstring("Run as administrator: Deferred"))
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
	}, Entry("after success", false), Entry("after failure", true))
})

var _ = Describe("Setup with an application list and apps for another terminal", func() {
	DescribeTable("still configures Git", func(gitErr error) {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}))
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		viper.Set("applications", []any{"Deferred"})

		oldPlan, oldPrepare, oldGit := planTerminalInstalls, prepareApplicationInstallers, configureAutomatedGit
		DeferCleanup(func() {
			planTerminalInstalls, prepareApplicationInstallers, configureAutomatedGit = oldPlan, oldPrepare, oldGit
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Other: []string{"Deferred"}}
		}
		configured := false
		configureAutomatedGit = func(context.Context, types.Repository, config.CrossPlatformSettings) error {
			configured = true
			return gitErr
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

		Expect(configured).To(BeTrue())
		Expect(out.String()).To(ContainSubstring("Run as administrator: Deferred"))
		if gitErr != nil {
			Expect(err).To(MatchError(gitErr))
			Expect(errors.Is(err, tui.ErrPendingInstalls)).To(BeFalse())
			return
		}
		Expect(err).To(MatchError(tui.ErrPendingInstalls))
	}, Entry("and reports the apps left", nil), Entry("and lets a Git failure decide the exit code", errors.New("git failed")))
})
