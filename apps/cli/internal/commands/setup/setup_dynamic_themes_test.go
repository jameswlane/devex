package setup

import (
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Application themes", func() {
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	themedApp := func(name string) types.CrossPlatformApp {
		file := types.ConfigFile{Source: "theme.lua", Destination: "~/.config/example/theme.lua"}
		return types.CrossPlatformApp{Name: name, Default: true, Install: []types.InstallOption{
			{Provider: "apt", Config: types.ProviderConfig([]string{name}, nil), Platforms: []string{"linux"}, Themes: []types.Theme{{Name: "Empty"}, {Name: "Night", Files: []types.ConfigFile{file}}}},
			{Provider: "brew", Platforms: []string{"macos"}, Themes: []types.Theme{{Name: "Other", Files: []types.ConfigFile{file}}}},
		}}
	}

	It("offers only distinct applicable themes for the chosen apps and supports going back", func() {
		model := &SetupModel{step: StepShell, system: SystemInfo{shells: []string{"bash"}, detectedPlatform: platform.DetectionResult{OS: "linux", DesktopEnv: "gnome", Distribution: "debian"}},
			settings: config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{themedApp("one"), themedApp("two")}}}
		model.nextStep()
		Expect(model.step).To(Equal(StepTheme))
		Expect(model.system.themes).To(Equal([]string{"Night"}))
		Expect(model.getSelectedTheme()).To(BeEmpty())
		model.handleSpace()
		Expect(model.getSelectedTheme()).To(Equal("Night"))
		model.nextStep()
		model.prevStep()
		Expect(model.step).To(Equal(StepTheme))
		model.prevStep()
		model.selections.skipDefaultApps = true
		model.nextStep()
		Expect(model.step).To(Equal(StepGitConfig))
		Expect(model.getSelectedTheme()).To(BeEmpty())
	})

	It("offers application theme files without a desktop plugin or platforms filter", func() {
		app := themedApp("editor")
		app.Themes = app.Install[0].Themes
		app.Install = []types.InstallOption{{Provider: "config"}}
		loader := NewOptionsLoader(config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{app}}, platform.DetectionResult{OS: "linux", DesktopEnv: "awesome"})
		Expect(loader.getThemeOptions()).To(Equal([]types.QuestionOption{{Label: "Night", Value: "Night"}}))
	})

	It("skips a theme question with no applicable files", func() {
		loader := NewOptionsLoader(config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{themedApp("one")}}, platform.DetectionResult{OS: "windows"})
		Expect(loader.getThemeOptions()).To(BeEmpty())
		flow := &types.SetupConfig{Steps: []types.SetupStep{
			{ID: "theme", Type: types.StepTypeQuestion, Question: &types.Question{OptionsSource: &types.OptionsSource{Type: types.SourceTypeConfig, Transform: "get_theme_names"}}},
			{ID: "finish", Type: types.StepTypeInfo},
		}}
		executor := NewSetupExecutor(flow, loader.settings, nil, loader.platform)
		Expect(executor.GetCurrentStep().ID).To(Equal("finish"))
	})
})
