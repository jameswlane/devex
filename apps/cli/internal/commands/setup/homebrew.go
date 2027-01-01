package setup

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const homebrewQuestion = "Install Homebrew?"

var errChooseHomebrew = errors.New("choose whether to install Homebrew")

// homebrewChoice is the question whether to install Homebrew for the planned
// applications that come from it.
type homebrewChoice struct {
	need   agentapi.HomebrewNeed
	answer string // "yes", "no", or "" until the user chose
}

func (c homebrewChoice) asked() bool { return len(c.need.Apps) > 0 && c.need.Planned }

// needsHomebrew reports whether requester can only be installed once Homebrew
// is, and Homebrew can be.
func (d *planDependencies) needsHomebrew(requester string) bool {
	if homebrew.Present() || homebrew.Problem() != "" {
		return false
	}
	app, ok := d.catalog[dependencyKey(requester)]
	if !ok {
		return true
	}
	app, _ = d.m.resolvePlanApp(app)
	return !d.m.isDependencyPresent(app, app.Name)
}

// settleHomebrew records which planned applications need a Homebrew that isn't
// there, and leaves them out when the user doesn't want it.
func (m *SetupModel) settleHomebrew(plan []planItem) []planItem {
	choice := &m.selections.homebrew
	choice.need = agentapi.HomebrewNeed{}
	if slices.ContainsFunc(plan, func(item planItem) bool { return item.app.Name == homebrew.App && item.group != planDependency }) {
		return plan // the user chose Homebrew itself
	}
	choice.need = agentapi.HomebrewNeedOf(planApps(plan), func(app types.CrossPlatformApp) bool { return m.isDependencyPresent(app, app.Name) })
	return m.withoutHomebrew(plan)
}

// withoutHomebrew leaves out what needs Homebrew after a "no", and where
// Homebrew can't be installed. An automated setup stops instead.
func (m *SetupModel) withoutHomebrew(plan []planItem) []planItem {
	choice := m.selections.homebrew
	if len(choice.need.Apps) == 0 || m.git.automated || choice.need.Planned && choice.answer != "no" {
		return plan
	}
	kept, _ := choice.need.WithoutHomebrew(planApps(plan))
	return slices.DeleteFunc(plan, func(item planItem) bool {
		return !slices.ContainsFunc(kept, func(app types.CrossPlatformApp) bool { return app.Name == item.app.Name })
	})
}

func (m *SetupModel) homebrewUnanswered() bool {
	return m.selections.homebrew.asked() && m.selections.homebrew.answer == "" && !m.git.automated
}

func (m *SetupModel) cycleHomebrew(row planItem) tea.Cmd {
	if choice := &m.selections.homebrew; choice.answer == "yes" {
		choice.answer = "no"
	} else {
		choice.answer = "yes"
	}
	return m.refreshAt(row)
}

func (m *SetupModel) renderHomebrew(b *strings.Builder, highlighted planItem) {
	choice := m.selections.homebrew
	names := displayText(strings.Join(choice.need.Apps, ", "))
	if len(choice.need.Apps) == 0 {
		return
	}
	if !choice.need.Planned {
		fmt.Fprintf(b, "Not installed: %s. They need Homebrew, which DevEx can't install here: %s.\n", names, displayText(choice.need.Problem))
		return
	}
	prefix := "  "
	if highlighted.group == planHomebrew {
		prefix = cursorMark + "> "
	}
	b.WriteString("Homebrew (Space or c to change)\n")
	fmt.Fprintf(b, "%s%s These need it: %s\n", prefix, homebrewQuestion, names)
	for _, fact := range homebrew.Facts() {
		fmt.Fprintf(b, "    %s: %s\n", fact.Title, fact.Text)
	}
	for _, option := range []struct{ answer, text string }{
		{"yes", "Yes. Install Homebrew first, then these."},
		{"no", "No. Leave these out. To install them later, run 'devex setup' again."},
	} {
		mark := " "
		if option.answer == choice.answer {
			mark = "x"
		}
		fmt.Fprintf(b, "    [%s] %s\n", mark, option.text)
	}
}
