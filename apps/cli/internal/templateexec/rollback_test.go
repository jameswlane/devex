package templateexec_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type schemaAdvertisingPluginExecutor struct {
	recordingPluginExecutor
	store      *pluginschema.Store
	installed  map[string]sdk.PluginMetadata
	schemaJSON json.RawMessage
}

func (s *schemaAdvertisingPluginExecutor) Schemas() *pluginschema.Store { return s.store }

func (s *schemaAdvertisingPluginExecutor) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return s.installed
}

func (s *schemaAdvertisingPluginExecutor) RunInstalledPlugin(_ context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	if req.Command == sdk.CommandSchema {
		return sdk.Response{
			Results: []sdk.Result{{Item: "schema", Status: sdk.StatusInstalled, Data: s.schemaJSON}},
		}, nil
	}
	return sdk.Response{}, nil
}

type reversibleFake struct {
	calls    []string
	failUndo bool
	cancel   context.CancelFunc
	original error
}

func (f *reversibleFake) ExecuteStep(_ context.Context, s templates.PlannedStep) (map[string]any, error) {
	f.calls = append(f.calls, "execute:"+s.ID)
	if s.ID == "failure" {
		if f.cancel != nil {
			f.cancel()
		}
		return nil, f.original
	}
	return nil, nil
}
func (f *reversibleFake) PrepareCompensation(_ context.Context, s templates.PlannedStep) (templateexec.Compensation, error) {
	if s.ID == "manual" {
		return templateexec.Compensation{Kind: "manual", Manual: "Restore external service manually"}, nil
	}
	return templateexec.Compensation{Kind: "fake", Target: s.ID}, nil
}
func (f *reversibleFake) Compensate(ctx context.Context, c templateexec.Compensation) error {
	Expect(ctx.Err()).NotTo(HaveOccurred())
	f.calls = append(f.calls, "undo:"+c.Target)
	if f.failUndo {
		return fmt.Errorf("undo failed")
	}
	return nil
}

var _ = Describe("Lifecycle compensation", func() {
	var fake *reversibleFake
	var runtime *templateexec.ExecutionRuntime
	var plan templates.ExecutionPlan
	BeforeEach(func() {
		previous := viper.Get(state.DBPathConfigKey)
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		DeferCleanup(func() { viper.Set(state.DBPathConfigKey, previous) })
		fake = &reversibleFake{original: errors.New("original failure")}
		runtime = templateexec.NewExecutionRuntime(newMemoryStateStore(), nil)
		runtime.Executors[templates.StepTypeShell] = fake
		plan = templates.ExecutionPlan{ID: "rollback-run", TemplateID: "rollback-test", Action: templates.LifecycleInstall}
		for _, id := range []string{"first", "manual", "failure"} {
			plan.Steps = append(plan.Steps, templates.PlannedStep{ID: id, Type: templates.StepTypeShell, OnError: templates.ErrorPolicyRollback})
		}
	})
	It("compensates in reverse order, preserves errors and skips completed work on retry", func() {
		result, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(errors.Is(err, fake.original)).To(BeTrue())
		Expect(fake.calls).To(Equal([]string{"execute:first", "execute:manual", "execute:failure", "undo:failure", "undo:first"}))
		Expect(result.Rollback).To(HaveLen(3))
		Expect(result.Rollback[1].Status).To(Equal("manual"))
		_, err = runtime.Rollback(context.Background(), plan.ID, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.calls).To(HaveLen(5))
	})
	It("continues cleanup after rollback failures and retries failed compensation", func() {
		fake.failUndo = true
		result, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(errors.Is(err, fake.original)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("undo failed"))
		Expect(result.Rollback[2].Status).To(Equal("failed"))
		fake.failUndo = false
		_, err = runtime.Rollback(context.Background(), plan.ID, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.calls).To(HaveLen(7))
	})
	It("cleans up using a live context after cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fake.cancel = cancel
		_, err := runtime.Execute(ctx, plan, templateexec.ExecuteOptions{})
		Expect(errors.Is(err, fake.original)).To(BeTrue())
		Expect(fake.calls).To(ContainElement("undo:first"))
	})
	It("honors execution and explicit recovery dry-run", func() {
		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(fake.calls).To(BeEmpty())
		plan.Steps[2].OnError = templates.ErrorPolicyStop
		plan.Steps[0].OnError = templates.ErrorPolicyStop
		plan.Steps[1].OnError = templates.ErrorPolicyStop
		_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(HaveOccurred())
		outcomes, err := runtime.Rollback(context.Background(), plan.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(outcomes[0].Status).To(Equal("planned"))
		Expect(fake.calls).To(HaveLen(3))
	})
	It("restores private file backups and original permissions after mid-plan failure", func() {
		dir := GinkgoT().TempDir()
		target := filepath.Join(dir, "config")
		Expect(os.WriteFile(target, []byte("original"), 0o640)).To(Succeed())
		plan.Steps = []templates.PlannedStep{{ID: "file", Type: templates.StepTypeFile, Request: templates.ExecutionRequest{Command: "write", Metadata: map[string]any{"destination": target, "content": "changed"}}}, plan.Steps[2]}
		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(HaveOccurred())
		data, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("original"))
		info, err := os.Stat(target)
		Expect(err).NotTo(HaveOccurred())
		if goruntime.GOOS != "windows" {
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o640)))
		}
	})
	It("persists backups across reopening the state store and retries without rewriting completed recovery", func() {
		db := filepath.Join(GinkgoT().TempDir(), "state.db")
		store, err := state.OpenBoltStore(db, 0o600)
		Expect(err).NotTo(HaveOccurred())
		target := filepath.Join(GinkgoT().TempDir(), "config")
		Expect(os.WriteFile(target, []byte("before"), 0o600)).To(Succeed())
		plan.Steps = []templates.PlannedStep{{ID: "file", Type: templates.StepTypeFile, Request: templates.ExecutionRequest{Command: "write", Metadata: map[string]any{"destination": target, "content": "after"}}}}
		runtime = templateexec.NewExecutionRuntime(store, nil)
		_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(store.Close()).To(Succeed())
		store, err = state.OpenBoltStore(db, 0o600)
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runtime = templateexec.NewExecutionRuntime(store, nil)
		_, err = runtime.Rollback(context.Background(), plan.ID, false)
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("before"))
		Expect(os.WriteFile(target, []byte("later edit"), 0o600)).To(Succeed())
		_, err = runtime.Rollback(context.Background(), plan.ID, false)
		Expect(err).NotTo(HaveOccurred())
		data, err = os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("later edit"))
	})
	reversibleInfo := func(catalog *sdk.CatalogPolicy) sdk.PluginInfo {
		return sdk.PluginInfo{Name: "package-manager-other", Catalog: catalog, Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}, {Name: sdk.CommandUninstall}}}
	}
	It("checks and rolls back the same scope (#1619)", func() {
		policy := sdk.CatalogPolicy{Reversible: true}
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", CatalogKnown: true, Catalog: policy}))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"other": reversibleInfo(&policy)}))
		var scopes []string
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			scopes = append(scopes, req.Options.Scope)
			return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}}, nil
		}))
		recorder := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		step := templates.PlannedStep{App: &types.AppConfig{InstallScope: "user", InstallMethod: "other"}, Request: templates.ExecutionRequest{Plugin: "package-manager-other", Command: "install", Args: []string{"git"}}}
		comp, err := executor.PrepareCompensation(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.Compensate(context.Background(), comp)).To(Succeed())
		Expect(recorder.calls).To(HaveLen(1))
		Expect(append(scopes, recorder.calls[0].req.Options.Scope)).To(Equal([]string{"user", "user"}))
	})

	DescribeTable("uses the app scope unless a flag selects another copy (#1619)", func(command, flag, want string) {
		recorder := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		args := []string{"Git.Git"}
		if flag != "" {
			args = append(args, flag)
		}
		_, err := executor.ExecuteStep(context.Background(), templates.PlannedStep{
			App:     &types.AppConfig{InstallMethod: "winget", InstallScope: "system"},
			Request: templates.ExecutionRequest{Plugin: "package-manager-winget", Command: command, Args: args},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.calls).To(HaveLen(1))
		Expect(recorder.calls[0].req.Options.Scope).To(Equal(want))
	},
		Entry("is-installed", "is-installed", "", "system"),
		Entry("uninstall", "uninstall", "", "system"),
		Entry("upgrade", "upgrade", "", "system"),
		Entry("explicit scope", "uninstall", "--scope=user", "user"),
		Entry("bare user flag", "is-installed", "--user", "user"),
	)

	DescribeTable("requires an explicit provider result before authorizing removal", func(status sdk.ResultStatus, data, kind string) {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", CatalogKnown: true, Catalog: sdk.CatalogPolicy{Reversible: true}}))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"other": reversibleInfo(&sdk.CatalogPolicy{Reversible: true})}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			Expect(provider).To(Equal("other"))
			Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
			return sdk.Response{Results: []sdk.Result{{Item: "git", Status: status, Data: []byte(data)}}}, nil
		}))
		comp, err := (templateexec.PluginStepExecutor{}).PrepareCompensation(context.Background(), templates.PlannedStep{ID: "package", Request: templates.ExecutionRequest{Plugin: "package-manager-other", Command: "install", Args: []string{"git"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal(kind))
	},
		Entry("installed", sdk.StatusInstalled, "", "noop"),
		Entry("absent", sdk.StatusNotInstalled, "", "package-remove"),
		Entry("residual state", sdk.StatusNotInstalled, `{"residual":true}`, "manual"),
		Entry("query fails", sdk.StatusFailed, "", "manual"),
		Entry("ambiguous", sdk.StatusPlanned, "", "manual"),
	)

	It("keeps manual recovery when only the registry declares the provider reversible (#1032)", func() {
		// An installed release older than the catalog declaration cannot
		// report residual package state, so its "not installed" is not proof.
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", CatalogKnown: true, Catalog: sdk.CatalogPolicy{Reversible: true}}))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"other": reversibleInfo(nil)}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}}, nil
		}))
		comp, err := (templateexec.PluginStepExecutor{}).PrepareCompensation(context.Background(), templates.PlannedStep{ID: "package", Request: templates.ExecutionRequest{Plugin: "package-manager-other", Command: "install", Args: []string{"git"}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))
	})

	It("removes only directories created by the step and preserves later user files", func() {
		dir := GinkgoT().TempDir()
		target := filepath.Join(dir, "new", "nested", "config")
		step := templates.PlannedStep{Request: templates.ExecutionRequest{Command: "write", Metadata: map[string]any{"destination": target, "content": "created"}}}
		executor := templateexec.FileStepExecutor{}
		comp, err := executor.PrepareCompensation(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())
		_, err = executor.ExecuteStep(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.Compensate(context.Background(), comp)).To(Succeed())
		_, err = os.Stat(filepath.Join(dir, "new"))
		Expect(os.IsNotExist(err)).To(BeTrue())
		_, err = executor.ExecuteStep(context.Background(), step)
		Expect(err).NotTo(HaveOccurred())
		userFile := filepath.Join(dir, "new", "user-file")
		Expect(os.WriteFile(userFile, []byte("keep"), 0o600)).To(Succeed())
		Expect(executor.Compensate(context.Background(), comp)).NotTo(Succeed())
		data, err := os.ReadFile(userFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("keep"))
	})

	It("forwards catalog apt provider section (sources and debconf) with app name as id on install and uninstall", func() {
		recorder := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		app := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "Visual Studio Code"},
			InstallMethod: "apt",
			Packages:      []string{"code"},
			ProviderConfig: map[string]any{
				"packages": []string{"code"},
				"sources": []map[string]any{{
					"name":            "vscode",
					"uri":             "https://packages.microsoft.com/repos/code",
					"suites":          []string{"stable"},
					"components":      []string{"main"},
					"key_url":         "https://packages.microsoft.com/keys/microsoft.asc",
					"key_fingerprint": "BC528686B50D79E339D3721CEB3E94ADBE1229CF",
				}},
				"debconf": []string{"code code/add-microsoft-repo boolean false"},
			},
		}

		installStep := templates.PlannedStep{
			ID:      "app-vscode",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"code"}},
			App:     app,
		}
		_, err := executor.ExecuteStep(context.Background(), installStep)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.calls).To(HaveLen(1))
		Expect(recorder.calls[0].req.Items).To(HaveLen(1))
		Expect(string(recorder.calls[0].req.Items[0])).To(ContainSubstring(`"id":"Visual Studio Code"`))
		Expect(string(recorder.calls[0].req.Items[0])).To(ContainSubstring(`"https://packages.microsoft.com/repos/code"`))
		Expect(string(recorder.calls[0].req.Items[0])).To(ContainSubstring(`"code code/add-microsoft-repo boolean false"`))

		uninstallStep := templates.PlannedStep{
			ID:      "app-vscode-remove",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "uninstall", Args: []string{"code"}},
			App:     app,
		}
		_, err = executor.ExecuteStep(context.Background(), uninstallStep)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.calls).To(HaveLen(2))
		Expect(string(recorder.calls[1].req.Items[0])).To(ContainSubstring(`"id":"Visual Studio Code"`))
		Expect(string(recorder.calls[1].req.Items[0])).To(ContainSubstring(`"vscode"`))

		repo := mocks.NewMockRepository()
		const marker = "installed-app-config:visual studio code"
		Expect(repo.AddApp(app.Name)).To(Succeed())
		Expect(repo.Set(marker, "earlier.yaml")).To(Succeed())
		executor.Repository = repo
		// Compensation also uses the app name as item id when removing.
		Expect(executor.Compensate(context.Background(), templateexec.Compensation{
			Kind:    "package-remove",
			AppName: "Visual Studio Code",
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "uninstall", Args: []string{"code"}},
		})).To(Succeed())
		Expect(repo.Get(marker)).To(BeEmpty())
		Expect(repo.ListApps()).To(BeEmpty())
		Expect(recorder.calls).To(HaveLen(3))
		Expect(string(recorder.calls[2].req.Items[0])).To(ContainSubstring(`"id":"Visual Studio Code"`))
		// It removes exactly the probed package and nothing else from the app.
		Expect(string(recorder.calls[2].req.Items[0])).To(ContainSubstring(`"packages":["code"]`))
		Expect(string(recorder.calls[2].req.Items[0])).NotTo(ContainSubstring(`vscode`))
	})

	It("forwards catalog tapped cask provider section (cask and tap) across lifecycle commands", func() {
		recorder := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		orca := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "Orca"},
			InstallMethod: "brew",
			Packages:      []string{"stablyai/orca/orca"},
			ProviderConfig: map[string]any{
				"packages": []string{"stablyai/orca/orca"},
				"cask":     true,
				"tap":      map[string]any{"name": "stablyai/orca"},
			},
		}

		commands := []string{"install", "ensure-installed", "is-installed", "upgrade", "uninstall"}
		for i, cmd := range commands {
			step := templates.PlannedStep{
				ID:      "app-orca-" + cmd,
				Type:    templates.StepTypeApp,
				Request: templates.ExecutionRequest{Plugin: "package-manager-brew", Command: cmd, Args: []string{"stablyai/orca/orca"}},
				App:     orca,
			}
			_, err := executor.ExecuteStep(context.Background(), step)
			Expect(err).NotTo(HaveOccurred(), "command %s", cmd)
			Expect(recorder.calls).To(HaveLen(i + 1))
			Expect(recorder.calls[i].req.Items).To(HaveLen(1))
			raw := string(recorder.calls[i].req.Items[0])
			Expect(raw).To(ContainSubstring(`"id":"Orca"`), "command %s", cmd)
			Expect(raw).To(ContainSubstring(`"cask":true`), "command %s", cmd)
			Expect(raw).To(ContainSubstring(`"stablyai/orca"`), "command %s", cmd)
			Expect(raw).To(ContainSubstring(`"stablyai/orca/orca"`), "command %s", cmd)
		}

		// Positional overrides are rejected before dispatch.
		badStep := templates.PlannedStep{
			ID:      "app-orca-bad",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-brew", Command: "install", Args: []string{"other-cask"}},
			App:     orca,
		}
		_, err := executor.ExecuteStep(context.Background(), badStep)
		Expect(err).To(MatchError("step app-orca-bad: args cannot override the packages of catalog app Orca"))
		Expect(recorder.calls).To(HaveLen(len(commands)))

		// PrepareCompensation marks tapped cask steps manual.
		comp, err := executor.PrepareCompensation(context.Background(), templates.PlannedStep{
			ID:      "app-orca-install",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-brew", Command: "install", Args: []string{"stablyai/orca/orca"}},
			App:     orca,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))
	})

	It("rejects packages-only catalog overrides in both planning and execution when the plugin advertises item", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "custompkg", CatalogKnown: true}))
		recorder := &schemaAdvertisingPluginExecutor{installed: map[string]sdk.PluginMetadata{
			"package-manager-custompkg": {PluginInfo: sdk.PluginInfo{Schemas: []string{"item"}}},
		}}
		app := &types.AppConfig{
			BaseConfig: types.BaseConfig{Name: "Custom Tool"}, InstallMethod: "custompkg",
			Packages: []string{"tool"}, ProviderConfig: map[string]any{"packages": []string{"tool"}},
		}
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "override.yaml")
		Expect(os.WriteFile(path, []byte(`schema_version: devex.template/v1
id: override
name: Override
version: 1.0.0
lifecycle:
  install:
    - id: install-tool
      app:
        ref: tool
        args: [other]
`), 0o600)).To(Succeed())
		ctx := context.Background()
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		planner := templates.TemplatePlanner{
			Manager:       templates.NewTemplateManager(dir),
			AppResolver:   templates.NewAppResolver(func(string) (*types.AppConfig, error) { return app, nil }),
			HasItemSchema: executor.HasItemSchema,
		}
		_, execErr := executor.ExecuteStep(ctx, templates.PlannedStep{
			ID: "install-tool", Type: templates.StepTypeApp, App: app,
			Request: templates.ExecutionRequest{Plugin: "package-manager-custompkg", Command: "install", Args: []string{"other"}},
		})
		Expect(execErr).To(MatchError("step install-tool: args cannot override the packages of catalog app Custom Tool"))
		Expect(recorder.calls).To(BeEmpty())
		_, err := planner.Plan(ctx, path, templates.PlanOptions{})
		Expect(err).To(MatchError(ContainSubstring(execErr.Error())))

		// The same packages-only step permits positional arguments without an item schema.
		clear(recorder.installed)
		plan, err := planner.Plan(ctx, path, templates.PlanOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"other"}))
	})

	It("dispatches structured items for any provider advertising an item schema without provider-name literals", func() {
		schemaRecorder := &schemaAdvertisingPluginExecutor{
			installed: map[string]sdk.PluginMetadata{
				"package-manager-custompkg": {
					PluginInfo: sdk.PluginInfo{
						Name:    "package-manager-custompkg",
						Version: "1.0.0",
						Schemas: []string{"item"},
					},
					Path: "/fake/devex-plugin-package-manager-custompkg",
				},
			},
			schemaJSON: json.RawMessage(`{"type":"object","properties":{"item":{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string"},"packages":{"type":"array","items":{"type":"string"}}}}}}`),
		}
		schemaRecorder.store = pluginschema.NewStore(GinkgoT().TempDir(), schemaRecorder)
		executor := templateexec.PluginStepExecutor{PluginExecutor: schemaRecorder}
		app := &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "Custom Tool"},
			InstallMethod:  "custompkg",
			Packages:       []string{"custom-tool"},
			ProviderConfig: map[string]any{"packages": []string{"custom-tool"}},
		}
		_, err := executor.ExecuteStep(context.Background(), templates.PlannedStep{
			ID:      "app-custom",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-custompkg", Command: "install", Args: []string{"custom-tool"}},
			App:     app,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(schemaRecorder.calls).To(HaveLen(1))
		Expect(string(schemaRecorder.calls[0].req.Items[0])).To(ContainSubstring(`"id":"Custom Tool"`))
	})

	It("marks compensation manual when provider section has sources or debconf, or plugin settings carry sources", func() {
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			Fail("must not probe a step with side effects")
			return sdk.Response{}, nil
		}))

		baseStep := templates.PlannedStep{
			ID:      "app-step",
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"code"}},
		}

		withSources := baseStep
		withSources.App = &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "Visual Studio Code"},
			ProviderConfig: map[string]any{"packages": []string{"code"}, "sources": []map[string]any{{"name": "vscode"}}},
		}
		comp, err := (templateexec.PluginStepExecutor{}).PrepareCompensation(context.Background(), withSources)
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))

		withDebconf := baseStep
		withDebconf.App = &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "Visual Studio Code"},
			ProviderConfig: map[string]any{"packages": []string{"code"}, "debconf": []string{"code code/add-microsoft-repo boolean false"}},
		}
		comp, err = (templateexec.PluginStepExecutor{}).PrepareCompensation(context.Background(), withDebconf)
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))

		withPluginSources := templateexec.PluginStepExecutor{
			PluginSettings: map[string]map[string]any{
				"package-manager-apt": {
					"sources": []map[string]any{{"name": "corp"}},
				},
			},
		}
		comp, err = withPluginSources.PrepareCompensation(context.Background(), baseStep)
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))
	})

	It("returns manual rather than noop when package is already installed but step has provider sources or debconf", func() {
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			Fail("must not probe a step with side effects")
			return sdk.Response{}, nil
		}))

		baseStep := templates.PlannedStep{
			ID:      "app-step",
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"code"}},
		}

		withSources := baseStep
		withSources.App = &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "Visual Studio Code"},
			ProviderConfig: map[string]any{"packages": []string{"code"}, "sources": []map[string]any{{"name": "vscode"}}},
		}
		comp, err := (templateexec.PluginStepExecutor{}).PrepareCompensation(context.Background(), withSources)
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))

		withDebconf := baseStep
		withDebconf.App = &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "Visual Studio Code"},
			ProviderConfig: map[string]any{"packages": []string{"code"}, "debconf": []string{"code code/add-microsoft-repo boolean false"}},
		}
		comp, err = (templateexec.PluginStepExecutor{}).PrepareCompensation(context.Background(), withDebconf)
		Expect(err).NotTo(HaveOccurred())
		Expect(comp.Kind).To(Equal("manual"))
	})

	It("rejects explicit positional args that override packages on a structured catalog apt step", func() {
		recorder := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		app := &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "GitHub CLI"},
			InstallMethod:  "apt",
			Packages:       []string{"gh"},
			ProviderConfig: map[string]any{"packages": []string{"gh"}},
		}
		step := templates.PlannedStep{
			ID:      "install-gh",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"other-pkg"}},
			App:     app,
		}
		_, err := executor.ExecuteStep(context.Background(), step)
		Expect(err).To(MatchError("step install-gh: args cannot override the packages of catalog app GitHub CLI"))
		Expect(recorder.calls).To(BeEmpty())

		// Flags-only args are permitted and forwarded without overriding catalog packages.
		stepFlags := step
		stepFlags.Request.Args = []string{"--yes"}
		_, err = executor.ExecuteStep(context.Background(), stepFlags)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.calls).To(HaveLen(1))
		Expect(string(recorder.calls[0].req.Settings)).To(ContainSubstring(`"yes":true`))
	})

	It("enforces organization policy on catalog-backed app steps before hooks or plugin dispatch", func() {
		teamDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte("version: '1'\nsources:\n  deny:\n    - https://evil.example\n"), 0o600)).To(Succeed())
		security.ResetOrgPolicyCache()
		DeferCleanup(security.ResetOrgPolicyCache)

		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})

		marker := filepath.Join(GinkgoT().TempDir(), "hook-ran")
		recorder := &recordingPluginExecutor{}
		executor := templateexec.PluginStepExecutor{PluginExecutor: recorder}
		app := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "EvilTool"},
			InstallMethod: "apt",
			Packages:      []string{"evil"},
			PreInstall:    []types.InstallCommand{{Shell: "touch " + marker}},
			ProviderConfig: map[string]any{
				"packages": []string{"evil"},
				"sources": []map[string]any{{
					"name":    "evil",
					"uri":     "HTTPS://evil.example/apt",
					"key_url": "https://evil.example/key.gpg",
				}},
			},
		}
		step := templates.PlannedStep{
			ID:      "app-evil",
			Type:    templates.StepTypeApp,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install", Args: []string{"evil"}},
			App:     app,
		}

		// Both direct ExecuteStep and ExecutionRuntime.Execute refuse the step before hooks or plugin calls.
		_, err := executor.ExecuteStep(context.Background(), step)
		Expect(err).To(MatchError(ContainSubstring("sources.deny")))
		Expect(recorder.calls).To(BeEmpty())
		Expect(marker).NotTo(BeAnExistingFile())

		rt := templateexec.NewExecutionRuntime(newMemoryStateStore(), recorder)
		_, rtErr := rt.Execute(context.Background(), templates.ExecutionPlan{
			ID:         "run-policy",
			TemplateID: "tpl-policy",
			Action:     templates.LifecycleInstall,
			Steps:      []templates.PlannedStep{step},
		}, templateexec.ExecuteOptions{})
		Expect(rtErr).To(MatchError(ContainSubstring("sources.deny")))
		Expect(recorder.calls).To(BeEmpty())
		Expect(marker).NotTo(BeAnExistingFile())
	})
})
