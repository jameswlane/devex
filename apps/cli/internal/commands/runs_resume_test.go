package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

// The resumable-docker templates below install a package no host has: the
// executor skips a single-package apt step whose package dpkg already lists,
// and CI runners ship docker-ce.
type resumeFakePluginExecutor struct {
	calls           []string
	failOn          string
	onDockerInstall func()
}

func (e *resumeFakePluginExecutor) RunPlugin(_ context.Context, pluginName string, req sdk.Request, _ templateexec.PluginExecOptions) (sdk.Response, error) {
	key := pluginName + ":" + req.Command
	e.calls = append(e.calls, key)
	if pluginName == "package-manager-apt" && req.Command == sdk.CommandInstall && e.onDockerInstall != nil {
		e.onDockerInstall()
	}
	if e.failOn != "" && key == e.failOn {
		return sdk.Response{}, errors.New("simulated failure on " + key)
	}
	return sdk.Response{
		Results: []sdk.Result{{Item: req.Command, Status: sdk.StatusInstalled}},
	}, nil
}

var _ = Describe("Run resume command", func() {
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "runs.db"))
	})
	It("replays a canceled application selection and links the new attempt", func() {
		apps := []types.CrossPlatformApp{{Name: "app", Install: []types.InstallOption{{Provider: "script", Config: map[string]any{"options": map[string]any{"command": "fake"}}}}}}
		settings := config.CrossPlatformSettings{ApplicationOverrides: apps}
		run, err := state.StartApplicationRun(context.Background(), apps, settings)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.Finish(context.Background(), context.Canceled)).To(Succeed())
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers = oldPrepare; installApplication = oldInstall })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		calls := 0
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			calls++
			Expect(app.Name).To(Equal("app"))
			return nil
		}
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("app")).To(Succeed())
		oldNative := nativeApplicationInstalled
		nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
		DeferCleanup(func() { nativeApplicationInstalled = oldNative })
		cmd := newRunsResumeCmd(repo, settings, nil)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetArgs([]string{run.ID})
		Expect(cmd.Execute()).To(Succeed())
		Expect(calls).To(Equal(1))
		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(context.Background(), state.RunFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		Expect(runs[1].ResumeOf).To(Equal(run.ID))
		Expect(runs[1].Status).To(Equal(state.RunStatusSucceeded))
	})
	It("schedules resumed apps against the full catalog, not only the apps in the run (#810)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		option := func(command string) types.InstallOption {
			return types.InstallOption{Provider: "script", Config: map[string]any{"options": map[string]any{"command": command}}}
		}
		// Middle needs Owner, which is outside the run. Root shares Owner's
		// command and needs Middle, so matching inside the run is a cycle.
		owner := types.CrossPlatformApp{Name: "Owner", Install: []types.InstallOption{option("shared")}}
		middle := types.CrossPlatformApp{Name: "Middle", DependsOn: []string{"shared"}, Install: []types.InstallOption{option("middle")}}
		root := types.CrossPlatformApp{Name: "Root", DependsOn: []string{"Middle"}, Install: []types.InstallOption{option("shared")}}
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{owner, middle, root}}
		run, err := state.StartApplicationRun(context.Background(), []types.CrossPlatformApp{middle, root}, settings)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.Finish(context.Background(), context.Canceled)).To(Succeed())
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers = oldPrepare; installApplication = oldInstall })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		var installed []string
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
		cmd := newRunsResumeCmd(mocks.NewMockRepository(), settings, nil)
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetArgs([]string{run.ID})
		Expect(cmd.Execute()).To(Succeed())
		Expect(installed).To(Equal([]string{"Middle", "Root"}))
	})
	It("rejects inherited dry-run before opening state or executing work", func() {
		viper.Set("dry-run", true)
		cmd := newRunsResumeCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil)
		cmd.SetArgs([]string{"missing"})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("resume does not support --dry-run")))
	})
	It("rejects a changed application definition without invoking an installer", func() {
		apps := []types.CrossPlatformApp{{Name: "app"}}
		settings := config.CrossPlatformSettings{ApplicationOverrides: apps}
		run, err := state.StartApplicationRun(context.Background(), apps, settings)
		Expect(err).NotTo(HaveOccurred())
		Expect(run.Finish(context.Background(), context.Canceled)).To(Succeed())
		settings.DebugMode = true
		cmd := newRunsResumeCmd(mocks.NewMockRepository(), settings, nil)
		cmd.SetArgs([]string{run.ID})
		Expect(cmd.Execute()).To(MatchError(ContainSubstring("fingerprint differs")))
	})

	It("replays recorded command_exists probes on resume after docker-catalog installs dockerd", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:           "linux",
			Distribution: "debian",
			Version:      "12",
			Architecture: "amd64",
		}))

		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)

		dockerApp := types.CrossPlatformApp{
			Name:     "Docker",
			Category: "Development Tools",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"packages": []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"},
				},
			}},
		}
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{dockerApp}}

		dockerdPresent := false
		hostLookPath := func(file string) (string, error) {
			if file == "dockerd" && dockerdPresent {
				return "/usr/sbin/dockerd", nil
			}
			return "", exec.ErrNotFound
		}

		// Initial run on a fresh host without dockerd: docker-catalog succeeds
		// (installing dockerd), docker-engine succeeds, postgres fails.
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(homeDir),
			AppResolver: templates.NewAppResolver(settings.GetApplicationByName),
			LookPath:    hostLookPath,
		}
		initialPlan, err := planner.Plan(context.Background(), "databases", templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(initialPlan.CommandProbes).To(Equal(map[string]bool{"dockerd": false, "docker": false}))

		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		fakeExec := &resumeFakePluginExecutor{
			failOn:          "package-manager-docker:install",
			onDockerInstall: func() { dockerdPresent = true },
		}
		rt := templateexec.NewExecutionRuntime(store, fakeExec)
		initialResult, err := rt.Execute(context.Background(), *initialPlan, templateexec.ExecuteOptions{
			Concurrency: 1,
			Source:      "databases",
		})
		Expect(err).To(MatchError(ContainSubstring("simulated failure")))
		Expect(dockerdPresent).To(BeTrue(), "docker-catalog must have installed dockerd before the later step failed")

		persisted, err := store.GetRun(context.Background(), initialResult.RunID)
		Expect(err).NotTo(HaveOccurred())
		Expect(persisted.CommandProbes).To(Equal(map[string]bool{"dockerd": false, "docker": false}))
		Expect(store.Close()).To(Succeed())

		// Now resume with dockerd present on the host: replanning must replay
		// the recorded dockerd=false probe so the fingerprint matches and the
		// resumed attempt completes.
		templateResolverTestMu.Lock()
		DeferCleanup(templateResolverTestMu.Unlock)
		oldLookPath := resumeCommandLookPath
		oldResolver := templatePluginExecutorResolver
		resumeCommandLookPath = hostLookPath
		fakeExec.failOn = ""
		fakeExec.calls = nil
		templatePluginExecutorResolver = func(_ pluginBootstrapProvider) (templateexec.PluginExecutor, error) {
			return fakeExec, nil
		}
		DeferCleanup(func() {
			resumeCommandLookPath = oldLookPath
			templatePluginExecutorResolver = oldResolver
		})

		dummyBootstrap := func() *bootstrap.PluginBootstrap { return &bootstrap.PluginBootstrap{} }

		// Changed answers must still fail fingerprint validation.
		changedCmd := newRunsResumeCmd(mocks.NewMockRepository(), settings, dummyBootstrap)
		changedCmd.SetOut(&bytes.Buffer{})
		changedCmd.SetArgs([]string{initialResult.RunID, "--answer", "databases=redis"})
		Expect(changedCmd.Execute()).To(MatchError(ContainSubstring("fingerprint differs")))

		// Original answers replan to the same fingerprint and continue.
		var out bytes.Buffer
		resumeCmd := newRunsResumeCmd(mocks.NewMockRepository(), settings, dummyBootstrap)
		resumeCmd.SetOut(&out)
		resumeCmd.SetArgs([]string{initialResult.RunID, "--answer", "databases=postgres"})
		Expect(resumeCmd.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Resume attempt:"))

		store, err = openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(context.Background(), state.RunFilter{TemplateID: "databases"})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(2))
		var resumed state.TemplateRun
		for _, r := range runs {
			if r.ID != initialResult.RunID {
				resumed = r
			}
		}
		Expect(resumed.ResumeOf).To(Equal(initialResult.RunID))
		Expect(resumed.Fingerprint).To(Equal(persisted.Fingerprint))
		Expect(resumed.CommandProbes).To(Equal(map[string]bool{"dockerd": false, "docker": false}))
		Expect(resumed.Status).To(Equal(state.RunStatusSucceeded))
	})

	It("inherits an idempotent docker-catalog step on resume after dockerd is installed", func() {
		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		templatePath := filepath.Join(GinkgoT().TempDir(), "resumable-docker.yaml")
		Expect(os.WriteFile(templatePath, []byte(`schema_version: devex.template/v1
id: resumable-docker
name: Resumable Docker
version: 1.0.0
lifecycle:
  install:
    - id: docker-catalog
      order: 5
      idempotent: true
      if: '!command_exists("dockerd")'
      plugin:
        name: package-manager-apt
        command: install
        args:
          - devex-test-resume-engine
    - id: deploy-app
      order: 10
      depends_on:
        - docker-catalog
      plugin:
        name: package-manager-docker
        command: install
        args:
          - redis:7
`), 0o600)).To(Succeed())

		dockerdPresent := false
		hostLookPath := func(file string) (string, error) {
			if file == "dockerd" && dockerdPresent {
				return "/usr/sbin/dockerd", nil
			}
			return "", exec.ErrNotFound
		}

		planner := templates.TemplatePlanner{
			Manager:  templates.NewTemplateManager(homeDir),
			LookPath: hostLookPath,
		}
		initialPlan, err := planner.Plan(context.Background(), templatePath, templates.PlanOptions{
			Action:       templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{NonInteractive: true},
		})
		Expect(err).NotTo(HaveOccurred())

		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		fakeExec := &resumeFakePluginExecutor{
			failOn:          "package-manager-docker:install",
			onDockerInstall: func() { dockerdPresent = true },
		}
		rt := templateexec.NewExecutionRuntime(store, fakeExec)
		initialResult, err := rt.Execute(context.Background(), *initialPlan, templateexec.ExecuteOptions{
			Concurrency: 1,
			Source:      templatePath,
		})
		Expect(err).To(MatchError(ContainSubstring("simulated failure")))
		Expect(dockerdPresent).To(BeTrue())
		Expect(store.Close()).To(Succeed())

		templateResolverTestMu.Lock()
		DeferCleanup(templateResolverTestMu.Unlock)
		oldLookPath := resumeCommandLookPath
		oldResolver := templatePluginExecutorResolver
		resumeCommandLookPath = hostLookPath
		fakeExec.failOn = ""
		fakeExec.calls = nil
		templatePluginExecutorResolver = func(_ pluginBootstrapProvider) (templateexec.PluginExecutor, error) {
			return fakeExec, nil
		}
		DeferCleanup(func() {
			resumeCommandLookPath = oldLookPath
			templatePluginExecutorResolver = oldResolver
		})

		dummyBootstrap := func() *bootstrap.PluginBootstrap { return &bootstrap.PluginBootstrap{} }
		resumeCmd := newRunsResumeCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{}, dummyBootstrap)
		resumeCmd.SetOut(&bytes.Buffer{})
		resumeCmd.SetArgs([]string{initialResult.RunID})
		Expect(resumeCmd.Execute()).To(Succeed())
		Expect(fakeExec.calls).To(Equal([]string{"package-manager-docker:install"}))
	})

	DescribeTable("refuses to resume when a command_exists check changed under a step that would run again",
		func(failOn string) {
			homeDir := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), homeDir)
			templatePath := filepath.Join(GinkgoT().TempDir(), "resumable-docker.yaml")
			Expect(os.WriteFile(templatePath, []byte(`schema_version: devex.template/v1
id: resumable-docker
name: Resumable Docker
version: 1.0.0
lifecycle:
  install:
    - id: docker-catalog
      order: 5
      if: '!command_exists("dockerd")'
      plugin:
        name: package-manager-apt
        command: install
        args:
          - devex-test-resume-engine
    - id: deploy-app
      order: 10
      plugin:
        name: package-manager-docker
        command: install
        args:
          - redis:7
`), 0o600)).To(Succeed())

			dockerdPresent := false
			hostLookPath := func(file string) (string, error) {
				if file == "dockerd" && dockerdPresent {
					return "/usr/sbin/dockerd", nil
				}
				return "", exec.ErrNotFound
			}
			planner := templates.TemplatePlanner{Manager: templates.NewTemplateManager(homeDir), LookPath: hostLookPath}
			initialPlan, err := planner.Plan(context.Background(), templatePath, templates.PlanOptions{
				Action:       templates.LifecycleInstall,
				InputOptions: templates.InputResolverOptions{NonInteractive: true},
			})
			Expect(err).NotTo(HaveOccurred())

			store, err := openTemplateStateStore()
			Expect(err).NotTo(HaveOccurred())
			fakeExec := &resumeFakePluginExecutor{failOn: failOn}
			rt := templateexec.NewExecutionRuntime(store, fakeExec)
			initialResult, err := rt.Execute(context.Background(), *initialPlan, templateexec.ExecuteOptions{Concurrency: 1, Source: templatePath})
			Expect(err).To(MatchError(ContainSubstring("simulated failure")))
			Expect(store.Close()).To(Succeed())

			// The user then installs another Docker engine (such as docker.io).
			dockerdPresent = true

			templateResolverTestMu.Lock()
			DeferCleanup(templateResolverTestMu.Unlock)
			oldLookPath := resumeCommandLookPath
			oldResolver := templatePluginExecutorResolver
			resumeCommandLookPath = hostLookPath
			fakeExec.failOn = ""
			fakeExec.calls = nil
			templatePluginExecutorResolver = func(_ pluginBootstrapProvider) (templateexec.PluginExecutor, error) {
				return fakeExec, nil
			}
			DeferCleanup(func() {
				resumeCommandLookPath = oldLookPath
				templatePluginExecutorResolver = oldResolver
			})

			dummyBootstrap := func() *bootstrap.PluginBootstrap { return &bootstrap.PluginBootstrap{} }
			resumeCmd := newRunsResumeCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{}, dummyBootstrap)
			resumeCmd.SetOut(&bytes.Buffer{})
			resumeCmd.SetArgs([]string{initialResult.RunID})
			Expect(resumeCmd.Execute()).To(MatchError(ContainSubstring("step docker-catalog would run again but the live host would no longer plan it")))
			Expect(fakeExec.calls).To(BeEmpty())
		},
		Entry("docker-catalog failed before it installed anything", "package-manager-apt:install"),
		// A completed step without idempotent: true is not inherited: resume
		// would install it again over the engine the user installed.
		Entry("docker-catalog completed but is not idempotent", "package-manager-docker:install"),
	)
})
