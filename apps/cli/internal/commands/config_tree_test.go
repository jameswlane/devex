package commands

import (
	"context"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/recovery"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// addApplication plans and saves an application, as devex add does.
func addApplication(name string, settings config.CrossPlatformSettings) error {
	plan, err := planAddition(context.Background(), settings, name)
	if err != nil {
		return err
	}
	return saveAddition(settings, plan)
}

// applyImport plans and applies an import, as devex config import does.
func applyImport(settings config.CrossPlatformSettings, data map[string]interface{}, merge bool) error {
	plan, err := planConfigurationImport(context.Background(), settings, data, merge)
	if err != nil {
		return err
	}
	return applyImportPlan(context.Background(), plan, false)
}

var _ = Describe("Configuration tree operations", func() {
	var settings config.CrossPlatformSettings
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		settings = config.CrossPlatformSettings{HomeDir: home}
	})
	remove := func(settings config.CrossPlatformSettings, args ...string) error {
		cmd := NewRemoveCmdWithPluginProvider(mocks.NewMockRepository(), settings, nil)
		cmd.SetContext(context.Background())
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	It("loads init, dry-run remove, remove, and add without recreating legacy files", func() {
		init := NewInitCmd(mocks.NewMockRepository(), settings)
		init.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(init.Execute()).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		original := filepath.Join(settings.GetConfigDir(), "applications/development/git.yaml")
		before, err := os.ReadFile(original)
		Expect(err).NotTo(HaveOccurred())
		Expect(remove(loaded, "GIT", "--no-backup", "--dry-run")).To(Succeed())
		Expect(os.ReadFile(original)).To(Equal(before))
		_, err = planAddition(context.Background(), loaded, "git")
		Expect(err).To(MatchError(ContainSubstring("already in your configuration")))
		Expect(NewRemoveModel(loaded).list.Items()).To(ContainElement(WithTransform(func(item interface{}) string { return item.(RemoveAppItem).app.Name }, Equal("git"))))
		Expect(remove(loaded, "git", "--force", "--no-backup")).To(Succeed())
		Expect(original).NotTo(BeAnExistingFile())
		removed, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(removed.GetAllApps()).NotTo(ContainElement(HaveField("Name", "git")))
		Expect(addApplication("git", loaded)).To(Succeed())
		reloaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		var foundGit *types.CrossPlatformApp
		for i := range reloaded.GetAllApps() {
			a := reloaded.GetAllApps()[i]
			if a.Name == "git" {
				foundGit = &a
				break
			}
		}
		Expect(foundGit).NotTo(BeNil())
		linuxGit, ok := foundGit.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu"})
		Expect(ok).To(BeTrue())
		Expect(linuxGit.Packages()).To(Equal([]string{"git"}))
		Expect(filepath.Join(settings.GetConfigDir(), "applications.yaml")).NotTo(BeAnExistingFile())
	})
	It("previews a selection in the interactive remove list during a dry run", func() {
		path := filepath.Join(settings.GetConfigDir(), "applications", "development", "demo.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte("name: demo\ndescription: Demo\ncategory: development\n"), 0o600)).To(Succeed())
		model := NewRemoveModel(settings)
		model.dryRun = true
		updated, _ := model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		Expect(updated.(RemoveModel).choice).To(Equal("Would remove application 'demo'"))
		Expect(path).To(BeAnExistingFile())
	})
	It("preserves cross-platform definitions when adding an application", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{{
			Name: "portable", Category: "development",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"portable"}}},
				{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"portable"}}},
			},
		}}
		Expect(addApplication("portable", settings)).To(Succeed())
		apps, err := config.LoadApplicationConfigs(settings.GetConfigDir())
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(1))
		linuxOpt, ok := apps[0].SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux"})
		Expect(ok).To(BeTrue())
		Expect(linuxOpt.Provider).To(Equal("apt"))
		macOpt, ok := apps[0].SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin"})
		Expect(ok).To(BeTrue())
		Expect(macOpt.Provider).To(Equal("brew"))
	})
	DescribeTable("rejects add filename collisions without changing the existing application", func(existingName string) {
		path := filepath.Join(settings.GetConfigDir(), "applications/development/node-js.yaml")
		original := types.CrossPlatformApp{Name: existingName, Category: "development", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"original"}}}}}
		Expect(writeYAMLConfig(original, path, "# Preserve this definition\n")).To(Succeed())
		before, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		settings.ApplicationOverrides = []types.CrossPlatformApp{{Name: "node-js", Category: "development", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"replacement"}}}}}}

		Expect(addApplication("node-js", settings)).To(MatchError(And(ContainSubstring("already exists"), ContainSubstring(path), ContainSubstring("rename the existing file"))))
		Expect(os.ReadFile(path)).To(Equal(before))
		apps, err := config.LoadApplicationConfigs(settings.GetConfigDir())
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(ConsistOf(HaveField("Name", existingName)))
	}, Entry("simplified names collide", "Node.js"), Entry("filename differs from the application name", "unrelated"))

	It("retains both legacy applications when their simplified filenames collide and supports retry", func() {
		dir := settings.GetConfigDir()
		legacy := filepath.Join(dir, "applications.yaml")
		definitions := []types.CrossPlatformApp{
			{Name: "Node.js", Category: "development", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"node-original"}}}}},
			{Name: "node-js", Category: "development", Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"node-other"}}}}},
		}
		Expect(writeYAMLConfig(map[string]interface{}{"applications": definitions}, legacy, "")).To(Succeed())
		before, err := os.ReadFile(legacy)
		Expect(err).NotTo(HaveOccurred())

		Expect(migrateApplicationConfig(dir)).To(MatchError(And(ContainSubstring("legacy file retained"), ContainSubstring("already exists"))))
		Expect(os.ReadFile(legacy)).To(Equal(before))
		path := filepath.Join(dir, "applications/development/node-js.yaml")
		written, err := config.LoadApplicationConfigs(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(written).To(ConsistOf(HaveField("Name", "Node.js"), HaveField("Name", "node-js")))
		canonical, err := (config.FileApplicationLoader{}).LoadApplications([]string{dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(canonical).To(ConsistOf(HaveField("Name", "Node.js")))

		Expect(os.Rename(path, filepath.Join(filepath.Dir(path), "node-original.yaml"))).To(Succeed())
		Expect(migrateApplicationConfig(dir)).To(Succeed())
		Expect(legacy).NotTo(BeAnExistingFile())
		Expect(config.LoadApplicationConfigs(dir)).To(ConsistOf(HaveField("Name", "Node.js"), HaveField("Name", "node-js")))
	})

	It("retains legacy and existing files when migration collides with a differently named application", func() {
		dir := settings.GetConfigDir()
		legacy := filepath.Join(dir, "applications.yaml")
		Expect(writeYAMLConfig(map[string]interface{}{"applications": []types.CrossPlatformApp{{Name: "node-js", Category: "development"}}}, legacy, "")).To(Succeed())
		path := filepath.Join(dir, "applications/development/node-js.yaml")
		Expect(writeYAMLConfig(types.CrossPlatformApp{Name: "unrelated", Category: "development"}, path, "")).To(Succeed())
		before, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())

		Expect(migrateApplicationConfig(dir)).To(MatchError(ContainSubstring("already exists")))
		Expect(legacy).To(BeAnExistingFile())
		Expect(os.ReadFile(path)).To(Equal(before))
		Expect(config.LoadApplicationConfigs(dir)).To(ConsistOf(HaveField("Name", "node-js"), HaveField("Name", "unrelated")))
	})

	It("keeps the legacy file after a partial migration failure and completes on retry", func() {
		dir := settings.GetConfigDir()
		legacy := filepath.Join(dir, "applications.yaml")
		definitions := []types.CrossPlatformApp{
			{Name: "first", Category: "development", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"first"}}}}},
			{Name: "second", Category: "blocked", Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"second"}}}}},
		}
		Expect(writeYAMLConfig(map[string]interface{}{"applications": definitions}, legacy, "")).To(Succeed())
		before, err := os.ReadFile(legacy)
		Expect(err).NotTo(HaveOccurred())
		// A file in place of the second category fails even when tests run as root.
		blocked := filepath.Join(dir, "applications/blocked")
		Expect(os.MkdirAll(filepath.Dir(blocked), 0750)).To(Succeed())
		Expect(os.WriteFile(blocked, []byte("obstruction"), 0600)).To(Succeed())

		Expect(migrateApplicationConfig(dir)).To(MatchError(And(ContainSubstring("legacy file retained"), ContainSubstring("second"), ContainSubstring("create configuration directory"))))
		Expect(os.ReadFile(legacy)).To(Equal(before))
		first := filepath.Join(dir, "applications/development/first.yaml")
		Expect(first).To(BeAnExistingFile())
		firstBefore, err := os.ReadFile(first)
		Expect(err).NotTo(HaveOccurred())
		Expect(config.LoadApplicationConfigs(dir)).To(ConsistOf(HaveField("Name", "first"), HaveField("Name", "second")))

		Expect(os.Remove(blocked)).To(Succeed())
		Expect(migrateApplicationConfig(dir)).To(Succeed())
		Expect(legacy).NotTo(BeAnExistingFile())
		Expect(os.ReadFile(first)).To(Equal(firstBefore))
		Expect(config.LoadApplicationConfigs(dir)).To(ConsistOf(HaveField("Name", "first"), HaveField("Name", "second")))
	})
	Describe("names that give the same file name", func() {
		gcc := func(name string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Description: "x", Category: "development", Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"gcc"}}},
			}}
		}
		both := []types.CrossPlatformApp{gcc("C++"), gcc("C#")}
		importFile := func(content any) string {
			path := filepath.Join(GinkgoT().TempDir(), "import.yaml")
			Expect(writeYAMLConfig(content, path, "")).To(Succeed())
			return path
		}

		DescribeTable("stops init --import before it changes anything",
			func(content map[string]any, first, second, file string) {
				kept := filepath.Join(settings.GetConfigDir(), "applications", "development", "kept.yaml")
				Expect(writeYAMLConfig(gcc("kept"), kept, "")).To(Succeed())
				cmd := NewInitCmd(mocks.NewMockRepository(), settings)
				cmd.SetArgs([]string{"--import", importFile(content), "--force"})

				Expect(cmd.Execute()).To(MatchError(And(ContainSubstring(first), ContainSubstring(second), ContainSubstring("would both be saved as "+file+"; rename one of them"))))
				Expect(config.ConfigurationFiles(settings.GetConfigDir())).To(ConsistOf("applications/development/kept.yaml"))
			},
			Entry("applications", map[string]any{"applications": both}, `"C++"`, `"C#"`, "applications/development/c.yaml"),
			Entry("languages", map[string]any{"environment": map[string]any{"programming_languages": both}}, `"C++"`, `"C#"`, "environments/programming-languages/c.yaml"),
			Entry("fonts", map[string]any{"environment": map[string]any{"fonts": []types.Font{{Name: "Fira Code"}, {Name: "Fira+Code"}}}}, `"Fira Code"`, `"Fira+Code"`, "environments/fonts/fira-code.yaml"),
			Entry("desktops", map[string]any{"desktop": map[string]any{"my wm": map[string]any{}, "my+wm": map[string]any{}}}, `"my wm"`, `"my+wm"`, "desktop/my-wm/imported.yaml"),
		)

		It("stops config import", func() {
			input := importFile(map[string]any{"configurations": map[string]any{"user": map[string]any{"applications": both}}})
			Expect(runConfigurationImport(context.Background(), GinkgoWriter, settings, input, true, true, true, true, false, "table")).To(MatchError(ContainSubstring("would both be saved as applications/development/c.yaml")))
			Expect(settings.GetUserConfigDir()).NotTo(BeADirectory())
		})

		It("stops a template before it replaces the configuration", func() {
			template := templates.Template{Metadata: templates.TemplateMetadata{Name: "c"}}
			for _, app := range both {
				template.Applications = append(template.Applications, app.ToLegacyAppConfig())
			}
			Expect(generateConfigFromTemplate(template, settings.GetConfigDir(), platform.DetectionResult{}, false)).To(MatchError(ContainSubstring("would both be saved as")))
			Expect(settings.GetConfigDir()).NotTo(BeADirectory())
		})

		It("still adds another application when both have files of their own", func() {
			dir := filepath.Join(settings.GetConfigDir(), "applications", "development")
			Expect(writeYAMLConfig(both[0], filepath.Join(dir, "cpp.yaml"), "")).To(Succeed())
			Expect(writeYAMLConfig(both[1], filepath.Join(dir, "csharp.yaml"), "")).To(Succeed())
			settings.ApplicationOverrides = []types.CrossPlatformApp{gcc("other")}

			Expect(addApplication("other", settings)).To(Succeed())
			Expect(config.LoadApplicationConfigs(settings.GetConfigDir())).To(ConsistOf(HaveField("Name", "C++"), HaveField("Name", "C#"), HaveField("Name", "other")))
		})

		It("refuses to add an application and its dependency under one file name", func() {
			main := gcc("C#")
			main.DependsOn = []string{"C++"}
			settings.ApplicationOverrides = []types.CrossPlatformApp{both[0], main}

			Expect(addApplication("C#", settings)).To(MatchError(ContainSubstring("would both be saved as")))
			Expect(filepath.Join(settings.GetConfigDir(), "applications", "development")).NotTo(BeADirectory())
		})
	})

	It("resets recovery configuration to a loadable tree", func() {
		base := devexpaths.ForHome(settings.HomeDir).Config
		dir := filepath.Join(base, "config")
		Expect(os.MkdirAll(dir, 0750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "applications.yaml"), []byte("broken: ["), 0600)).To(Succeed())
		manager := recovery.NewRecoveryManager(base)
		result, err := manager.ExecuteRecovery(recovery.RecoveryOption{Steps: []recovery.RecoveryStep{{ID: "config-reset"}}}, recovery.RecoveryContext{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(filepath.Join(dir, "applications/development/git.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(dir, "applications.yaml")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(dir, "security.yaml")).NotTo(BeAnExistingFile(), "the command policy doesn't read it there (#1406)")
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
	})
	It("includes canonical files in custom templates", func() {
		base := devexpaths.ForHome(settings.HomeDir).Config
		dir := filepath.Join(base, "config")
		Expect(initializeConfigTree(dir, true)).To(Succeed())
		manager, err := templates.NewCustomTemplateManager(base, dir, version.NewVersionManager(base), backup.NewBackupManager(base), undo.NewUndoManager(base))
		Expect(err).NotTo(HaveOccurred())
		manifest := &templates.CustomTemplateManifest{ID: "tree", Name: "Tree", Version: "1.0.0"}
		Expect(manager.CreateTemplate(manifest, dir)).To(Succeed())
		Expect(manifest.Files).To(ContainElements("applications/development/git.yaml", "system/git.yaml"))
		Expect(filepath.Join(manifest.Source.Path, "applications/development/git.yaml")).To(BeAnExistingFile())
	})

	It("migrates legacy application definitions on mutation and removes every matching tree file", func() {
		dir := settings.GetConfigDir()
		Expect(os.MkdirAll(dir, 0750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "applications.yaml"), []byte("applications:\n  - name: legacy\n    category: development\n    install:\n      - provider: apt\n        apt:\n          packages: [legacy]\n"), 0600)).To(Succeed())
		Expect(writeYAMLConfig(types.CrossPlatformApp{Name: "retained", Category: "other", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"retained"}}}}}, filepath.Join(dir, "applications/custom/named-differently.yaml"), "")).To(Succeed())
		Expect(remove(settings, "legacy", "--no-backup")).To(Succeed())
		Expect(filepath.Join(dir, "applications.yaml")).NotTo(BeAnExistingFile())
		apps, err := config.LoadApplicationConfigs(dir)
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(ContainElement(HaveField("Name", "retained")))
		Expect(remove(settings, "retained", "--no-backup")).To(Succeed())
		Expect(config.LoadApplicationConfigs(dir)).To(BeEmpty())
	})
	It("syncs no team configuration over DevEx's own data and state", func() {
		shared := filepath.Join(settings.HomeDir, "shared")
		for _, name := range []string{"DATA", "STATE", "CACHE", "TEAM_CONFIG"} {
			GinkgoT().Setenv("DEVEX_"+name+"_DIR", shared)
		}
		database := filepath.Join(shared, "state.db")
		Expect(os.MkdirAll(shared, 0750)).To(Succeed())
		Expect(os.WriteFile(database, []byte("data"), 0600)).To(Succeed())

		err := syncTeamConfig(context.Background(), settings, filepath.Join(settings.HomeDir, "no-repository"), "main", true)
		Expect(err).To(MatchError(ContainSubstring("refusing to delete")))
		Expect(database).To(BeAnExistingFile())
	})
	It("creates and copies loadable team and environment trees", func() {
		Expect(initTeamConfig(settings, false, false)).To(Succeed())
		teamDir := settings.GetTeamConfigDir()
		Expect(filepath.Join(teamDir, "applications/development/git.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(teamDir, "applications.yaml")).NotTo(BeAnExistingFile())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
		Expect(initializeConfigTree(settings.GetUserConfigDir(), true)).To(Succeed())
		Expect(initTeamConfig(settings, true, true)).To(Succeed())
		Expect(initEnvironmentConfig(settings, "staging", "user", "", false)).To(Succeed())
		source := filepath.Join(settings.GetUserConfigDir(), "environments/staging")
		Expect(initializeConfigTree(source, true)).To(Succeed())
		Expect(initEnvironmentConfig(settings, "prod", "user", "staging", false)).To(Succeed())
		target := filepath.Join(settings.GetUserConfigDir(), "environments/prod")
		Expect(filepath.Join(target, "applications/development/git.yaml")).To(BeAnExistingFile())
		GinkgoT().Setenv("DEVEX_ENV", "prod")
		Expect(showTeamConfigStatus(settings)).To(Succeed())
		Expect(showEnvironmentStatus(settings)).To(Succeed())
		loaded, err = config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
		for _, dir := range []string{teamDir, source, target} {
			for _, name := range []string{"applications.yaml", "environment.yaml", "system.yaml"} {
				Expect(filepath.Join(dir, name)).NotTo(BeAnExistingFile())
			}
		}
	})
	It("copies legacy team sources into the tree and retains preferences in metadata", func() {
		source := settings.GetUserConfigDir()
		Expect(os.MkdirAll(source, 0750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(source, "applications.yaml"), []byte("applications:\n  development:\n    - name: old-tool\n      category: development\n      install:\n        - provider: apt\n          apt:\n            packages: [old-tool]\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(source, "environment.yaml"), []byte("shell: zsh\neditor: vim\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(source, "system.yaml"), []byte("git: []\n"), 0600)).To(Succeed())
		Expect(initTeamConfig(settings, true, false)).To(Succeed())
		target := settings.GetTeamConfigDir()
		Expect(filepath.Join(target, "applications/development/old-tool.yaml")).To(BeAnExistingFile())
		for _, name := range []string{"applications.yaml", "environment.yaml", "system.yaml"} {
			Expect(filepath.Join(target, name)).NotTo(BeAnExistingFile())
		}
		metadata, err := os.ReadFile(filepath.Join(target, "devex.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(metadata)).To(ContainSubstring("shell: zsh"))
		output := filepath.Join(GinkgoT().TempDir(), "legacy.yaml")
		Expect(exportConfiguration(context.Background(), settings, "yaml", output, nil, nil, false, false)).To(Succeed())
		importedHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), importedHome)
		imported := config.CrossPlatformSettings{HomeDir: importedHome}
		Expect(runConfigurationImport(context.Background(), GinkgoWriter, imported, output, true, false, false, true, false, "table")).To(Succeed())
		Expect(filepath.Join(imported.GetUserConfigDir(), "applications/development/old-tool.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(imported.GetUserConfigDir(), "environment.yaml")).NotTo(BeAnExistingFile())
	})

	DescribeTable("round trips tree files through export and import", func(bundle bool) {
		Expect(initializeConfigTree(settings.GetUserConfigDir(), true)).To(Succeed())
		output := filepath.Join(GinkgoT().TempDir(), "export.yaml")
		if bundle {
			output += ".tar.gz"
		}
		Expect(exportConfiguration(context.Background(), settings, "yaml", output, nil, nil, bundle, true)).To(Succeed())
		var data map[string]interface{}
		var err error
		if bundle {
			data, err = importFromBundle(context.Background(), output)
		} else {
			content, readErr := os.ReadFile(output)
			Expect(readErr).NotTo(HaveOccurred())
			err = yaml.Unmarshal(content, &data)
		}
		Expect(err).NotTo(HaveOccurred())
		target := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		Expect(applyImport(target, data, true)).To(Succeed())
		Expect(filepath.Join(target.GetUserConfigDir(), "applications/development/git.yaml")).To(BeAnExistingFile())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), target.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
	}, Entry("YAML", false), Entry("bundle", true))
	It("propagates cancellation while comparing tree files", func() {
		file := filepath.Join(settings.GetUserConfigDir(), "system", "git.yaml")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("git: []\n"), 0o600)).To(Succeed())
		manager := backup.NewBackupManager(devexpaths.ForHome(settings.HomeDir).Config)
		saved, err := manager.CreateBackup(backup.BackupOptions{Description: "before", Type: "manual"})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(file, []byte("git: [edited]\n"), 0o600)).To(Succeed())
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(compareConfigurations(ctx, settings, saved.ID, "")).To(MatchError(ContainSubstring("context canceled")))
	})

	It("rejects import paths outside the configuration tree", func() {
		for _, key := range []string{"../escape", "/absolute", "applications/../../escape", "unknown/file"} {
			data := map[string]interface{}{"configurations": map[string]interface{}{"user": map[string]interface{}{key: map[string]interface{}{"name": "bad"}}}}
			Expect(applyImport(settings, data, false)).NotTo(Succeed())
		}
	})
	DescribeTable("matches category labels and short slugs without case sensitivity", func(filter string) {
		apps := []AvailableApp{{Name: "editor", Category: "Development Tools"}, {Name: "db", Category: "Databases"}}
		Expect(agentapi.FilterAvailableApps(apps, ListCommandOptions{Category: filter})).To(ConsistOf(apps[0]))
	}, Entry("label", "DEVELOPMENT TOOLS"), Entry("slug", "Development-Tools"), Entry("short slug", "development"))
})
