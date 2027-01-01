package interaction

import tea "charm.land/bubbletea/v2"

// NewProgram creates a Bubble Tea program that also draws when its output is
// piped. Bubble Tea takes the size of a terminal from the terminal itself, and
// draws nothing without a size.
func NewProgram(model tea.Model, options ...tea.ProgramOption) *tea.Program {
	return tea.NewProgram(model, append([]tea.ProgramOption{tea.WithWindowSize(80, 24)}, options...)...)
}
