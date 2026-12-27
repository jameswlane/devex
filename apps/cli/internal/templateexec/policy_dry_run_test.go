package templateexec_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type preparingPluginExecutor struct {
	recordingPluginExecutor
	prepared  []string
	onPrepare func(minVersion string)
}

func (e *preparingPluginExecutor) PreparePlugin(_ context.Context, pluginName, minVersion string) error {
	e.prepared = append(e.prepared, pluginName+"@"+minVersion)
	if e.onPrepare != nil {
		e.onPrepare(minVersion)
	}
	return nil
}

func writeTestOrgPolicy(contents string) {
	GinkgoHelper()
	teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR")
	Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
	Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
}

// policyChangingExecutor changes the policy when a step runs.
type policyChangingExecutor struct {
	recordingPluginExecutor
	change func()
}

func (e *policyChangingExecutor) RunPlugin(ctx context.Context, name string, req sdk.Request, opts templateexec.PluginExecOptions) (sdk.Response, error) {
	e.change()
	return e.recordingPluginExecutor.RunPlugin(ctx, name, req, opts)
}

var _ = Describe("Template dry-run organization policy", func() {
	writePolicy := writeTestOrgPolicy

	makePlan := func(action templates.LifecycleAction) templates.ExecutionPlan {
		return templates.ExecutionPlan{
			ID:         "plan-" + string(action),
			TemplateID: "policy-test",
			Action:     action,
			Steps: []templates.PlannedStep{
				{
					ID:   "step-a",
					Type: templates.StepTypeApp,
					App: &types.AppConfig{
						BaseConfig:    types.BaseConfig{Name: "denied-one"},
						InstallMethod: "apt",
					},
				},
				{
					ID:   "step-b",
					Type: templates.StepTypeApp,
					App: &types.AppConfig{
						BaseConfig:    types.BaseConfig{Name: "denied-two"},
						InstallMethod: "apt",
					},
				},
			},
		}
	}

	It("fails dry-run Execute and lists every denied app step", func() {
		writePolicy("version: '1'\napplications:\n  deny: [denied-one, denied-two]\n")
		runtime := templateexec.NewExecutionRuntime(nil, nil)

		_, err := runtime.Execute(context.Background(), makePlan(templates.LifecycleInstall), templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("organization policy denied installation:"))
		Expect(err.Error()).To(ContainSubstring(`"denied-one"`))
		Expect(err.Error()).To(ContainSubstring(`"denied-two"`))
	})

	It("redacts sensitive answers a denied app name contains", func() {
		writePolicy("version: '1'\napplications:\n  deny: ['denied-*']\n")
		plan := makePlan(templates.LifecycleInstall)
		plan.SensitiveValues = []string{"one"}

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(
			ContainSubstring(`"denied-[REDACTED]"`),
			Not(ContainSubstring("denied-one")),
			ContainSubstring(`"denied-two"`),
		)))
	})

	It("redacts sensitive answers that a denial would escape", func() {
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		writePolicy("version: '1'\napplications:\n  deny: ['denied-*']\nsources:\n  deny: ['https://']\n")
		const secret = `S3"cr\et`
		plan := makePlan(templates.LifecycleInstall)
		plan.SensitiveValues = []string{secret}
		plan.Steps[0].App.Name = "denied-" + secret
		plan.Steps[1].App.Name = "private-repo"
		plan.Steps[1].App.ProviderConfig = map[string]any{"sources": []any{map[string]any{
			"name": "private", "uri": "https://user:" + url.QueryEscape(secret) + "@denied.example/apt", "key_url": "https://user:" + secret + "@denied.example/key",
		}}}

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(
			ContainSubstring(`"denied-[REDACTED]" by applications.deny`),
			ContainSubstring(`"private-repo" by sources.deny`),
			Not(ContainSubstring("S3")),
		)))
	})

	It("redacts an app name holding an answer from an install method denial", func() {
		writePolicy("version: '1'\ninstall_methods:\n  deny: [apt]\n")
		const secret = `S3"cr\et`
		plan := makePlan(templates.LifecycleInstall)
		plan.SensitiveValues = []string{secret}
		plan.Steps[0].App.Name = "denied-" + secret

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(
			ContainSubstring(`"denied-[REDACTED]" by install_methods.deny`),
			ContainSubstring(`"denied-two" by install_methods.deny`),
			Not(ContainSubstring("S3")),
		)))
	})

	It("redacts answers when a running step is denied", func() {
		// The policy changes after the plan check, so the step's own check
		// denies it.
		writePolicy("version: '1'\n")
		plugins := &policyChangingExecutor{change: func() { writePolicy("version: '1'\ninstall_methods:\n  deny: [apt]\n") }}
		const secret = `S3"cr\et`
		plan := makePlan(templates.LifecycleStatus)
		plan.SensitiveValues = []string{secret}
		plan.Steps[0] = templates.PlannedStep{ID: "step-a", Type: templates.StepTypePlugin,
			Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "status"}}
		plan.Steps[1].App.Name = "denied-" + secret
		plan.Steps[1].DependsOn = []string{"step-a"}
		plan.Steps[1].Request = templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "install"}
		store := newMemoryStateStore()

		_, err := templateexec.NewExecutionRuntime(store, plugins).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		denied := And(ContainSubstring(`"denied-[REDACTED]" by install_methods.deny`), Not(ContainSubstring("S3")))
		Expect(err).To(MatchError(denied))
		Expect(store.runs[plan.ID].Error).To(denied)
		Expect(plugins.calls).To(HaveLen(1))
		Expect(store.operations).To(ContainElement(HaveField("Error", denied)))
		Expect(store.operations).To(HaveEach(HaveField("Error", Not(ContainSubstring("S3")))))
	})

	It("allows dry-run Execute under an approval-only policy", func() {
		_, public, err := security.GenerateApprovalKey()
		Expect(err).NotTo(HaveOccurred())
		writePolicy("version: '1'\napproval:\n  required: true\n  approvers:\n    - id: it\n      public_key: " + public + "\n")

		runtime := templateexec.NewExecutionRuntime(nil, nil)
		for _, action := range []templates.LifecycleAction{templates.LifecycleInstall, templates.LifecycleMaintain} {
			res, execErr := runtime.Execute(context.Background(), makePlan(action), templateexec.ExecuteOptions{DryRun: true})
			Expect(execErr).NotTo(HaveOccurred())
			Expect(res.DryRun).To(BeTrue())
			Expect(res.StepsPlanned).To(Equal(2))
		}
	})

	aptSettings := func(uri string) map[string]map[string]any {
		return map[string]map[string]any{
			"package-manager-apt": {
				"sources": []any{
					map[string]any{"name": "custom", "uri": uri},
				},
			},
		}
	}

	makeSettingsPlan := func(stepType templates.StepType) templates.ExecutionPlan {
		second := templates.PlannedStep{
			ID:   "step-second",
			Type: stepType,
			Request: templates.ExecutionRequest{
				Plugin:  "package-manager-apt",
				Command: "install",
				Args:    []string{"curl"},
			},
		}
		if stepType == templates.StepTypeApp {
			second.App = &types.AppConfig{
				BaseConfig:    types.BaseConfig{Name: "curl"},
				InstallMethod: "apt",
			}
		}
		return templates.ExecutionPlan{
			ID:         "plan-settings",
			TemplateID: "policy-settings-test",
			Action:     templates.LifecycleInstall,
			Steps: []templates.PlannedStep{
				{
					ID:   "step-first",
					Type: templates.StepTypePlugin,
					Request: templates.ExecutionRequest{
						Plugin:  "tool-setup",
						Command: "run",
					},
				},
				second,
			},
		}
	}

	DescribeTable("rejects a denied plugin settings source before any step runs",
		func(dryRun bool, stepType templates.StepType) {
			policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
			writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")

			exec := &recordingPluginExecutor{}
			runtime := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec)
			_, err := runtime.Execute(context.Background(), makeSettingsPlan(stepType), templateexec.ExecuteOptions{
				DryRun:         dryRun,
				PluginSettings: aptSettings("https://denied.example/apt"),
			})
			Expect(err).To(MatchError(And(
				ContainSubstring("organization policy denied installation:"),
				ContainSubstring("sources.deny"),
			)))
			Expect(exec.calls).To(BeEmpty())
		},
		Entry("dry-run app step", true, templates.StepTypeApp),
		Entry("real-run app step", false, templates.StepTypeApp),
		Entry("dry-run plugin step", true, templates.StepTypePlugin),
		Entry("real-run plugin step", false, templates.StepTypePlugin),
	)

	It("allows a template when plugin settings sources are allowed", func() {
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		writePolicy("version: '1'\nsources:\n  allow: ['https://allowed.example/']\n")

		res, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), makeSettingsPlan(templates.StepTypePlugin), templateexec.ExecuteOptions{
			DryRun:         true,
			PluginSettings: aptSettings("https://allowed.example/apt"),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.DryRun).To(BeTrue())
	})

	It("lists identical plugin settings violations only once across steps", func() {
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")

		plan := templates.ExecutionPlan{
			ID:         "plan-dedupe",
			TemplateID: "policy-dedupe",
			Action:     templates.LifecycleInstall,
			Steps: []templates.PlannedStep{
				{
					ID:   "step-1",
					Type: templates.StepTypePlugin,
					Request: templates.ExecutionRequest{
						Plugin:  "package-manager-apt",
						Command: "install",
						Args:    []string{"curl"},
					},
				},
				{
					ID:   "step-2",
					Type: templates.StepTypePlugin,
					Request: templates.ExecutionRequest{
						Plugin:  "package-manager-apt",
						Command: "install",
						Args:    []string{"git"},
					},
				},
			},
		}

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{
			DryRun:         true,
			PluginSettings: aptSettings("https://denied.example/apt"),
		})
		Expect(err).To(HaveOccurred())
		Expect(strings.Count(err.Error(), "sources.deny")).To(Equal(1))
	})

	It("checks a step's own flag settings against source policy", func() {
		policytest.Use(policytest.Schemas{
			"package-manager-npm": &pluginschema.Doc{
				Settings: policytest.Object(map[string]any{"registry": policytest.Source("url")}),
			},
		})
		writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")

		plan := templates.ExecutionPlan{
			ID:         "plan-flags",
			TemplateID: "policy-flags",
			Action:     templates.LifecycleInstall,
			Steps: []templates.PlannedStep{{
				ID:   "step-npm",
				Type: templates.StepTypePlugin,
				Request: templates.ExecutionRequest{
					Plugin:  "package-manager-npm",
					Command: "install",
					Args:    []string{"--registry=https://denied.example/npm", "typescript"},
				},
			}},
		}

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(ContainSubstring("sources.deny")))
	})

	It("does not print a sensitive answer inside a denied settings source", func() {
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		writePolicy("version: '1'\nsources:\n  deny: ['https://']\n")
		const secret = `S3"cr\et`
		plan := makeSettingsPlan(templates.StepTypePlugin)
		plan.SensitiveValues = []string{secret}

		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{
			DryRun:         true,
			PluginSettings: aptSettings("https://user:" + url.QueryEscape(secret) + "@denied.example/apt"),
		})
		Expect(err).To(MatchError(And(
			ContainSubstring(`"plugins.package-manager-apt" by sources.deny`),
			Not(ContainSubstring("S3")),
		)))
	})

	DescribeTable("checks settings against the plugin a real run will use, and never prepares one for a dry run",
		func(installed *pluginschema.Doc, uri, dryError, realError string) {
			schemas := policytest.Schemas{}
			if installed != nil {
				schemas["package-manager-apt"] = installed
			}
			policytest.Use(schemas)
			writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
			exec := &preparingPluginExecutor{onPrepare: func(string) { schemas["package-manager-apt"] = policytest.APTSources() }}
			runtime := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec)
			plan := makeSettingsPlan(templates.StepTypePlugin)
			plan.Steps[1].Request.MinPluginVersion = "2.0.0"
			expect := func(err error, want string) {
				GinkgoHelper()
				if want == "" {
					Expect(err).NotTo(HaveOccurred())
				} else {
					Expect(err).To(MatchError(ContainSubstring(want)))
				}
			}

			_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true, PluginSettings: aptSettings(uri)})
			expect(err, dryError)
			Expect(exec.prepared).To(BeEmpty())

			_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{PluginSettings: aptSettings(uri)})
			expect(err, realError)
			Expect(exec.prepared).To(Equal([]string{"tool-setup@", "package-manager-apt@2.0.0"}))
			Expect(exec.calls).To(HaveLen(map[bool]int{true: 2, false: 0}[realError == ""]))
		},
		Entry("missing plugin, allowed source", nil, "https://ok.example/apt", "is not installed", ""),
		Entry("missing plugin, denied source", nil, "https://denied.example/apt", "is not installed", "sources.deny"),
		Entry("outdated plugin that did not mark the source", &pluginschema.Doc{Item: policytest.Object(nil), Settings: policytest.Object(nil)}, "https://denied.example/apt", "", "sources.deny"),
	)

	DescribeTable("checks every step against the plugin version the last update leaves installed", func(deniedStep int, updateArgs ...string) {
		schemas := policytest.Schemas{"package-manager-npm": &pluginschema.Doc{Settings: policytest.Object(nil)}}
		policytest.Use(schemas)
		writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
		exec := &preparingPluginExecutor{onPrepare: func(minVersion string) {
			if minVersion != "" {
				schemas["package-manager-npm"] = &pluginschema.Doc{Settings: policytest.Object(map[string]any{"registry": policytest.Source("url")})}
			}
		}}
		plan := makeSettingsPlan(templates.StepTypePlugin)
		update := 1 - deniedStep
		plan.Steps[deniedStep].Request = templates.ExecutionRequest{Plugin: "package-manager-npm", Command: "install", Args: []string{"--registry=https://denied.example/npm", "a"}}
		plan.Steps[update].Request = templates.ExecutionRequest{Plugin: "package-manager-npm", Command: "install", Args: updateArgs, MinPluginVersion: "2.0.0"}

		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(MatchError(ContainSubstring("sources.deny")))
		Expect(exec.calls).To(BeEmpty())
	},
		Entry("updated by a later step", 0, "--registry=https://ok.example/npm", "b"),
		Entry("updated by an earlier step without settings", 1, "b"),
	)

	It("reads an app step's own sources with the schema of the plugin a real run installs", func() {
		schemas := policytest.Schemas{}
		policytest.Use(schemas)
		writePolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
		exec := &preparingPluginExecutor{onPrepare: func(string) { schemas["package-manager-apt"] = policytest.APTSources() }}
		plan := makeSettingsPlan(templates.StepTypeApp)
		plan.Steps[1].App.ProviderConfig = map[string]any{"packages": []any{"curl"}}

		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
	})
})

var _ = Describe("Template resume organization policy", func() {
	makeResumePlan := func(firstIdempotent bool) templates.ExecutionPlan {
		return templates.ExecutionPlan{
			ID:         "first",
			TemplateID: "resume-policy",
			Action:     templates.LifecycleInstall,
			Steps: []templates.PlannedStep{
				{
					ID:         "step-1",
					Type:       templates.StepTypeApp,
					Idempotent: firstIdempotent,
					App: &types.AppConfig{
						BaseConfig:    types.BaseConfig{Name: "curl"},
						InstallMethod: "apt",
					},
					Request: templates.ExecutionRequest{
						Plugin:           "package-manager-apt",
						Command:          "install",
						Args:             []string{"curl"},
						MinPluginVersion: "1.0.0",
					},
				},
				{
					ID:   "step-2",
					Type: templates.StepTypeApp,
					App: &types.AppConfig{
						BaseConfig:    types.BaseConfig{Name: "git"},
						InstallMethod: "apt",
					},
					Request: templates.ExecutionRequest{
						Plugin:  "tool-setup",
						Command: "run",
						Args:    []string{"ok"},
					},
				},
			},
		}
	}

	It("skips policy checks for a completed idempotent app step on resume", func() {
		store := newMemoryStateStore()
		exec := &recordingPluginExecutor{errs: map[string]error{"tool-setup": errors.New("step failed")}}
		runtime := templateexec.NewExecutionRuntime(store, exec)
		plan := makeResumePlan(true)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).To(MatchError("step failed"))

		writeTestOrgPolicy("version: '1'\napplications:\n  deny: [curl]\n")
		exec.calls = nil
		exec.errs = nil
		plan.ID = "resume"

		res, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{ResumeRunID: "first"})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.StepsExecuted).To(Equal(1))
		Expect(exec.calls).To(HaveLen(1))
		Expect(exec.calls[0].name).To(Equal("tool-setup"))
	})

	It("skips source policy checks and plugin preparation for a completed idempotent step on resume", func() {
		policytest.Use(policytest.Schemas{
			"package-manager-apt": policytest.APTSources(),
			"tool-setup":          &pluginschema.Doc{Item: policytest.Object(nil)},
		})
		store := newMemoryStateStore()
		exec := &preparingPluginExecutor{
			recordingPluginExecutor: recordingPluginExecutor{
				errs: map[string]error{"tool-setup": errors.New("step failed")},
			},
		}
		runtime := templateexec.NewExecutionRuntime(store, exec)
		plan := makeResumePlan(true)
		settings := map[string]map[string]any{
			"package-manager-apt": {
				"sources": []any{map[string]any{"name": "custom", "uri": "https://denied.example/apt"}},
			},
		}

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{PluginSettings: settings})
		Expect(err).To(MatchError("step failed"))

		writeTestOrgPolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
		exec.calls = nil
		exec.prepared = nil
		exec.errs = nil
		plan.ID = "resume"

		res, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{
			ResumeRunID:    "first",
			PluginSettings: settings,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.StepsExecuted).To(Equal(1))
		Expect(exec.prepared).To(Equal([]string{"tool-setup@"}))
		Expect(exec.calls).To(HaveLen(1))
		Expect(exec.calls[0].name).To(Equal("tool-setup"))
	})

	DescribeTable("still refuses resume before executing or recording a run when a denied step will run again",
		func(firstIdempotent bool, deniedApp string) {
			store := newMemoryStateStore()
			exec := &recordingPluginExecutor{errs: map[string]error{"tool-setup": errors.New("step failed")}}
			runtime := templateexec.NewExecutionRuntime(store, exec)
			plan := makeResumePlan(firstIdempotent)

			_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
			Expect(err).To(MatchError("step failed"))

			writeTestOrgPolicy("version: '1'\napplications:\n  deny: [" + deniedApp + "]\n")
			exec.calls = nil
			exec.errs = nil
			plan.ID = "resume"

			_, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{ResumeRunID: "first"})
			Expect(err).To(MatchError(And(
				ContainSubstring("organization policy denied installation:"),
				ContainSubstring(`"`+deniedApp+`"`),
			)))
			Expect(exec.calls).To(BeEmpty())
			_, getErr := store.GetRun(context.Background(), "resume")
			Expect(getErr).To(HaveOccurred())
		},
		Entry("completed non-idempotent step", false, "curl"),
		Entry("failed step", true, "git"),
	)
})
