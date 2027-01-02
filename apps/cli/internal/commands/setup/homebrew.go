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

type prerequisiteChoice struct {
	need    agentapi.Prerequisite
	answer  string
	dropped []string
}

func (choice prerequisiteChoice) declined() bool {
	return !choice.need.Planned || choice.answer == "no"
}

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

// settlePrerequisites replays a decision only for the same applications.
// Build a new slice so trying a conflict resolution cannot change live answers.
func (m *SetupModel) settlePrerequisites(plan []planItem) []planItem {
	for i, item := range plan {
		if item.group != planDependency && homebrew.IsApp(item.app.Name) && item.channelErr == nil && !homebrew.Present() {
			if reason := homebrew.Problem(); reason != "" {
				plan[i].channelErr = errors.New(reason)
			}
		}
	}
	previous := m.selections.prerequisites
	m.selections.prerequisites = nil
	named := func(name string) bool {
		return slices.ContainsFunc(plan, func(item planItem) bool {
			return item.group != planDependency && strings.EqualFold(item.app.Name, name)
		})
	}
	needs := agentapi.Prerequisites(planApps(plan), m.repo, named)
	if len(needs) == 0 {
		return plan
	}
	requested := m.askedFor(plan)
	for _, need := range needs {
		choice := prerequisiteChoice{need: need}
		for _, old := range previous {
			if old.need.Name == need.Name && slices.Equal(old.need.Apps, need.Apps) {
				choice.answer = old.answer
			}
		}
		kept, dropped := need.Without(planApps(plan), requested)
		choice.dropped = dropped
		m.selections.prerequisites = append(m.selections.prerequisites, choice)
		if choice.declined() && !m.git.automated {
			plan = slices.DeleteFunc(plan, func(item planItem) bool {
				return !slices.ContainsFunc(kept, func(app types.CrossPlatformApp) bool { return app.Name == item.app.Name })
			})
		}
	}
	return plan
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

func (m *SetupModel) unansweredPrerequisite() string {
	for _, choice := range m.selections.prerequisites {
		if choice.need.Planned && choice.answer == "" && !m.git.automated {
			return choice.need.Name
		}
	}
	return ""
}

func (m *SetupModel) cyclePrerequisite(row planItem) tea.Cmd {
	for i := range m.selections.prerequisites {
		choice := &m.selections.prerequisites[i]
		if choice.need.Name != row.app.Name {
			continue
		}
		if choice.answer == "yes" {
			choice.answer = "no"
		} else {
			choice.answer = "yes"
		}
		break
	}
	return m.refreshAt(row)
}

func (choice prerequisiteChoice) render(b *strings.Builder, highlighted planItem) {
	name := displayText(choice.need.Name)
	active := highlighted.group == planPrerequisite && highlighted.app.Name == choice.need.Name
	names, dropped := displayText(strings.Join(choice.need.Apps, ", ")), displayText(strings.Join(choice.dropped, ", "))
	if !choice.need.Planned {
		fmt.Fprintf(b, "Not installed: %s. They need %s, which DevEx can't install here: %s.\n", dropped, name, displayText(choice.need.Problem))
		return
	}
	prefix := "  "
	if active {
		prefix = cursorMark + "> "
	}
	b.WriteString(name + " (Space or c to change)\n")
	fmt.Fprintf(b, "%sInstall %s? These need it: %s\n", prefix, name, names)
	for _, fact := range choice.need.Facts() {
		fmt.Fprintf(b, "    %s: %s\n", fact.Title, displayText(fact.Text))
	}
	for _, option := range []struct{ answer, text string }{
		{"yes", "Yes. Install " + name + " first, then these."},
		{"no", "No. Leave out " + dropped + ". To install them later, run 'devex setup' again."},
	} {
		mark := " "
		if option.answer == choice.answer {
			mark = "x"
		}
		fmt.Fprintf(b, "    [%s] %s\n", mark, option.text)
	}
	if active {
		b.WriteString(cursorEnd)
	}
}
