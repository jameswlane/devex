package commands

import (
	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("devex add picker filter", func() {
	var model AddModel

	press := func(key tea.KeyPressMsg) tea.Cmd {
		next, cmd := model.Update(key)
		model = next.(AddModel)
		return cmd
	}
	letter := func(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }
	esc := tea.KeyPressMsg{Code: tea.KeyEsc}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		model = *NewAddModel(config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{Name: "jq"}, {Name: "ripgrep"}}})
		press(letter('/'))
		Expect(model.list.SettingFilter()).To(BeTrue())
	})

	It("takes a q as text", func() {
		press(letter('j'))
		press(letter('q'))
		Expect(model.quitting).To(BeFalse())
		Expect(model.list.FilterValue()).To(Equal("jq"))
	})

	It("leaves the field with Esc and stays in the list", func() {
		press(letter('j'))
		press(esc)
		Expect(model.quitting).To(BeFalse())
		Expect(model.list.SettingFilter()).To(BeFalse())
		press(esc)
		Expect(model.quitting).To(BeTrue())
	})

	It("clears an applied filter with Esc before it quits", func() {
		model.list.SetFilterText("jq")
		Expect(model.list.IsFiltered()).To(BeTrue())
		press(esc)
		Expect(model.quitting).To(BeFalse())
		Expect(model.list.IsFiltered()).To(BeFalse())
	})

	It("still quits with Ctrl+C", func() {
		press(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		Expect(model.quitting).To(BeTrue())
	})

	DescribeTable("removes one whole character with Backspace", func(typed, left string) {
		press(tea.KeyPressMsg{Code: tea.KeyExtended, Text: typed})
		press(tea.KeyPressMsg{Code: tea.KeyBackspace})
		Expect(model.list.FilterValue()).To(Equal(left))
	},
		Entry("an accent", "é", ""),
		Entry("an accent typed as a combining mark", "ae\u0301", "a"),
		Entry("an emoji made of several", "a👩‍💻", "a"),
	)
})
