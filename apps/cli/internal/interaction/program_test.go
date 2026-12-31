package interaction_test

import (
	"bytes"
	"strings"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/interaction"
)

type screen struct{}

func (screen) Init() tea.Cmd { return nil }

func (s screen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if _, ok := msg.(tea.KeyPressMsg); ok {
		return s, tea.Quit
	}
	return s, nil
}

func (screen) View() tea.View { return tea.NewView("Pick an application") }

var _ = Describe("NewProgram", func() {
	It("draws when its output is not a terminal", func() {
		var output bytes.Buffer
		_, err := interaction.NewProgram(screen{}, tea.WithInput(strings.NewReader("q")), tea.WithOutput(&output)).Run()
		Expect(err).NotTo(HaveOccurred())
		Expect(output.String()).To(ContainSubstring("Pick an application"))
	})
})
