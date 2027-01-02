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
	// answered are the applications the question named when the user chose.
	answered string
	// dropped are the applications that a "no" leaves out.
	dropped []string
}

func (c homebrewChoice) asked() bool { return len(c.need.Apps) > 0 && c.need.Planned }

// needsHomebrew reports whether requester can only be installed once Homebrew
// is, and Homebrew can be.
func (d *planDependencies) needsHomebrew(requester string) bool {
	if homebrew.Problem() != "" {
		return false
	}
	if d.m.freshSystem {
		return true // what this computer has doesn't count
	}
	if homebrew.Present() {
		return false
	}
	app, ok := d.catalog[dependencyKey(requester)]
	if !ok {
		return true
	}
	app, _ = d.m.resolvePlanApp(app)
	return !agentapi.KeptWithoutHomebrew(d.m.repo, app)
}

// settleHomebrew records which planned applications need a Homebrew that isn't
// there, and leaves them out when the user doesn't want it.
func (m *SetupModel) settleHomebrew(plan []planItem) []planItem {
	choice := &m.selections.homebrew
	choice.need, choice.dropped = agentapi.HomebrewNeed{}, nil
	if i := slices.IndexFunc(plan, func(item planItem) bool { return homebrew.IsApp(item.app.Name) && item.group != planDependency }); i >= 0 {
		// The user chose Homebrew itself.
		if reason := homebrew.Problem(); reason != "" && !homebrew.Present() && plan[i].channelErr == nil {
			plan[i].channelErr = errors.New(reason)
		}
		return plan
	}
	choice.need = agentapi.HomebrewNeedOf(planApps(plan), m.repo)
	if names := strings.Join(choice.need.Apps, "\n"); names != choice.answered {
		choice.answer, choice.answered = "", names // a yes or no was for other applications
	}
	if len(choice.need.Apps) > 0 {
		_, choice.dropped = choice.need.WithoutHomebrew(planApps(plan), m.askedFor(plan))
	}
	return m.withoutHomebrew(plan)
}

// askedFor reports which planned applications are there for themselves or for
// the Git host, and not only for another application.
func (m *SetupModel) askedFor(plan []planItem) func(string) bool {
	asked := map[string]bool{}
	for _, item := range append(m.hostRequirements(map[string]bool{}), plan...) {
		asked[item.app.Name] = asked[item.app.Name] || item.group != planDependency || strings.HasPrefix(item.reason, hostReason)
	}
	return func(name string) bool { return asked[name] }
}

// withoutHomebrew leaves out what needs Homebrew after a "no", and where
// Homebrew can't be installed. An automated setup stops instead.
func (m *SetupModel) withoutHomebrew(plan []planItem) []planItem {
	choice := m.selections.homebrew
	if len(choice.need.Apps) == 0 || m.git.automated || choice.need.Planned && choice.answer != "no" {
		return plan
	}
	kept, _ := choice.need.WithoutHomebrew(planApps(plan), m.askedFor(plan))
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
	names, dropped := displayText(strings.Join(choice.need.Apps, ", ")), displayText(strings.Join(choice.dropped, ", "))
	if len(choice.need.Apps) == 0 {
		return
	}
	if !choice.need.Planned {
		fmt.Fprintf(b, "Not installed: %s. They need Homebrew, which DevEx can't install here: %s.\n", dropped, displayText(choice.need.Problem))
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
		{"no", "No. Leave out " + dropped + ". To install them later, run 'devex setup' again."},
	} {
		mark := " "
		if option.answer == choice.answer {
			mark = "x"
		}
		fmt.Fprintf(b, "    [%s] %s\n", mark, option.text)
	}
	if highlighted.group == planHomebrew {
		b.WriteString(cursorEnd)
	}
}
