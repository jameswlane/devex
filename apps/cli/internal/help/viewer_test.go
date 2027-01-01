package help

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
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

	It("shows whole lines of a topic opened before the terminal size is known", func() {
		byID, err := NewViewerModel()
		Expect(err).NotTo(HaveOccurred())
		topic, err := byID.helpManager.GetTopic("overview")
		Expect(err).NotTo(HaveOccurred())
		byID.viewTopic(topic)
		byContext, err := newContextualViewer(ContextGettingStarted, "overview")
		Expect(err).NotTo(HaveOccurred())

		for _, opened := range []*ViewerModel{byID, byContext} {
			for _, width := range []int{60, 80, 120} {
				model, _ := opened.Update(tea.WindowSizeMsg{Width: width, Height: 40})
				shown := strings.Join(strings.Fields(strings.ReplaceAll(ansi.Strip(model.View().Content), "│", "")), " ")
				Expect(shown).To(ContainSubstring("a CLI tool for setting up, managing, and maintaining development environments consistently across machines and teams."))
			}
		}
	})

	It("does not scroll sideways, because Left goes back", func() {
		model := press(open(80, 24), tea.KeyPressMsg{Code: tea.KeyEnter}).(ViewerModel)
		model.viewport.SetContent(strings.Repeat("x", 200))
		scrolled := press(model, tea.KeyPressMsg{Code: tea.KeyRight}).(ViewerModel)
		Expect(scrolled.viewport.XOffset()).To(BeZero())
	})

	It("searches for pasted text", func() {
		model := press(open(80, 24), search)
		model, _ = model.Update(tea.PasteMsg{Content: "install"})
		Expect(model.(ViewerModel).searchInput.Value()).To(Equal("install"))
	})

	DescribeTable("removes one whole character from the search", func(typed, left string) {
		model := press(open(80, 24), search)
		model, _ = model.Update(tea.PasteMsg{Content: typed})
		model = press(model, tea.KeyPressMsg{Code: tea.KeyBackspace})
		Expect(model.(ViewerModel).searchInput.Value()).To(Equal(left))
	},
		Entry("an accent", "aé", "a"),
		Entry("an accent typed as a combining mark", "ae\u0301", "a"),
		Entry("an emoji made of several", "a👩‍💻", "a"),
	)

	It("quits with Ctrl+C while searching", func() {
		_, cmd := press(open(80, 24), search).Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		Expect(cmd).NotTo(BeNil())
		Expect(cmd()).To(Equal(tea.QuitMsg{}))
	})

	DescribeTable("lists every topic again after a search", func(keys ...tea.KeyPressMsg) {
		all := open(80, 24)
		model := press(all, search)
		model, _ = model.Update(tea.PasteMsg{Content: "no such topic"})
		model = press(model, tea.KeyPressMsg{Code: tea.KeyEnter})
		Expect(model.(ViewerModel).topicList.Items()).To(BeEmpty())
		for _, key := range keys {
			model = press(model, key)
		}
		Expect(model.(ViewerModel).topicList.Items()).To(Equal(all.(ViewerModel).topicList.Items()))
		Expect(model.(ViewerModel).topicList.Title).To(Equal("DevEx Help Topics"))
	},
		Entry("with Esc", tea.KeyPressMsg{Code: tea.KeyEsc}),
		Entry("with an empty search", search, tea.KeyPressMsg{Code: tea.KeyEnter}),
	)
})
