package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// DynamicSetupModel is a Bubble Tea model for dynamic setup workflows
type DynamicSetupModel struct {
	ctx             context.Context
	executor        *SetupExecutor
	actionExecutor  *ActionExecutor
	textInput       textinput.Model
	cursor          int
	selected        map[int]bool
	options         []types.QuestionOption
	optionsFailed   bool // the current question's options could not be loaded
	validationError string
	spinner         spinner.Model
	executing       bool
	err             error
	quitting        bool
	width           int
	height          int
	scroll          scrollState
}

// ActionCompleteMsg is sent when an action completes
type ActionCompleteMsg struct {
	err error
}

// NewDynamicSetupModel creates a new dynamic setup model
func NewDynamicSetupModel(
	setupConfig *types.SetupConfig,
	repo types.Repository,
	settings config.CrossPlatformSettings,
	detectedPlatform platform.DetectionResult,
	pluginBootstrap *bootstrap.PluginBootstrap,
) *DynamicSetupModel {
	executor := NewSetupExecutor(setupConfig, settings, repo, detectedPlatform)
	actionExecutor := NewActionExecutor(pluginBootstrap, settings, detectedPlatform, repo)

	ti := textinput.New()
	ti.Placeholder = "Enter value..."
	ti.Focus()

	s := spinner.New()
	s.Spinner = spinner.Dot
	s.Style = lipgloss.NewStyle().Foreground(lipgloss.Color("69"))

	model := &DynamicSetupModel{
		ctx:            context.Background(),
		executor:       executor,
		actionExecutor: actionExecutor,
		textInput:      ti,
		selected:       make(map[int]bool),
		spinner:        s,
	}
	if executor.startErr != nil {
		model.err = executor.startErr
		model.quitting = true
		return model
	}
	model.resetCursor()
	return model
}

// Init initializes the model
func (m *DynamicSetupModel) Init() tea.Cmd {
	// No step may be left to show, or the first one can't be determined.
	if m.quitting || m.executor.IsComplete() {
		return tea.Quit
	}
	return textinput.Blink
}

// Update handles messages
func (m *DynamicSetupModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKeyPress(msg)

	case ActionCompleteMsg:
		m.executing = false
		step := m.executor.GetCurrentStep()
		if msg.err != nil {
			if !errors.Is(msg.err, context.Canceled) && step != nil && step.Action != nil && step.Action.OnError == types.ErrorBehaviorContinue {
				m.executor.RecordStepError(step, msg.err)
			} else {
				m.err = msg.err
				m.quitting = true
				return m, tea.Quit
			}
		} else if step != nil {
			m.executor.ClearStepError(step.ID)
		}
		// Action completed (or continued on error), move to next step
		if err := m.executor.NextStep(); err != nil {
			// Staying on this step would offer to run its action again.
			m.err = err
			m.quitting = true
			return m, tea.Quit
		}
		return m.enterStep()

	case spinner.TickMsg:
		if m.executing {
			var cmd tea.Cmd
			m.spinner, cmd = m.spinner.Update(msg)
			return m, cmd
		}
		return m, nil

	default:
		// Update text input if in text question
		step := m.executor.GetCurrentStep()
		if step != nil && step.Type == types.StepTypeQuestion && step.Question != nil {
			if step.Question.Type == types.QuestionTypeText {
				var cmd tea.Cmd
				m.textInput, cmd = m.textInput.Update(msg)
				return m, cmd
			}
		}
	}

	return m, nil
}

// advance moves to the next step. When that step can't be determined, the
// wizard stays where it is and shows why.
func (m *DynamicSetupModel) advance() (tea.Model, tea.Cmd) {
	if err := m.executor.NextStep(); err != nil {
		m.err = err
		return m, nil
	}
	return m.enterStep()
}

// enterStep prepares the step the executor moved to, or ends the wizard when
// the flow has reached its end.
func (m *DynamicSetupModel) enterStep() (tea.Model, tea.Cmd) {
	m.resetCursor()
	if m.executor.IsComplete() {
		m.quitting = true
		return m, tea.Quit
	}
	return m, nil
}

// quit ends the wizard early. Quitting a closing info step finishes the flow
// instead, because nothing is left to do after it.
func (m *DynamicSetupModel) quit(step *types.SetupStep) (tea.Model, tea.Cmd) {
	if next, err := m.executor.nextStepIndex(); step.Type == types.StepTypeInfo && err == nil && next >= len(m.executor.config.Steps) {
		return m.advance()
	}
	m.err = errors.Join(m.err, fmt.Errorf("setup didn't finish: you quit at step %q", step.Title))
	m.quitting = true
	return m, tea.Quit
}

// handleKeyPress handles keyboard input
func (m *DynamicSetupModel) handleKeyPress(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	step := m.executor.GetCurrentStep()
	if step == nil || m.quitting {
		return m, tea.Quit
	}

	if step.Type == types.StepTypeQuestion && step.Question != nil && step.Question.Type == types.QuestionTypeText && !m.executing {
		switch msg.String() {
		case "ctrl+c":
			return m.quit(step)
		case "enter":
			return m.handleEnter(step)
		case "esc":
			if step.Navigation.AllowBack {
				if err := m.executor.PrevStep(); err != nil {
					m.validationError = err.Error()
				} else {
					m.resetCursor()
				}
			}
			return m, nil
		case "pgup", "pgdown":
			m.scroll.handleKey(msg.String())
			return m, nil
		default:
			interaction.PrepareBackspace(&m.textInput, msg)
			var cmd tea.Cmd
			m.textInput, cmd = m.textInput.Update(msg)
			return m, cmd
		}
	}

	switch msg.String() {
	case "ctrl+c", "q":
		// Only allow quitting if not in the middle of an action
		if !m.executing {
			return m.quit(step)
		}

	case "b", "backspace":
		// Go back if allowed
		if !m.executing && step.Navigation.AllowBack {
			if err := m.executor.PrevStep(); err != nil {
				m.validationError = err.Error()
			} else {
				m.resetCursor()
			}
		}

	case "enter":
		return m.handleEnter(step)

	case "up", "k":
		if step.Type == types.StepTypeQuestion && !m.executing && m.cursor > 0 && m.scroll.cursorVisible() {
			m.cursor--
			m.scroll.showCursor()
		} else {
			m.scroll.scroll(-1)
		}

	case "down", "j":
		last := len(m.options) - 1
		if step.Question != nil && step.Question.Type == types.QuestionTypeBool {
			last = 1
		}
		if step.Type == types.StepTypeQuestion && !m.executing && m.cursor < last && m.scroll.cursorVisible() {
			m.cursor++
			m.scroll.showCursor()
		} else {
			m.scroll.scroll(1)
		}

	case "pgup", "pgdown", "home", "end":
		m.scroll.handleKey(msg.String())

	case "left", "h":
		if step.Type == types.StepTypeQuestion && step.Question != nil && step.Question.Type == types.QuestionTypeBool && !m.executing {
			m.cursor = 0
		}

	case "right", "l":
		if step.Type == types.StepTypeQuestion && step.Question != nil && step.Question.Type == types.QuestionTypeBool && !m.executing {
			m.cursor = 1
		}

	case "space":
		if !m.scroll.showCursor() {
			return m, nil
		}
		// Toggle selection for multiselect
		if step.Type == types.StepTypeQuestion && step.Question != nil {
			if step.Question.Type == types.QuestionTypeMultiSelect {
				m.selected[m.cursor] = !m.selected[m.cursor]
			}
		}
	}

	return m, nil
}

// handleEnter processes the Enter key based on current step
func (m *DynamicSetupModel) handleEnter(step *types.SetupStep) (tea.Model, tea.Cmd) {
	if m.executing {
		return m, nil
	}

	switch step.Type {
	case types.StepTypeInfo:
		// Info steps just advance to next
		return m.advance()

	case types.StepTypeQuestion:
		// Enter picks the highlighted option, so it must be on screen.
		if step.Question != nil && step.Question.Type == types.QuestionTypeSelect && !m.scroll.showCursor() {
			return m, nil
		}
		return m.handleQuestionSubmit(step)

	case types.StepTypeAction:
		// Execute action
		m.executing = true
		return m, tea.Batch(
			m.spinner.Tick,
			m.executeAction(step),
		)

	default:
		return m, nil
	}
}

// handleQuestionSubmit handles submitting a question answer
func (m *DynamicSetupModel) handleQuestionSubmit(step *types.SetupStep) (tea.Model, tea.Cmd) {
	if step.Question == nil {
		return m, nil
	}
	// Without its options the question has no answer yet, so try to load them again.
	if m.optionsFailed {
		m.resetCursor()
		return m, nil
	}

	var answer interface{}
	var err error

	switch step.Question.Type {
	case types.QuestionTypeText:
		answer = m.textInput.Value()

	case types.QuestionTypeSelect:
		// Get selected option
		if m.cursor >= 0 && m.cursor < len(m.options) {
			answer = m.options[m.cursor].Value
		}

	case types.QuestionTypeMultiSelect:
		// Get all selected options
		var selected []string
		for i, opt := range m.options {
			if m.selected[i] {
				selected = append(selected, opt.Value)
			}
		}
		answer = selected

	case types.QuestionTypeBool:
		// Use cursor position (0 = Yes, 1 = No)
		answer = m.cursor == 0
	}

	// An error shown so far was about the previous answer.
	m.err = nil

	// Validate answer
	if err = m.executor.ValidateAnswer(step.Question, answer); err != nil {
		m.validationError = err.Error()
		return m, nil
	}

	// Clear validation error
	m.validationError = ""

	// Store answer
	m.executor.SetAnswer(step.Question.Variable, answer)

	return m.advance()
}

// SetContext supplies the command cancellation context to dynamic actions.
func (m *DynamicSetupModel) SetContext(ctx context.Context) { m.ctx = ctx }

// RecordUndo records the workflow's system changes for devex undo and returns
// the message that names the operation, or "" when there is nothing to undo.
func (m *DynamicSetupModel) RecordUndo() string { return m.actionExecutor.RecordUndo() }

// CompletionError reports to the setup command what failed, or that the user
// quit before the end.
func (m *DynamicSetupModel) CompletionError() error {
	stateErrors := m.executor.GetState().Errors
	errs := make([]error, 0, len(stateErrors)+1)
	for _, stepErr := range stateErrors {
		errs = append(errs, stepErr.Err)
	}
	if m.err != nil {
		errs = append(errs, m.err)
	}
	return errors.Join(errs...)
}

// CompletionReport repeats the final status of a flow that reached its end,
// because the wizard's screen is gone by then. CompletionError covers the rest.
func (m *DynamicSetupModel) CompletionReport() string {
	if !m.executor.IsComplete() {
		return ""
	}
	return m.render() + renderGnomeExtensionsLeft(m.actionExecutor.settings.DesktopEnvironments.GNOME.Extensions, m.actionExecutor.platform)
}

// executeAction runs an action with the wizard terminal released, so nothing it
// starts, such as sudo, can ask for a password on top of the wizard.
func (m *DynamicSetupModel) executeAction(step *types.SetupStep) tea.Cmd {
	var actionErr error
	return tea.Exec(&foregroundInstallation{run: func() {
		out := m.actionExecutor.out
		if out == nil {
			out = os.Stdout
		}
		message := step.Action.ProgressMessage
		if message == "" {
			message = step.Title
		}
		_, _ = fmt.Fprintln(out, message)
		actionErr = m.actionExecutor.Execute(m.ctx, step.Action, m.executor.GetState())
	}}, func(err error) tea.Msg {
		if err != nil {
			return ActionCompleteMsg{err: err}
		}
		return ActionCompleteMsg{err: actionErr}
	})
}

// resetCursor resets cursor, selection and error state for the current step
func (m *DynamicSetupModel) resetCursor() {
	m.err = nil
	m.validationError = ""
	m.optionsFailed = false
	m.cursor = 0
	m.selected = make(map[int]bool)
	m.textInput.SetValue("")
	m.options = nil
	m.scroll = scrollState{}
	step := m.executor.GetCurrentStep()
	if step == nil {
		return
	}
	m.scroll.step = step.ID
	if step.Question == nil {
		return
	}
	remembered, hasRemembered := m.executor.RememberedAnswer()
	if step.Question.Type == types.QuestionTypeText {
		// Going back to an answered question shows the answer for editing.
		if text, ok := remembered.(string); hasRemembered && ok {
			m.textInput.SetValue(text)
		}
		return
	}
	if step.Question.Type == types.QuestionTypeBool {
		if val, ok := remembered.(bool); hasRemembered && ok && !val {
			m.cursor = 1
		}
		return
	}
	options, err := m.executor.LoadOptions(step.Question)
	if err != nil {
		m.optionsFailed = true
		m.err = fmt.Errorf("failed to load options for step %q: %w", step.ID, err)
		return
	}
	m.options = options
	if !hasRemembered || !m.applyRememberedOptions(step.Question.Type, remembered) {
		m.applyOptionDefaults(step.Question.Type)
	}
	if len(m.options) > 0 {
		m.scroll.followCursor = true
	}
}

// applyRememberedOptions highlights or ticks the previously confirmed answer if
// its option(s) still exist. An empty confirmed multiselect ticks nothing.
func (m *DynamicSetupModel) applyRememberedOptions(qType types.QuestionType, remembered interface{}) bool {
	switch qType {
	case types.QuestionTypeSelect:
		want, ok := remembered.(string)
		if !ok {
			return false
		}
		for i, opt := range m.options {
			if opt.Value == want {
				m.cursor = i
				return true
			}
		}
		return false

	case types.QuestionTypeMultiSelect:
		picked, ok := remembered.([]string)
		if !ok {
			return false
		}
		if len(picked) == 0 {
			return true
		}
		wanted := make(map[string]bool, len(picked))
		for _, value := range picked {
			wanted[value] = true
		}
		firstMatch := -1
		for i, opt := range m.options {
			if wanted[opt.Value] {
				m.selected[i] = true
				if firstMatch < 0 {
					firstMatch = i
				}
			}
		}
		if firstMatch >= 0 {
			m.cursor = firstMatch
			return true
		}
		return false
	}
	return false
}

func (m *DynamicSetupModel) applyOptionDefaults(qType types.QuestionType) {
	defaultFound := false
	for i, option := range m.options {
		if !option.Default {
			continue
		}
		if !defaultFound {
			m.cursor = i
			defaultFound = true
		}
		if qType == types.QuestionTypeMultiSelect {
			m.selected[i] = true
		}
	}
}

// View shows the rendered screen in the terminal's alternate buffer.
func (m *DynamicSetupModel) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	return view
}

// render returns the current step
func (m *DynamicSetupModel) render() string {
	step := m.executor.GetCurrentStep()
	switch {
	case step == nil && m.HasErrors():
		return "Setup finished with errors.\n"
	case step == nil:
		return "Setup complete!\n"
	case m.quitting:
		return "Setup didn't finish.\n"
	}

	var s strings.Builder

	// Render step title
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("86"))
	s.WriteString(titleStyle.Render(step.Title) + "\n\n")

	// Render description if present
	if step.Description != "" {
		descStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
		s.WriteString(descStyle.Render(step.Description) + "\n\n")
	}

	// Render step content based on type
	switch step.Type {
	case types.StepTypeInfo:
		s.WriteString(m.renderInfoStep(step))
	case types.StepTypeQuestion:
		s.WriteString(m.renderQuestionStep(step))
	case types.StepTypeAction:
		s.WriteString(m.renderActionStep(step))
	}

	// Render error if present
	if m.err != nil {
		errorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("196")).Bold(true)
		s.WriteString("\n\n" + errorStyle.Render("Error: "+m.err.Error()))
	}

	// Render validation error
	if m.validationError != "" {
		errorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("208"))
		s.WriteString("\n\n" + errorStyle.Render("⚠ "+m.validationError))
	}

	// Render navigation hints
	s.WriteString("\n\n" + m.renderNavigationHints(step))

	// Render progress
	progress := m.executor.GetProgress()
	progressStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	s.WriteString("\n" + progressStyle.Render(fmt.Sprintf("Progress: %.0f%%", progress)))

	return m.scroll.fit(step.ID, s.String(), "", m.width, m.height)
}

// renderInfoStep renders an info step
func (m *DynamicSetupModel) renderInfoStep(step *types.SetupStep) string {
	if step.Info == nil {
		return ""
	}

	// Interpolate variables in message
	message, err := m.executor.InterpolateString(step.Info.Message)
	if err != nil {
		message = step.Info.Message
	}

	// Style based on info style
	var style lipgloss.Style
	switch step.Info.Style {
	case types.InfoStyleSuccess:
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("46"))
	case types.InfoStyleWarning:
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("226"))
	case types.InfoStyleError:
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("196"))
	default:
		style = lipgloss.NewStyle().Foreground(lipgloss.Color("15"))
	}

	return style.Render(message)
}

// renderQuestionStep renders a question step
func (m *DynamicSetupModel) renderQuestionStep(step *types.SetupStep) string {
	if step.Question == nil {
		return ""
	}

	var s strings.Builder

	options := m.options

	// Render prompt
	promptStyle := lipgloss.NewStyle().Bold(true)
	s.WriteString(promptStyle.Render(step.Question.Prompt) + "\n\n")

	// Render based on question type
	switch step.Question.Type {
	case types.QuestionTypeText:
		s.WriteString(m.textInput.View())

	case types.QuestionTypeSelect:
		for i, opt := range options {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + ">"
			}
			fmt.Fprintf(&s, "%s %s\n", cursor, opt.Label)
			if opt.Description != "" {
				descStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Italic(true)
				s.WriteString("  " + descStyle.Render(opt.Description) + "\n")
			}
		}

	case types.QuestionTypeMultiSelect:
		for i, opt := range options {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + ">"
			}
			checkbox := "☐"
			if m.selected[i] {
				checkbox = "☑"
			}
			fmt.Fprintf(&s, "%s %s %s\n", cursor, checkbox, opt.Label)
			if opt.Description != "" {
				descStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("241")).Italic(true)
				s.WriteString("  " + descStyle.Render(opt.Description) + "\n")
			}
		}

	case types.QuestionTypeBool:
		yesStyle := lipgloss.NewStyle()
		noStyle := lipgloss.NewStyle()
		if m.cursor == 0 {
			yesStyle = yesStyle.Bold(true).Foreground(lipgloss.Color("46"))
		}
		if m.cursor == 1 {
			noStyle = noStyle.Bold(true).Foreground(lipgloss.Color("196"))
		}
		s.WriteString(yesStyle.Render("[ Yes ]") + "  " + noStyle.Render("[ No ]"))
	}

	return s.String()
}

// renderActionStep renders an action step
func (m *DynamicSetupModel) renderActionStep(step *types.SetupStep) string {
	if step.Action == nil {
		return ""
	}

	if m.executing {
		// Show spinner and progress message
		progressMsg := step.Action.ProgressMessage
		if progressMsg == "" {
			progressMsg = "Executing..."
		}
		return m.spinner.View() + " " + progressMsg
	}

	// Show action description
	message := "Press Enter to execute action"
	if step.Description != "" {
		message = step.Description
	}

	return message
}

// renderNavigationHints renders the keys that do something on this step
func (m *DynamicSetupModel) renderNavigationHints(step *types.SetupStep) string {
	if m.executing {
		return ""
	}
	hintStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("241"))
	var hints []string

	isTextQuestion := step.Type == types.StepTypeQuestion && step.Question != nil && step.Question.Type == types.QuestionTypeText

	switch step.Type {
	case types.StepTypeQuestion:
		if len(m.options) > 1 && (step.Question.Type == types.QuestionTypeSelect || step.Question.Type == types.QuestionTypeMultiSelect) {
			hints = append(hints, "↑↓: navigate")
		}
		switch {
		case m.optionsFailed:
			hints = append(hints, "Enter: retry")
		case step.Question.Type == types.QuestionTypeText:
			hints = append(hints, "Enter: submit")
		case step.Question.Type == types.QuestionTypeSelect:
			hints = append(hints, "Enter: select")
		case step.Question.Type == types.QuestionTypeMultiSelect:
			if len(m.options) > 0 {
				hints = append(hints, "Space: toggle")
			}
			hints = append(hints, "Enter: continue")
		case step.Question.Type == types.QuestionTypeBool:
			hints = append(hints, "←→: choose", "Enter: submit")
		}
	case types.StepTypeInfo:
		hints = append(hints, "Enter: continue")
	case types.StepTypeAction:
		hints = append(hints, "Enter: execute")
	}

	if _, err := m.executor.prevStepIndex(); err == nil {
		if isTextQuestion {
			hints = append(hints, "esc: back")
		} else {
			hints = append(hints, "b: back")
		}
	}

	if isTextQuestion {
		hints = append(hints, "ctrl+c: quit")
	} else {
		hints = append(hints, "q: quit")
	}

	return hintStyle.Render(strings.Join(hints, " • "))
}

// HasErrors returns true if there were errors during setup
func (m *DynamicSetupModel) HasErrors() bool {
	return m.CompletionError() != nil
}
