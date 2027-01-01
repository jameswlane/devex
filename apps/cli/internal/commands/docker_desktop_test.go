package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Docker Desktop on macOS (#138)", func() {
	var (
		installed []string
		out       bytes.Buffer
		repo      *mocks.MockRepository
		settings  config.CrossPlatformSettings
	)
	app := func(name, provider string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Description: name, Category: "Databases", Install: []types.InstallOption{{
			Provider: provider, Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{name}},
		}}}
	}
	docker := app("Docker", "brew")
	docker.Verify.Binary = "docker"
	docker.Install[0].SystemRequirements.DockerDesktop = true
	database := app("Database", "docker")

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		installed, repo = nil, mocks.NewMockRepository()
		out.Reset()
		settings = config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), ApplicationOverrides: []types.CrossPlatformApp{docker, database}}
		oldPrepare, oldInstall, oldBatch := prepareApplicationInstallers, installApplication, preparePackageBatch
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, preparePackageBatch = oldPrepare, oldInstall, oldBatch
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
	})
	pin := func(status dockerdesktop.Status) { DeferCleanup(tui.SetDesktopStateForTesting(status)) }
	existing := func() { sdktest.NewRecorder(GinkgoT(), "docker") }
	rollback := func(apps ...types.CrossPlatformApp) error {
		return runRollbackBatch(context.Background(), &out, apps, repo, settings, nil)
	}

	It("keeps a confirmed plan valid when the engine starts before it runs", func() {
		resolve := func() agentapi.ExecutionSnapshot {
			snapshot, err := resolveInstallExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Database"}, Repo: repo}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())
			return snapshot
		}
		waitingEffect := ContainElement(And(HaveField("Name", "Database"), HaveField("Effects", ContainElement("Waiting for Docker: Start Docker Desktop."))))
		pin(dockerdesktop.NeedsStart)
		waiting := resolve()
		Expect(waiting.Plan.Apps).To(waitingEffect)
		Expect(waiting.Plan.Warnings).To(ContainElement("devex install -- Database"))
		pin(dockerdesktop.Ready)
		ready := resolve()
		Expect(ready.Plan.Apps).NotTo(waitingEffect)
		Expect(ready.Digest).To(Equal(waiting.Digest))
	})

	It("does not hold back a container that a run would skip", func() {
		sdktest.NewRecorder(GinkgoT(), "database")
		tracked := database
		tracked.Verify.Binary = "database"
		settings.ApplicationOverrides = []types.CrossPlatformApp{docker, tracked}
		data, err := json.Marshal(tracked)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:database", string(data))).To(Succeed())
		resolve := func(status dockerdesktop.Status) agentapi.ExecutionSnapshot {
			pin(status)
			snapshot, err := resolveInstallExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Database"}, Repo: repo}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())
			return snapshot
		}
		stopped := resolve(dockerdesktop.NeedsStart)
		Expect(stopped.Plan.Warnings).NotTo(ContainElement(ContainSubstring("Waiting for Docker")))
		Expect(stopped.Digest).To(Equal(resolve(dockerdesktop.Ready).Digest))
		pin(dockerdesktop.NeedsStart)
		Expect(previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{tracked}, repo, settings, nil, &out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Already installed: Database"))
		Expect(out.String()).NotTo(ContainSubstring("Waiting for Docker"))
	})

	It("shows the hooks of a waiting container before the plan is confirmed", func() {
		hooked := database
		hooked.Install = slices.Clone(database.Install)
		hooked.Install[0].Hooks.PostInstall = []types.InstallCommand{{Shell: "echo seeded"}}
		settings.ApplicationOverrides = []types.CrossPlatformApp{docker, hooked}
		describe := func(status dockerdesktop.Status) plannedInstall {
			pin(status)
			ctx := context.Background()
			snapshot, err := resolveInstallExecution(ctx, settings, agentapi.PlanRequest{Names: []string{"Database"}, Repo: repo}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())
			planned := make([]plannedInstall, len(snapshot.Plan.Apps))
			for i, app := range snapshot.Plan.Apps {
				planned[i].PlannedApp = app
			}
			Expect(describePlannedInstalls(ctx, repo, &snapshot, planned, newInstallDescriber(false, nil))).To(Succeed())
			i := slices.IndexFunc(planned, func(app plannedInstall) bool { return app.Name == "Database" })
			Expect(i).To(BeNumerically(">=", 0))
			return planned[i]
		}
		waiting := describe(dockerdesktop.NeedsStart)
		Expect(waiting.Effects).To(ContainElement("Waiting for Docker: Start Docker Desktop."))
		Expect(waiting.AlreadyInstalled).To(BeFalse())
		Expect(waiting.Hooks).To(ContainElement(HaveField("Command", ContainSubstring("echo seeded"))))
		Expect(waiting.Hooks).To(Equal(describe(dockerdesktop.Ready).Hooks))
	})

	It("warns in the plan that a rollback batch can't start its containers", func() {
		pin(dockerdesktop.NeedsStart)
		snapshot, err := resolveInstallExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Database"}, Repo: repo}, agentapi.ExecutionPolicy{RollbackOnFailure: true}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.Plan.Warnings).To(ContainElement("Rollback batch would fail: cannot install the rollback batch until Docker is ready: Database. Start Docker Desktop."))
	})

	It("installs nothing in a rollback batch whose containers would fail", func() {
		pin(dockerdesktop.NotInstalled)
		Expect(rollback(docker, database)).To(MatchError(ContainSubstring("until Docker is ready: Database. " + string(dockerdesktop.NotInstalled))))
		Expect(installed).To(BeEmpty())
	})

	It("says what is left after a rollback batch installs Desktop", func() {
		pin(dockerdesktop.FirstStart)
		Expect(rollback(docker)).To(Succeed())
		Expect(installed).To(Equal([]string{"Docker"}))
		Expect(out.String()).To(ContainSubstring("Docker is installed but not ready. " + string(dockerdesktop.FirstStart)))
	})

	It("leaves an existing Desktop alone in a rollback batch", func() {
		existing()
		pin(dockerdesktop.Ready)
		Expect(rollback(docker, database)).To(Succeed())
		Expect(installed).To(Equal([]string{"Database"}))
		Expect(out.String()).To(ContainSubstring("skipped Docker (already installed)"))
	})

	It("leaves an existing Desktop alone when a run is resumed", func() {
		pin(dockerdesktop.Ready)
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{Preinstalled: map[string]bool{"Docker": true, "Database": true}}, nil
		}
		ctx := state.WithResumeParent(context.Background(), "earlier-run")
		Expect(runPlainInstall(ctx, &out, []types.CrossPlatformApp{docker, database}, repo, settings, nil)).To(Succeed())
		Expect(installed).To(Equal([]string{"Database"}))
	})

	It("previews no first start for a Mac that can't run Desktop", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "sw_vers")
		recorder.Script("sw_vers", []string{"-productVersion"}, sdktest.Response{Stdout: "13.7\n"})
		pin(dockerdesktop.NotInstalled)
		err := previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{docker, database}, repo, settings, nil, &out, nil)
		Expect(err).To(MatchError(tui.ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring("Update to macOS 14 or later"))
		Expect(out.String()).To(ContainSubstring("Cannot install Docker via brew"))
		Expect(out.String()).NotTo(ContainSubstring("After installing"))
		Expect(out.String()).To(ContainSubstring("Waiting for Docker: Database. " + string(dockerdesktop.NotInstalled)))
	})
})
