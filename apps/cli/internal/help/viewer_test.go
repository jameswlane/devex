package help

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Help viewer", func() {
	open := func(width, height int) tea.Model {
		viewer, err := NewViewerModel()
		Expect(err).NotTo(HaveOccurred())
		model, _ := viewer.Update(tea.WindowSizeMsg{Width: width, Height: height})
		return model
	}
	press := func(model tea.Model, key tea.KeyPressMsg) tea.Model {
		model, _ = model.Update(key)
		return model
	}
	search := tea.KeyPressMsg{Code: '/', Text: "/"}

	DescribeTable("fits every screen in the terminal", func(width, height int) {
		list := open(width, height)
		screens := map[string]tea.Model{
			"topics": list,
			"topic":  press(list, tea.KeyPressMsg{Code: tea.KeyEnter}),
			"search": press(list, search),
		}
		for name, screen := range screens {
			renderedWidth, renderedHeight := lipgloss.Size(screen.View().Content)
			Expect(renderedWidth).To(BeNumerically("<=", width), name)
			Expect(renderedHeight).To(BeNumerically("<=", height), name)
		}
	},
		Entry("80x24", 80, 24),
		Entry("100x30", 100, 30),
		Entry("120x40", 120, 40),
	)

	It("searches for pasted text", func() {
		model := press(open(80, 24), search)
		model, _ = model.Update(tea.PasteMsg{Content: "install"})
		Expect(model.(ViewerModel).searchInput.Value()).To(Equal("install"))
	})
})
