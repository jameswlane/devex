package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Setup reads its choices and their prerequisites from YAML (#763).
var _ = Describe("Config-driven setup (#763)", func() {
	ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}

	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	// shipped reads a catalog or language entry from apps/cli/config.
	shipped := func(path string) types.CrossPlatformApp {
		data, err := os.ReadFile(filepath.Join("..", "..", "..", "config", path))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		return app
	}
	shippedSettings := func() config.CrossPlatformSettings {
		return config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{
				shipped("applications/development/mise.yaml"),
				shipped("applications/development/docker.yaml"),
				shipped("applications/databases/postgresql.yaml"),
				shipped("applications/databases/mysql.yaml"),
				shipped("applications/databases/redis.yaml"),
				shipped("applications/databases/mongodb.yaml"),
			},
			ProgrammingLanguages: []types.CrossPlatformApp{
				shipped("environments/programming-languages/node.js.yaml"),
				shipped("environments/programming-languages/python.yaml"),
				shipped("environments/programming-languages/go.yaml"),
			},
		}
	}
	planNames := func(plan []planItem) []string {
		names := make([]string, 0, len(plan))
		for _, item := range plan {
			names = append(names, item.app.Name)
		}
		return names
	}
	// useFlow makes plain setup follow flow instead of the shipped setup.yaml.
	useFlow := func(flow string) {
		original := loadDefaultFlow
		DeferCleanup(func() { loadDefaultFlow = original })
		path := filepath.Join(GinkgoT().TempDir(), "setup.yaml")
		Expect(os.WriteFile(path, []byte(flow), 0o600)).To(Succeed())
		loaded, err := config.LoadSetupConfig(path)
		Expect(err).NotTo(HaveOccurred())
		loadDefaultFlow = func() (*types.SetupConfig, error) { return loaded, nil }
	}

	Context("with the shipped setup flow", func() {
		It("selects the languages and databases setup.yaml marks as defaults", func() {
			model, err := createAutomatedSetupModel(mocks.NewMockRepository(), shippedSettings())
			Expect(err).NotTo(HaveOccurred())
			Expect(model.getSelectedLanguages()).To(Equal([]string{"Node.js", "Python"}))
			Expect(model.getSelectedDatabases()).To(Equal([]string{"PostgreSQL"}))
		})

		It("plans each prerequisite the selections' YAML dependencies name, before them", func() {
			model, err := createAutomatedSetupModel(mocks.NewMockRepository(), shippedSettings())
			Expect(err).NotTo(HaveOccurred())
			model.system.detectedPlatform = ubuntu
			model.selections.skipDefaultApps = true

			plan := model.installPlan()
			Expect(planNames(plan)).To(Equal([]string{"mise", "Node.js", "Python", "Docker", "PostgreSQL"}))
			Expect(plan[0].group).To(Equal(planDependency))
			Expect(plan[0].reason).To(Equal("languages: Node.js, Python"))
			Expect(plan[3].group).To(Equal(planDependency))
			Expect(plan[3].reason).To(Equal("databases: PostgreSQL"))
			Expect(plan[1].app.SelectedOption().Config["tools"]).To(Equal([]any{map[string]any{"tool": "node", "version": "lts"}}))
			Expect(plan[1].app.SelectedOption().DependsOn).To(ContainElement("mise"))
		})

		It("offers the databases the flow lists and installs each one's catalog entry", func() {
			model := NewSetupModel(nil, shippedSettings(), ubuntu)
			Expect(model.system.databases).To(Equal([]string{"PostgreSQL", "MySQL", "Redis", "MongoDB"}))
			Expect(model.selections.selectedDBs).To(BeEmpty(), "the interactive flow starts with nothing selected")
			model.selections.selectedDBs[1] = true
			apps := model.getDatabaseApps()
			Expect(apps).To(HaveLen(1))
			Expect(apps[0].Name).To(Equal("MySQL"))
		})

		It("shows the catalog's setup hints for planned prerequisites", func() {
			model, err := createAutomatedSetupModel(mocks.NewMockRepository(), shippedSettings())
			Expect(err).NotTo(HaveOccurred())
			model.system.detectedPlatform = ubuntu
			model.selections.skipDefaultApps = true

			hints := model.renderSetupHints()
			Expect(hints).To(ContainSubstring("mise doctor"))
			Expect(hints).To(ContainSubstring("docker ps"))
		})

		It("shows a prerequisite that is already installed as already present", func() {
			original := installedAppsCheck
			DeferCleanup(func() { installedAppsCheck = original })
			installedAppsCheck = func(_ context.Context, apps []types.CrossPlatformApp) map[string]bool {
				return map[string]bool{"mise": true}
			}
			model, err := createAutomatedSetupModel(mocks.NewMockRepository(), shippedSettings())
			Expect(err).NotTo(HaveOccurred())
			model.system.detectedPlatform = ubuntu
			model.system.shells = []string{"bash"}
			model.selections.skipDefaultApps = true
			model.selections.selectedDBs = map[int]bool{}
			model.step = StepConfirmation
			model.refreshInstalledApps()

			Expect(model.renderInstallPlan()).To(MatchRegexp(`• mise \[[^\n]*\(for languages: Node\.js, Python\) — already installed, will skip`))
		})
	})

	Context("with a flow whose languages install without mise", func() {
		flow := `
metadata: {name: "Apt languages", version: "1.0.0"}
steps:
  - id: languages
    title: Languages
    type: question
    question:
      type: multiselect
      variable: selected_languages
      prompt: "Languages"
      options_source: {type: config, transform: get_language_names}
      default: ["Go"]
`
		aptSettings := func() config.CrossPlatformSettings {
			settings := shippedSettings()
			settings.ProgrammingLanguages = []types.CrossPlatformApp{{
				Name:     "Go",
				Category: "Programming Languages",
				Install:  []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"golang-go"}}}},
			}}
			return settings
		}

		It("never plans mise in the default setup", func() {
			useFlow(flow)
			model, err := createAutomatedSetupModel(mocks.NewMockRepository(), aptSettings())
			Expect(err).NotTo(HaveOccurred())
			model.system.detectedPlatform = ubuntu
			model.selections.skipDefaultApps = true

			Expect(model.getSelectedLanguages()).To(Equal([]string{"Go"}))
			Expect(model.getSelectedDatabases()).To(BeEmpty())
			Expect(planNames(model.installPlan())).To(Equal([]string{"Go"}))
			Expect(model.renderSetupHints()).NotTo(ContainSubstring("mise"))
		})

		It("never installs mise from a --config install_languages action", func() {
			executor := NewActionExecutor(nil, aptSettings(), ubuntu, mocks.NewMockRepository())
			var installed []string
			executor.installApps = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) error {
				for _, app := range apps {
					installed = append(installed, app.Name)
				}
				return nil
			}
			state := &types.SetupState{Answers: map[string]interface{}{"selected_languages": []interface{}{"Go"}}}
			action := &types.StepAction{Type: types.ActionTypeInstall, Params: map[string]interface{}{"install_languages": "{{.selected_languages}}"}}
			Expect(executor.Execute(context.Background(), action, state)).To(Succeed())
			Expect(installed).To(Equal([]string{"Go"}))
		})
	})

	It("installs the catalog entry an option's value names, not its label", func() {
		useFlow(`
metadata: {name: "Labels", version: "1.0.0"}
steps:
  - id: languages
    title: Languages
    type: question
    question:
      type: multiselect
      variable: selected_languages
      prompt: "Languages"
      options:
        - {label: "JavaScript runtime", value: "Node.js", default: true}
`)
		model, err := createAutomatedSetupModel(mocks.NewMockRepository(), shippedSettings())
		Expect(err).NotTo(HaveOccurred())
		model.system.detectedPlatform = ubuntu
		model.selections.skipDefaultApps = true
		Expect(planNames(model.installPlan())).To(Equal([]string{"mise", "Node.js"}))
	})

	It("offers nothing from a question whose step is hidden on this platform", func() {
		useFlow(`
metadata: {name: "macOS only", version: "1.0.0"}
steps:
  - id: languages
    title: Languages
    type: question
    show_if: {system: {os: darwin}}
    question:
      type: multiselect
      variable: selected_languages
      prompt: "Languages"
      options_source: {type: config, transform: get_language_names}
      default: ["Go"]
`)
		languages, _ := defaultFlowChoices(shippedSettings(), ubuntu)
		Expect(languages.labels).To(BeEmpty())
	})

	It("reads a variable's choices from the question visible on this platform", func() {
		useFlow(`
metadata: {name: "Per platform", version: "1.0.0"}
steps:
  - id: languages_macos
    title: Languages
    type: question
    show_if: {system: {os: darwin}}
    question:
      type: multiselect
      variable: selected_languages
      prompt: "Languages"
      options: [{label: "Python", value: "Python", default: true}]
  - id: languages_linux
    title: Languages
    type: question
    show_if: {system: {os: linux}}
    question:
      type: multiselect
      variable: selected_languages
      prompt: "Languages"
      options: [{label: "Go", value: "Go", default: true}]
`)
		languages, _ := defaultFlowChoices(shippedSettings(), ubuntu)
		Expect(languages.labels).To(Equal([]string{"Go"}))
		Expect(languages.defaults).To(HaveKey("Go"))
	})

	It("makes a selection that is already a default tool wait for its prerequisites", func() {
		settings := shippedSettings()
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
			Name: "GoDB", Category: "Databases", Default: true,
			DependsOn: []string{"Go"},
			Install:   []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"godb"}}}},
		})
		model := NewSetupModel(nil, settings, ubuntu)
		model.system.databases = []string{"GoDB"}
		model.selections.selectedDBs = map[int]bool{0: true}

		plan := model.installPlan()
		var godb []planItem
		for _, item := range plan {
			if item.app.Name == "GoDB" {
				godb = append(godb, item)
			}
		}
		Expect(godb).To(HaveLen(1))
		Expect(godb[0].app.SelectedOption().DependsOn).To(ContainElement("mise"))
		// Automated setup installs in plan order, so the prerequisite comes first.
		names := planNames(plan)
		Expect(names).To(ContainElements("mise", "GoDB"))
		Expect(slices.Index(names, "mise")).To(BeNumerically("<", slices.Index(names, "GoDB")))
	})

	It("installs a retained default tool before a selection that needs it", func() {
		settings := shippedSettings()
		settings.ApplicationOverrides = append(settings.ApplicationOverrides,
			types.CrossPlatformApp{Name: "DBClient", Category: "Databases", DependsOn: []string{"DBProvider"},
				Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"dbclient"}}}}},
			types.CrossPlatformApp{Name: "DBProvider", Category: "Databases", Default: true, DependsOn: []string{"mise"},
				Install: []types.InstallOption{{Provider: types.InstallMethodPlugin, Config: map[string]any{"options": map[string]any{"command": "package-manager-dbprovider ensure-installed"}}}}},
		)
		model := NewSetupModel(nil, settings, ubuntu)
		model.system.databases = []string{"DBClient", "DBProvider"}
		model.selections.selectedDBs = map[int]bool{0: true, 1: true}

		names := planNames(model.installPlan())
		Expect(names).To(ContainElements("mise", "DBProvider", "DBClient"))
		Expect(slices.Index(names, "mise")).To(BeNumerically("<", slices.Index(names, "DBProvider")))
		Expect(slices.Index(names, "DBProvider")).To(BeNumerically("<", slices.Index(names, "DBClient")))
	})

	It("stops setup on a setup flow that cannot be loaded", func() {
		original := loadDefaultFlow
		DeferCleanup(func() { loadDefaultFlow = original })
		loadDefaultFlow = func() (*types.SetupConfig, error) { return nil, errors.New("invalid setup flow setup.yaml") }
		Expect(ValidateSetupFlow()).To(MatchError(ContainSubstring("invalid setup flow")))
	})

	It("plans a database that is also a default tool once", func() {
		settings := shippedSettings()
		for i := range settings.ApplicationOverrides {
			if settings.ApplicationOverrides[i].Name == "PostgreSQL" {
				settings.ApplicationOverrides[i].Default = true
			}
		}
		model := NewSetupModel(nil, settings, ubuntu)
		model.selections.selectedDBs[0] = true
		names := planNames(model.installPlan())
		Expect(names).To(ContainElement("PostgreSQL"))
		count := 0
		for _, name := range names {
			if name == "PostgreSQL" {
				count++
			}
		}
		Expect(count).To(Equal(1))
	})

	It("installs a --config selection's prerequisites first, from the same YAML", func() {
		executor := NewActionExecutor(nil, shippedSettings(), ubuntu, mocks.NewMockRepository())
		var installed []string
		executor.installApps = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) error {
			for _, app := range apps {
				installed = append(installed, app.Name)
			}
			return nil
		}
		state := &types.SetupState{Answers: map[string]interface{}{"selected_languages": []interface{}{"Go"}, "selected_databases": []interface{}{"postgresql"}}}
		languages := &types.StepAction{Type: types.ActionTypeInstall, Params: map[string]interface{}{"install_languages": "{{.selected_languages}}"}}
		databases := &types.StepAction{Type: types.ActionTypeInstall, Params: map[string]interface{}{"install_databases": "{{.selected_databases}}"}}
		Expect(executor.Execute(context.Background(), languages, state)).To(Succeed())
		Expect(executor.Execute(context.Background(), databases, state)).To(Succeed())
		Expect(installed).To(Equal([]string{"mise", "Go", "Docker", "PostgreSQL"}))
	})

	It("reaches install_databases in the shipped setup.yaml flow and requests all four databases (#766)", func() {
		setupCfg, err := config.LoadSetupConfig(filepath.Join("..", "..", "..", "config", "setup.yaml"))
		Expect(err).NotTo(HaveOccurred())

		model := NewDynamicSetupModel(setupCfg, mocks.NewMockRepository(), shippedSettings(), ubuntu, nil)
		installed := make(map[string]types.CrossPlatformApp)
		model.actionExecutor.installApps = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) error {
			for _, app := range apps {
				installed[app.Name] = app
			}
			return nil
		}

		enter := tea.KeyMsg{Type: tea.KeyEnter}
		down := tea.KeyMsg{Type: tea.KeyDown}
		space := tea.KeyMsg{Type: tea.KeySpace}
		typeText := func(s string) {
			for _, r := range s {
				model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
			}
		}

		visited := []string{}
		reachedDatabases := false
		for i := 0; i < 30; i++ {
			step := model.executor.GetCurrentStep()
			if step == nil || model.quitting {
				break
			}
			visited = append(visited, step.ID)

			switch step.ID {
			case "databases":
				// PostgreSQL is selected by default; select MySQL, Redis, and MongoDB too.
				for range 3 {
					model.Update(down)
					model.Update(space)
				}
				model.Update(enter)
			case "git_config_name":
				typeText("Jane Doe")
				model.Update(enter)
			case "git_config_email":
				typeText("jane@example.com")
				model.Update(enter)
			default:
				if step.Type == types.StepTypeAction {
					model.Update(enter)
					execErr := model.actionExecutor.Execute(context.Background(), step.Action, model.executor.GetState())
					model.Update(ActionCompleteMsg{err: execErr})
					if step.ID == "install_databases" {
						reachedDatabases = true
					}
				} else {
					model.Update(enter)
				}
			}

			if reachedDatabases {
				break
			}
		}

		Expect(model.CompletionError()).NotTo(HaveOccurred())
		Expect(reachedDatabases).To(BeTrue(), "expected flow to reach install_databases; visited steps: %v", visited)
		Expect(visited).To(ContainElement("shell_selection"))
		Expect(visited).NotTo(ContainElement("install_desktop_apps"))

		for _, name := range []string{"PostgreSQL", "MySQL", "Redis", "MongoDB"} {
			app, ok := installed[name]
			Expect(ok).To(BeTrue(), "expected %s to be requested for installation", name)
			cmd := app.SelectedOption().InstallCommand()
			Expect(cmd).To(HavePrefix("docker run -d"), "unexpected install command for %s", name)
			Expect(cmd).To(ContainSubstring(" -p 127.0.0.1:"), "expected localhost port binding for %s", name)
		}
	})

	It("renders the shipped setup.yaml complete step with and without failures (#1261)", func() {
		setupCfg, err := config.LoadSetupConfig(filepath.Join("..", "..", "..", "config", "setup.yaml"))
		Expect(err).NotTo(HaveOccurred())

		completeIndex := -1
		installDBIndex := -1
		for i, step := range setupCfg.Steps {
			switch step.ID {
			case "complete":
				completeIndex = i
			case "install_databases":
				installDBIndex = i
			}
		}
		Expect(completeIndex).To(BeNumerically(">=", 0))
		Expect(installDBIndex).To(BeNumerically(">=", 0))

		// Without failures, the completion screen keeps its success text.
		okModel := NewDynamicSetupModel(setupCfg, mocks.NewMockRepository(), shippedSettings(), ubuntu, nil)
		okModel.executor.GetState().CurrentStep = completeIndex
		okView := okModel.View()
		Expect(okView).To(ContainSubstring("Congratulations! Your development environment is ready."))
		Expect(okView).To(ContainSubstring("All installations completed successfully."))
		Expect(okView).NotTo(ContainSubstring("Check the logs above"))
		Expect(okModel.CompletionError()).NotTo(HaveOccurred())
		Expect(okModel.HasErrors()).To(BeFalse())

		// With a continued action failure, the completion screen lists the failure
		// instead of claiming success or referring to logs above the alt screen.
		failModel := NewDynamicSetupModel(setupCfg, mocks.NewMockRepository(), shippedSettings(), ubuntu, nil)
		failModel.executor.GetState().CurrentStep = installDBIndex
		dbErr := errors.New("docker daemon unavailable")
		failModel.Update(ActionCompleteMsg{err: dbErr})

		Expect(failModel.quitting).To(BeFalse())
		Expect(failModel.executor.GetCurrentStep().ID).To(Equal("complete"))

		failView := failModel.View()
		Expect(failView).To(ContainSubstring("Installing Databases"))
		Expect(failView).To(ContainSubstring("docker daemon unavailable"))
		Expect(failView).NotTo(ContainSubstring("Congratulations! Your development environment is ready."))
		Expect(failView).NotTo(ContainSubstring("All installations completed successfully."))
		Expect(failView).NotTo(ContainSubstring("Check the logs above"))
		Expect(failModel.HasErrors()).To(BeTrue())
		Expect(errors.Is(failModel.CompletionError(), dbErr)).To(BeTrue())
	})
})
