package setup

import (
	"context"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Stack step (#864)", func() {
	var homeDir string

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "26.04", Architecture: "amd64", DesktopEnv: "gnome"}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))
		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
	})

	stackModel := func() *SetupModel {
		return &SetupModel{
			step: StepPluginInstall,
			system: SystemInfo{
				hasDesktop:       true,
				desktopApps:      []string{"Test App"},
				detectedPlatform: platform.DetectionResult{OS: "linux", DesktopEnv: "gnome"},
				stackRows: []stackRow{
					{role: "runtimes", choices: []string{"", "official", "native", "mise"}},
					{role: "desktop-apps", choices: []string{"", "official", "native", "snap"}},
				},
			},
			plugins:  PluginState{pluginsInstalled: 1},
			repo:     mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{HomeDir: homeDir},
		}
	}

	It("offers each role the providers the catalog uses for it here", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		rows := map[string][]string{}
		for _, row := range stackRows(loaded) {
			rows[row.role] = row.choices
		}
		Expect(rows).To(HaveKeyWithValue("runtimes", []string{"", "official", "native", "mise"}))
		Expect(rows).To(HaveKey("desktop-apps"))
		Expect(rows["desktop-apps"]).To(ContainElement("snap"))
		Expect(rows["desktop-apps"]).NotTo(ContainElement("apt"))
		// native means the system package managers, so system-packages lists them only.
		Expect(rows["system-packages"]).To(ContainElement("apt"))
		Expect(rows["system-packages"]).NotTo(ContainElement("native"))
		Expect(rows["system-packages"]).NotTo(ContainElement("pacman"))
	})

	It("asks for the stack after plugins install and before the app lists", func() {
		model := stackModel()
		model, _ = model.nextStep()
		Expect(model.step).To(Equal(StepStack))
		model, _ = model.handleEnter()
		Expect(model.step).To(Equal(StepDesktopApps))
		model, _ = model.prevStep()
		Expect(model.step).To(Equal(StepStack))
		model, _ = model.prevStep()
		Expect(model.step).To(Equal(StepPluginInstall))

		model.system.stackRows = nil
		model, _ = model.nextStep()
		Expect(model.step).To(Equal(StepDesktopApps), "no choice to make here, so no Stack step")
	})

	It("cycles a role's provider with Space and applies it to this run", func() {
		model := stackModel()
		model.step = StepStack
		model.cursor = 0
		want := []string{"official", "native", "mise", ""}
		for _, selector := range want {
			model, _ = model.handleSpace()
			Expect(model.selections.stack.Roles["runtimes"]).To(Equal(selector))
			Expect(channels.PreferencesFromViper().Stack.Roles["runtimes"]).To(Equal(selector))
		}
		model, _ = model.handleSpace()
		model, _ = model.handleSpace()
		model, _ = model.handleSpace()
		Expect(model.View().Content).To(ContainSubstring("runtimes"))
		Expect(model.View().Content).To(ContainSubstring("mise"))
	})

	It("saves a changed stack to config.yaml when installation starts, but not on a dry run", func() {
		model := stackModel()
		model.step = StepStack
		model.selections.stack = channels.Stack{Default: []string{"official"}}
		model, _ = model.handleSpace() // runtimes: official
		model, _ = model.handleSpace() // runtimes: native
		model, _ = model.handleSpace() // runtimes: mise

		viper.Set("dry-run", true)
		Expect(model.saveStackChoice()).To(Succeed())
		_, err := os.Stat(channels.UserConfigPath(homeDir))
		Expect(os.IsNotExist(err)).To(BeTrue())

		viper.Set("dry-run", false)
		Expect(model.saveStackChoice()).To(Succeed())
		data, err := os.ReadFile(channels.UserConfigPath(homeDir))
		Expect(err).NotTo(HaveOccurred())
		var written map[string]any
		Expect(yaml.Unmarshal(data, &written)).To(Succeed())
		Expect(written).To(HaveKeyWithValue("stack", map[string]any{"runtimes": "mise", "default": []any{"official"}}))
	})

	It("does not save a stack the user left unchanged", func() {
		model := stackModel()
		Expect(model.saveStackChoice()).To(Succeed())
		_, err := os.Stat(channels.UserConfigPath(homeDir))
		Expect(os.IsNotExist(err)).To(BeTrue())
	})
})
