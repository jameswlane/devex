package interaction_test

import (
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/interaction"
)

var _ = Describe("Backspace in a text input", func() {
	DescribeTable("removes the character before the cursor and keeps the rest", func(before, after, left string) {
		input := textinput.New()
		input.Focus()
		input.SetValue(before + after)
		input.SetCursor(len([]rune(before)))
		backspace := tea.KeyPressMsg{Code: tea.KeyBackspace}
		interaction.PrepareBackspace(&input, backspace)
		input, _ = input.Update(backspace)
		Expect(input.Value()).To(Equal(left + after))
		Expect(input.Position()).To(Equal(len([]rune(left))))
	},
		Entry("a letter", "ab", "cd", "a"),
		Entry("a combined accent", "ae\u0301", "cd", "a"),
		Entry("an emoji made of several", "a👩‍💻", "cd", "a"),
		Entry("at the start", "", "cd", ""),
	)

	DescribeTable("removes the whole character when the cursor is inside it", func(text string, cursor int, left string) {
		input := textinput.New()
		input.Focus()
		input.SetValue(text)
		input.SetCursor(cursor)
		backspace := tea.KeyPressMsg{Code: tea.KeyBackspace}
		interaction.PrepareBackspace(&input, backspace)
		input, _ = input.Update(backspace)
		Expect(input.Value()).To(Equal(left))
		Expect(input.Position()).To(Equal(1))
	},
		Entry("a combined accent", "ae\u0301b", 2, "ab"),
		Entry("an emoji made of several", "a👩‍💻b", 3, "ab"),
	)

	It("leaves the text alone for other keys", func() {
		input := textinput.New()
		input.SetValue("e\u0301")
		interaction.PrepareBackspace(&input, tea.KeyPressMsg{Code: 'x', Text: "x"})
		interaction.PrepareBackspace(&input, tea.PasteMsg{Content: "x"})
		Expect(input.Value()).To(Equal("e\u0301"))
	})
})
