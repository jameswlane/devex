package setup

import (
	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Text fields in setup", func() {
	backspace := tea.KeyPressMsg{Code: tea.KeyBackspace}

	characters := []TableEntry{
		Entry("a plain letter", "Bob", "Bo"),
		Entry("an accent", "José", "Jos"),
		Entry("an accent typed as a combining mark", "Jose\u0301", "Jos"),
		Entry("an emoji", "Jo🎉", "Jo"),
		Entry("an emoji made of several", "Jo👩‍💻", "Jo"),
		Entry("nothing", "", ""),
	}

	Context("in the Git step", func() {
		var model *SetupModel

		BeforeEach(func() {
			model = &SetupModel{
				step:     StepGitConfig,
				system:   SystemInfo{detectedPlatform: platform.DetectionResult{OS: "linux"}},
				repo:     mocks.NewMockRepository(),
				settings: config.CrossPlatformSettings{},
			}
		})

		value := func(field int) *string {
			return map[int]*string{0: &model.git.gitFullName, 1: &model.git.gitEmail, 3: &model.git.sshPath}[field]
		}
		edit := func(field int) {
			model.cursor = field
			model.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			Expect(model.git.gitInputActive).To(BeTrue())
		}

		for name, field := range map[string]int{"name": 0, "email": 1, "key path": 3} {
			DescribeTable("removes one whole character from the "+name, func(before, after string) {
				edit(field)
				model.Update(tea.PasteMsg{Content: before})
				model.Update(backspace)
				Expect(*value(field)).To(Equal(after))
			}, characters)

			It("leaves the "+name+" with Esc, on the same step and with its text", func() {
				edit(field)
				model.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
				_, cmd := model.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
				Expect(cmd).To(BeNil())
				Expect(model.git.gitInputActive).To(BeFalse())
				Expect(model.step).To(Equal(StepGitConfig))
				Expect(*value(field)).To(Equal("x"))
			})

			It("marks the "+name+" while it is edited", func() {
				edit(field)
				model.Update(tea.PasteMsg{Content: "typed"})
				Expect(model.View().Content).To(ContainSubstring("typed_"))
			})
		}

		DescribeTable("takes every key a terminal sends for Backspace", func(key tea.KeyPressMsg) {
			edit(0)
			model.Update(tea.PasteMsg{Content: "Bob"})
			model.Update(key)
			Expect(model.git.gitFullName).To(Equal("Bo"))
		},
			Entry("with Shift", tea.KeyPressMsg{Code: tea.KeyBackspace, Mod: tea.ModShift}),
			Entry("as Ctrl+H", tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl}),
		)

		It("quits with Ctrl+C while a field is edited", func() {
			edit(0)
			_, cmd := model.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
			Expect(cmd).NotTo(BeNil())
			Expect(cmd()).To(Equal(tea.QuitMsg{}))
		})
	})

	DescribeTable("removes one whole character from a question's answer", func(before, after string) {
		model := NewDynamicSetupModel(&types.SetupConfig{Steps: []types.SetupStep{{
			ID: "name", Type: types.StepTypeQuestion,
			Question: &types.Question{Type: types.QuestionTypeText, Variable: "name"},
		}}}, nil, config.CrossPlatformSettings{}, platform.DetectionResult{OS: "linux"}, nil)
		model.Update(tea.PasteMsg{Content: before})
		model.Update(backspace)
		Expect(model.textInput.Value()).To(Equal(after))
	}, characters)
})

var _ = Describe("Plan for a provider section", func() {
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	DescribeTable("shows the section, or why it can't", func(setting, expected string) {
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal([]byte(`
name: demo
default: true
install:
  - provider: mise
    mise:
      tools: [{tool: node, version: '1'}]
      setting: `+setting), &app)).To(Succeed())
		model := &SetupModel{
			step:     StepConfirmation,
			system:   SystemInfo{shells: []string{"bash"}, detectedPlatform: platform.DetectionResult{OS: "linux"}},
			repo:     mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{app}},
		}
		Expect(model.renderInstallPlan()).To(ContainSubstring("      mise: " + expected + "\n"))
	},
		Entry("with an ordinary number", "1.5", `{"setting":1.5,"tools":[{"tool":"node","version":"1"}]}`),
		Entry("with .nan", ".nan", "this section can't be shown, because it contains NaN, which JSON can't express"),
		Entry("with .inf", ".inf", "this section can't be shown, because it contains +Inf, which JSON can't express"),
	)
})
