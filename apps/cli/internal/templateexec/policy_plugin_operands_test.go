package templateexec_test

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Template policy check for plugin step operands (#1254)", func() {
	planWith := func(action templates.LifecycleAction, operand string) templates.ExecutionPlan {
		return templates.ExecutionPlan{
			ID: "plan-operands", TemplateID: "policy-test", Action: action,
			Steps: []templates.PlannedStep{{
				ID: "a", Type: templates.StepTypePlugin,
				Request: templates.ExecutionRequest{Plugin: "package-manager-deb", Command: "install", Args: []string{operand}},
			}},
		}
	}

	BeforeEach(func() {
		// The deb plugin marks its packages as sources, since they can be URLs.
		policytest.Use(policytest.Schemas{"package-manager-deb": &pluginschema.Doc{
			Item: policytest.Object(map[string]any{"packages": policytest.List(policytest.Source("url"))}),
		}})
		writeTestOrgPolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
	})

	DescribeTable("refuses a denied source before any step runs", func(action templates.LifecycleAction, dryRun bool) {
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(),
			planWith(action, "https://denied.example/x.deb"), templateexec.ExecuteOptions{DryRun: dryRun})
		Expect(err).To(MatchError(And(ContainSubstring("https://denied.example/x.deb"), ContainSubstring("sources.deny"))))
		Expect(exec.calls).To(BeEmpty())
	},
		Entry("install dry run", templates.LifecycleInstall, true),
		Entry("install", templates.LifecycleInstall, false),
		Entry("maintain", templates.LifecycleMaintain, false),
	)

	DescribeTable("refuses a denied source in a status or remove plan", func(action templates.LifecycleAction) {
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(),
			planWith(action, "https://denied.example/x.deb"), templateexec.ExecuteOptions{})
		Expect(err).To(MatchError(ContainSubstring("sources.deny")))
		Expect(exec.calls).To(BeEmpty())

		// What the policy denies can still be looked up and removed.
		plan := planWith(action, "https://denied.example/x.deb")
		plan.Steps[0].Request.Command = "uninstall"
		_, err = templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(exec.calls).To(HaveLen(1))
	},
		Entry("status", templates.LifecycleStatus),
		Entry("remove", templates.LifecycleRemove),
	)

	DescribeTable("checks the arguments an app step sends in place of the catalog's", func(dryRun bool) {
		plan := planWith(templates.LifecycleMaintain, "https://denied.example/x.deb")
		step := &plan.Steps[0]
		step.Type = templates.StepTypeApp
		step.App = &types.AppConfig{
			InstallMethod: "deb", InstallCommand: "tool", ProviderConfig: map[string]any{"packages": []string{"tool"}},
		}
		step.App.Name = "tool"
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: dryRun})
		Expect(err).To(MatchError(And(ContainSubstring("https://denied.example/x.deb"), ContainSubstring("sources.deny"))))
		Expect(exec.calls).To(BeEmpty())
	},
		Entry("dry run", true),
		Entry("run", false),
	)

	It("checks an operand by what the step's command does with it (#1256)", func() {
		item := policytest.Object(map[string]any{"packages": policytest.List(map[string]any{"type": "string"})})
		item["x-devex-operand-sources"] = map[string]any{"pull": "image"}
		policytest.Use(policytest.Schemas{"package-manager-docker": &pluginschema.Doc{Item: item}})
		writeTestOrgPolicy("version: '1'\nsources:\n  allow: ['docker.io/']\n")
		run := func(command, operand string) (*recordingPluginExecutor, error) {
			plan := planWith(templates.LifecycleInstall, operand)
			plan.Steps[0].Request.Plugin, plan.Steps[0].Request.Command = "package-manager-docker", command
			exec := &recordingPluginExecutor{}
			_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
			return exec, err
		}
		exec, err := run("pull", "evil.example/img:1")
		Expect(err).To(MatchError(And(ContainSubstring("evil.example/img:1"), ContainSubstring("sources.allow"))))
		Expect(exec.calls).To(BeEmpty())
		exec, err = run("restart", "postgres16")
		Expect(err).NotTo(HaveOccurred())
		Expect(exec.calls).To(HaveLen(1))
	})

	DescribeTable("refuses a step whose request has no denied URL to show", func(plugin, command string, args []string, rules string, allowed bool) {
		mise := policytest.Object(map[string]any{"id": map[string]any{"type": "string"}})
		mise["x-devex-operand-sources"] = map[string]any{"install": "tool"}
		flatpak := policytest.Object(nil)
		flatpak["x-devex-operand-sources"] = map[string]any{"remote-add": "url"}
		flatpak["x-devex-command-sources"] = map[string]any{"add-flathub": []any{"https://dl.flathub.org/repo/flathub.flatpakrepo"}}
		policytest.Use(policytest.Schemas{"package-manager-mise": &pluginschema.Doc{Item: mise}, "package-manager-flatpak": &pluginschema.Doc{Item: flatpak}})
		writeTestOrgPolicy("version: '1'\nsources:\n  " + rules + "\n")
		plan := planWith(templates.LifecycleInstall, "")
		plan.Steps[0].Request = templates.ExecutionRequest{Plugin: plugin, Command: command, Args: args}
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		_, stepErr := templateexec.PluginStepExecutor{PluginExecutor: &recordingPluginExecutor{}}.ExecuteStep(context.Background(), plan.Steps[0])
		if allowed {
			Expect(err).NotTo(HaveOccurred())
			Expect(stepErr).NotTo(HaveOccurred())
			Expect(exec.calls).To(HaveLen(1))
			return
		}
		Expect(err).To(MatchError(ContainSubstring("sources.")))
		Expect(stepErr).To(MatchError(ContainSubstring("sources.")))
		Expect(exec.calls).To(BeEmpty())
	},
		Entry("denied mise repository (#1470)", "package-manager-mise", "install", []string{"github:evil/x"}, "deny: ['github:evil/']", false),
		Entry("mise repository outside the allow list", "package-manager-mise", "install", []string{"github:evil/x"}, "allow: ['github:corp/']", false),
		Entry("allowed mise repository", "package-manager-mise", "install", []string{"github:corp/x"}, "allow: ['github:corp/']", true),
		Entry("plain mise tool", "package-manager-mise", "install", []string{"node@24"}, "allow: ['github:corp/']", true),
		Entry("denied Flathub (#1471)", "package-manager-flatpak", "add-flathub", nil, "deny: ['https://dl.flathub.org/']", false),
		Entry("Flathub outside the allow list", "package-manager-flatpak", "add-flathub", nil, "allow: ['https://ok.example/']", false),
		Entry("allowed Flathub", "package-manager-flatpak", "add-flathub", nil, "allow: ['https://dl.flathub.org/']", true),
	)

	It("checks what only the first step's plugin can say it downloads (#1540)", func() {
		var asked []sdk.PluginRunOptions
		policytest.Use(policytest.Describer{
			Schemas: policytest.Schemas{"package-manager-mise": policytest.Described("install")},
			Downloads: func(_ string, req sdk.Request, opts sdk.PluginRunOptions) []sdk.PlannedDownload {
				asked = append(asked, opts)
				if strings.Contains(string(req.Items[0]), "present") {
					return nil
				}
				return []sdk.PlannedDownload{{URL: "https://denied.example/install.sh"}}
			},
		})
		run := func(plan templates.ExecutionPlan) (*recordingPluginExecutor, error) {
			exec := &recordingPluginExecutor{}
			_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
			return exec, err
		}
		plan := planWith(templates.LifecycleInstall, "node")
		plan.Steps[0].Request.Plugin = "package-manager-mise"
		plan.Steps[0].Request.WorkingDir = "app"
		plan.Steps[0].Request.Env = map[string]string{"B": "2", "A": "1"}
		exec, err := run(plan)
		Expect(err).To(MatchError(And(ContainSubstring("https://denied.example/install.sh"), ContainSubstring("sources.deny"))))
		Expect(exec.calls).To(BeEmpty())
		Expect(asked[0].Env).To(Equal([]string{"A=1", "B=2"}))
		Expect(asked[0].Dir).To(HaveSuffix("app"))

		// The first step can install what the second one would download.
		plan = planWith(templates.LifecycleInstall, "present")
		plan.Steps[0].Request.Plugin = "package-manager-mise"
		second := plan.Steps[0]
		second.ID, second.Request.Args = "b", []string{"node"}
		plan.Steps = append(plan.Steps, second)
		_, err = run(plan)
		Expect(err).NotTo(HaveOccurred())
	})

	DescribeTable("checks a catalog app step by its own command", func(dryRun bool) {
		item := policytest.Object(map[string]any{"packages": policytest.List(map[string]any{"type": "string"})})
		item["x-devex-operand-sources"] = map[string]any{"install": "url", "enable-copr": "repository"}
		policytest.Use(policytest.Schemas{"package-manager-dnf": &pluginschema.Doc{Item: item}})
		writeTestOrgPolicy("version: '1'\nsources:\n  deny: ['outside/']\n")
		plan := planWith(templates.LifecycleMaintain, "outside/widget")
		step := &plan.Steps[0]
		step.Type, step.CatalogArgs = templates.StepTypeApp, true
		step.Request.Plugin, step.Request.Command = "package-manager-dnf", "enable-copr"
		step.App = &types.AppConfig{InstallMethod: "dnf", ProviderConfig: map[string]any{"packages": []string{"outside/widget"}}}
		step.App.Name = "widget"
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: dryRun})
		Expect(err).To(MatchError(And(ContainSubstring("outside/widget"), ContainSubstring("sources.deny"))))
		Expect(exec.calls).To(BeEmpty())
	},
		Entry("dry run", true),
		Entry("run", false),
	)

	DescribeTable("exempts removals and checks the rest, whatever the plan's action", func(action templates.LifecycleAction) {
		policytest.Use(policytest.Schemas{"package-manager-thirdparty": &pluginschema.Doc{
			Item: policytest.Object(map[string]any{"packages": policytest.List(policytest.Source("url"))}),
		}, "package-manager-flatpak": &pluginschema.Doc{
			Settings: policytest.Object(map[string]any{"name": map[string]any{"type": "string"}, "url": policytest.Source("url")}),
		}})
		writeTestOrgPolicy("version: '1'\napplications:\n  deny: [PostgreSQL]\nsources:\n  deny: ['https://denied.example/']\n")
		run := func(step templates.PlannedStep) error {
			plan := planWith(action, "unused")
			step.ID = "a"
			plan.Steps = []templates.PlannedStep{step}
			_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
			return err
		}
		Expect(run(templates.PlannedStep{Type: templates.StepTypePlugin, Request: templates.ExecutionRequest{
			Plugin: "package-manager-thirdparty", Command: "status", Args: []string{"https://denied.example/api"},
		}})).To(MatchError(ContainSubstring("sources.deny")), "a status command can still name a source")
		Expect(run(templates.PlannedStep{Type: templates.StepTypePlugin, Request: templates.ExecutionRequest{
			Plugin: "package-manager-flatpak", Command: "remote-add", Args: []string{"--name=team", "--url=https://denied.example/team.flatpakrepo"},
		}})).To(MatchError(ContainSubstring("sources.deny")))

		app := &types.AppConfig{InstallMethod: "apt"}
		app.Name = "PostgreSQL"
		step := templates.PlannedStep{Type: templates.StepTypeApp, App: app, Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Command: "uninstall", Args: []string{"postgresql"}}}
		Expect(run(step)).To(Succeed())
		step.Request.Command = "install"
		Expect(run(step)).To(MatchError(ContainSubstring("applications.deny")))
	},
		Entry("install", templates.LifecycleInstall),
		Entry("maintain", templates.LifecycleMaintain),
		Entry("status", templates.LifecycleStatus),
		Entry("remove", templates.LifecycleRemove),
	)

	It("refuses a removal whose configured settings hold a denied source, as the run would", func() {
		policytest.Use(policytest.Schemas{"package-manager-flatpak": &pluginschema.Doc{
			Settings: policytest.Object(map[string]any{"url": policytest.Source("url")}),
		}})
		plan := planWith(templates.LifecycleRemove, "app.zen_browser.zen")
		plan.Steps[0].Request.Plugin, plan.Steps[0].Request.Command = "package-manager-flatpak", "uninstall"
		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{
			DryRun:         true,
			PluginSettings: map[string]map[string]any{"package-manager-flatpak": {"url": "https://denied.example/team.flatpakrepo"}},
		})
		Expect(err).To(MatchError(ContainSubstring("sources.deny")))
	})

	It("checks a plugin-method app whatever its command, because its hooks run", func() {
		writeTestOrgPolicy("version: '1'\nsecurity:\n  deny_commands: ['forbidden']\n")
		app := &types.AppConfig{InstallMethod: types.InstallMethodPlugin, InstallCommand: "package-manager-docker is-installed redis"}
		app.Name = "redis"
		app.PreInstall = []types.InstallCommand{{ShellInit: map[string]string{"bash": "forbidden"}}}
		plan := planWith(templates.LifecycleInstall, "redis")
		plan.Steps[0].Type, plan.Steps[0].App = templates.StepTypeApp, app
		plan.Steps[0].Request.Plugin, plan.Steps[0].Request.Command = "package-manager-docker", "is-installed"
		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(ContainSubstring("security.deny_commands")))
		_, err = templateexec.PluginStepExecutor{PluginExecutor: &recordingPluginExecutor{}}.ExecuteStep(context.Background(), plan.Steps[0])
		Expect(err).To(MatchError(ContainSubstring("security.deny_commands")))
	})

	It("checks a plugin step again when it runs", func() {
		exec := &recordingPluginExecutor{}
		step := planWith(templates.LifecycleInstall, "https://denied.example/x.deb").Steps[0]
		_, err := templateexec.PluginStepExecutor{PluginExecutor: exec}.ExecuteStep(context.Background(), step)
		Expect(err).To(MatchError(ContainSubstring("sources.deny")))
		Expect(exec.calls).To(BeEmpty())
	})

	It("redacts a sensitive answer in the denied source", func() {
		plan := planWith(templates.LifecycleInstall, "https://denied.example/S3cr3t/x.deb")
		plan.SensitiveValues = []string{"S3cr3t"}
		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(ContainSubstring("sources.deny"), Not(ContainSubstring("S3cr3t")))))
	})

	It("runs a step whose source is allowed", func() {
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(),
			planWith(templates.LifecycleInstall, "https://allowed.example/x.deb"), templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(exec.calls).To(HaveLen(1))
	})
})
