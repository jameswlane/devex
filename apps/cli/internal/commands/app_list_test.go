package commands

import (
	"os"
	"path/filepath"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// appListState is what the add and remove lists have in common.
type appListState struct {
	list     *list.Model
	quitting bool
	picked   string
}

func newAddList(home string) tea.Model {
	return *NewAddModel(config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{Name: "jq"}, {Name: "ripgrep"}}})
}

func newRemoveList(home string) tea.Model {
	settings := config.CrossPlatformSettings{HomeDir: home}
	dir := filepath.Join(settings.GetConfigDir(), "applications", "development")
	Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
	for _, name := range []string{"jq", "ripgrep"} {
		Expect(os.WriteFile(filepath.Join(dir, name+".yaml"), []byte("name: "+name+"\ndescription: Demo\ncategory: development\n"), 0o600)).To(Succeed())
	}
	return *NewRemoveModel(settings)
}

func describeAppList(newModel func(home string) tea.Model) {
	var model tea.Model

	state := func() appListState {
		switch m := model.(type) {
		case AddModel:
			return appListState{&m.list, m.quitting, m.choice}
		case RemoveModel:
			return appListState{&m.list, m.quitting, m.selected}
		}
		Fail("unknown model")
		return appListState{}
	}
	press := func(key tea.KeyPressMsg) tea.Cmd {
		next, cmd := model.Update(key)
		model = next
		return cmd
	}
	letter := func(r rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: r, Text: string(r)} }
	esc, enter := tea.KeyPressMsg{Code: tea.KeyEsc}, tea.KeyPressMsg{Code: tea.KeyEnter}
	// find types text in the filter and delivers the matches, as the program does.
	find := func(text string) {
		cmd := press(tea.KeyPressMsg{Code: tea.KeyExtended, Text: text})
		Expect(cmd).NotTo(BeNil())
		for _, part := range cmd().(tea.BatchMsg) {
			if part == nil {
				continue
			}
			if matches, ok := part().(list.FilterMatchesMsg); ok {
				model, _ = model.Update(matches)
			}
		}
	}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		model = newModel(home)
		Expect(state().list.Items()).To(HaveLen(2))
		press(letter('/'))
		Expect(state().list.SettingFilter()).To(BeTrue())
	})

	It("takes a q as text", func() {
		press(letter('j'))
		press(letter('q'))
		Expect(state().quitting).To(BeFalse())
		Expect(state().list.FilterValue()).To(Equal("jq"))
	})

	It("leaves the field with Esc and stays in the list", func() {
		press(letter('j'))
		press(esc)
		Expect(state().quitting).To(BeFalse())
		Expect(state().list.SettingFilter()).To(BeFalse())
		press(esc)
		Expect(state().quitting).To(BeTrue())
	})

	It("applies the filter with Enter, and picks with the next one", func() {
		find("rip")
		press(enter)
		Expect(state().picked).To(BeEmpty())
		Expect(state().list.IsFiltered()).To(BeTrue())
		Expect(state().list.VisibleItems()).To(HaveLen(1))

		cmd := press(enter)
		Expect(state().picked).To(Equal("ripgrep"))
		Expect(cmd()).To(Equal(tea.QuitMsg{}))
	})

	It("stays open when Enter finds no match", func() {
		find("zzz")
		Expect(state().list.VisibleItems()).To(BeEmpty())
		press(enter)
		Expect(state().quitting).To(BeFalse())
		Expect(state().picked).To(BeEmpty())
		Expect(state().list.VisibleItems()).To(HaveLen(2), "the list shows every application again")
	})

	It("does not quit on Enter when there is nothing to pick", func() {
		press(esc)
		switch m := model.(type) {
		case AddModel:
			m.list.SetFilterText("zzz")
			model = m
		case RemoveModel:
			m.list.SetFilterText("zzz")
			model = m
		}
		if cmd := press(enter); cmd != nil {
			Expect(cmd()).NotTo(Equal(tea.QuitMsg{}))
		}
		Expect(state().list.IsFiltered()).To(BeTrue())
	})

	It("clears an applied filter with Esc before it quits", func() {
		find("jq")
		press(enter)
		press(esc)
		Expect(state().quitting).To(BeFalse())
		Expect(state().list.IsFiltered()).To(BeFalse())
	})

	It("still quits with Ctrl+C", func() {
		press(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
		Expect(state().quitting).To(BeTrue())
	})

	DescribeTable("removes one whole character with Backspace", func(typed, left string) {
		press(tea.KeyPressMsg{Code: tea.KeyExtended, Text: typed})
		press(tea.KeyPressMsg{Code: tea.KeyBackspace})
		Expect(state().list.FilterValue()).To(Equal(left))
	},
		Entry("an accent", "é", ""),
		Entry("an accent typed as a combining mark", "ae\u0301", "a"),
		Entry("an emoji made of several", "a👩‍💻", "a"),
	)
}

var _ = Describe("devex add list", func() { describeAppList(newAddList) })

var _ = Describe("devex remove list", func() { describeAppList(newRemoveList) })
