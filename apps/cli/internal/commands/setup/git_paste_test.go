package setup

import (
	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Pasting into the Git fields", func() {
	It("adds the text without line breaks and control characters", func() {
		model := &SetupModel{step: StepGitConfig}
		model.git.gitInputActive = true
		model.Update(tea.PasteMsg{Content: "José\r\n\x1bLane"})
		Expect(model.git.gitFullName).To(Equal("JoséLane"))
	})

	It("ignores a paste when no field is being edited", func() {
		model := &SetupModel{step: StepGitConfig}
		model.Update(tea.PasteMsg{Content: "José"})
		Expect(model.git.gitFullName).To(BeEmpty())
	})
})
