package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var dockerBackends = dockerdesktop.Backends

var errChooseBackend = errors.New("choose how Docker Desktop runs Linux containers")

// backendChoice is the question how Docker Desktop on Windows runs Linux
// containers. asked is false when the config or a WSL 2 already decided it.
type backendChoice struct {
	asked   bool
	app     types.CrossPlatformApp
	answer  string
	options []dockerdesktop.Backend
	// reason says why there are no options.
	reason string
}

// withBackendAnswer puts the answer in front of the configuration.
func (m *SetupModel) withBackendAnswer(app types.CrossPlatformApp, prefs channels.Preferences) (types.CrossPlatformApp, error) {
	if answer := m.selections.backend.answer; answer != "" {
		prefs = prefs.WithBackend(app, answer)
	}
	return channels.WithBackend(app, prefs)
}

// settleBackend records whether the plan still needs an answer, and leaves out
// a Docker Desktop that the user doesn't want. Its containers stay and wait.
func (m *SetupModel) settleBackend(plan []planItem) []planItem {
	choice := &m.selections.backend
	choice.asked = false
	i := slices.IndexFunc(plan, func(item planItem) bool { return item.app.TakesDockerBackend() })
	if i < 0 || channels.DesktopInstalled() {
		return plan
	}
	choice.app = plan[i].app
	choice.asked = choice.answer != "" || choice.app.Backend == ""
	return withoutDeclined(plan)
}

func withoutDeclined(plan []planItem) []planItem {
	return slices.DeleteFunc(slices.Clone(plan), func(item planItem) bool { return item.app.Backend == types.BackendNone })
}

// backendUnanswered is false for an automated setup, which can't ask: there the
// prerequisite check lists the choices and only Docker is left out.
func (m *SetupModel) backendUnanswered() bool {
	return m.selections.backend.asked && m.selections.backend.answer == "" && !m.git.automated
}

// loadBackends looks up what works on this computer. The checks take a moment,
// so they run outside the screen's own loop.
func (c backendChoice) loadBackends(ctx context.Context) ([]dockerdesktop.Backend, string) {
	if !c.asked {
		return nil, ""
	}
	return dockerBackends(ctx, c.app.SelectedOption().Provider)
}

func (m *SetupModel) cycleBackend(row planItem) tea.Cmd {
	choice := &m.selections.backend
	if len(choice.options) == 0 {
		return nil // still loading
	}
	i := slices.IndexFunc(choice.options, func(option dockerdesktop.Backend) bool { return option.Name == choice.answer }) + 1
	switch {
	case choice.answer == types.BackendNone:
		choice.answer = choice.options[0].Name
	case i == len(choice.options):
		choice.answer = types.BackendNone
	default:
		choice.answer = choice.options[i].Name
	}
	return m.refreshAt(row)
}

func (m *SetupModel) renderBackend(b *strings.Builder, highlighted planItem) {
	choice := m.selections.backend
	if !choice.asked {
		return
	}
	prefix := "  "
	if highlighted.group == planBackend {
		prefix = cursorMark + "> "
	}
	b.WriteString("Docker (Space or c to change)\n")
	fmt.Fprintln(b, prefix+dockerdesktop.BackendQuestion)
	switch {
	case len(choice.options) > 0:
	case choice.answer == types.BackendNone:
		fmt.Fprintln(b, "    "+choice.reason)
	default:
		fmt.Fprintln(b, "    Checking what works on this PC...")
	}
	line := func(name, text string) {
		mark := " "
		if name == choice.answer {
			mark = "x"
		}
		fmt.Fprintf(b, "    [%s] %s\n", mark, displayText(text))
	}
	for i, option := range choice.options {
		text := option.Title + ": "
		if i == 0 {
			text += "Recommended. "
		}
		line(option.Name, text+option.Effect)
	}
	line(types.BackendNone, "Don't install Docker. To install it later, run 'devex install docker'.")
	if saved := m.backendsToSave(); len(saved) > 0 && !viper.GetBool("dry-run") {
		_, label := m.choicesPath()
		fmt.Fprintf(b, "  Save %s: {%s: %s} to %s\n", channels.BackendKey, displayText(choice.app.Name), choice.answer, displayText(label))
	}
	if highlighted.group == planBackend {
		b.WriteString(cursorEnd)
	}
}

// backendsToSave returns the application whose backend the user chose here.
func (m *SetupModel) backendsToSave() []types.CrossPlatformApp {
	choice := m.selections.backend
	if !choice.asked || choice.answer == "" || choice.answer == types.BackendNone {
		return nil
	}
	return []types.CrossPlatformApp{choice.app}
}
