package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Dynamic wizard option defaults", func() {
	BeforeEach(func() {
		original, present := os.LookupEnv("SHELL")
		DeferCleanup(func() {
			if present {
				Expect(os.Setenv("SHELL", original)).To(Succeed())
			} else {
				Expect(os.Unsetenv("SHELL")).To(Succeed())
			}
		})
	})

	shellQuestion := func() types.SetupStep {
		return types.SetupStep{
			ID: "shell", Type: types.StepTypeQuestion,
			Navigation: types.StepNavigation{AllowBack: true},
			Question: &types.Question{Type: types.QuestionTypeSelect, Variable: "selected_shell",
				OptionsSource: &types.OptionsSource{Type: types.SourceTypeSystem, SystemType: "shells"}},
		}
	}
	newModel := func(steps ...types.SetupStep) *DynamicSetupModel {
		return NewDynamicSetupModel(&types.SetupConfig{Steps: steps}, nil, config.CrossPlatformSettings{}, platform.DetectionResult{OS: "linux"}, nil)
	}
	enter := tea.KeyMsg{Type: tea.KeyEnter}

	DescribeTable("accepts the current shell on entering a question", func(shellEnv, expected string) {
		if shellEnv == "" {
			Expect(os.Unsetenv("SHELL")).To(Succeed())
		} else {
			Expect(os.Setenv("SHELL", shellEnv)).To(Succeed())
		}
		model := newModel(types.SetupStep{ID: "welcome", Type: types.StepTypeInfo}, shellQuestion())
		model.Update(enter)
		Expect(model.options[model.cursor].Value).To(Equal(expected))
		model.Update(enter)
		Expect(model.executor.GetState().Answers["selected_shell"]).To(Equal(expected))
	},
		Entry("bash", "/bin/bash", "bash"),
		Entry("zsh", "/bin/zsh", "zsh"),
		Entry("fish", "/usr/bin/fish", "fish"),
		Entry("unset", "", "bash"),
		Entry("unsupported", "/bin/dash", "bash"),
	)

	It("initializes the first question and allows navigating the loaded options", func() {
		Expect(os.Setenv("SHELL", "/bin/bash")).To(Succeed())
		model := newModel(shellQuestion())
		Expect(model.options[model.cursor].Value).To(Equal("bash"))
		model.Update(tea.KeyMsg{Type: tea.KeyDown})
		model.Update(enter)
		Expect(model.executor.GetState().Answers["selected_shell"]).To(Equal("fish"))
	})

	It("initializes defaults after an action completes", func() {
		Expect(os.Setenv("SHELL", "/usr/bin/fish")).To(Succeed())
		model := newModel(types.SetupStep{ID: "action", Type: types.StepTypeAction}, shellQuestion())
		model.Update(ActionCompleteMsg{})
		model.Update(enter)
		Expect(model.executor.GetState().Answers["selected_shell"]).To(Equal("fish"))
	})

	It("initializes defaults after a question and on navigating back", func() {
		Expect(os.Setenv("SHELL", "/bin/bash")).To(Succeed())
		first := shellQuestion()
		first.ID = "first"
		model := newModel(first, shellQuestion())
		model.Update(enter)
		Expect(model.options[model.cursor].Value).To(Equal("bash"))
		model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("first"))
		Expect(model.options[model.cursor].Value).To(Equal("bash"))
	})

	It("selects every default in a static multiselect question", func() {
		model := newModel(types.SetupStep{ID: "tools", Type: types.StepTypeQuestion,
			Question: &types.Question{Type: types.QuestionTypeMultiSelect, Variable: "tools", Options: []types.QuestionOption{
				{Value: "one"}, {Value: "two", Default: true}, {Value: "three", Default: true},
			}},
		})
		Expect(model.cursor).To(Equal(1))
		model.Update(enter)
		Expect(model.executor.GetState().Answers["tools"]).To(Equal([]string{"two", "three"}))
	})

	It("uses the first option when none is marked as default", func() {
		model := newModel(types.SetupStep{ID: "tools", Type: types.StepTypeQuestion,
			Question: &types.Question{Type: types.QuestionTypeSelect, Variable: "tool", Options: []types.QuestionOption{
				{Value: "one"}, {Value: "two"},
			}},
		})
		model.Update(enter)
		Expect(model.executor.GetState().Answers["tool"]).To(Equal("one"))
	})

	It("accepts typed text with backspace edits and uses esc to go back on text questions", func() {
		textStep := types.SetupStep{
			ID:         "git_name",
			Type:       types.StepTypeQuestion,
			Navigation: types.StepNavigation{AllowBack: true},
			Question: &types.Question{
				Type:     types.QuestionTypeText,
				Variable: "git_full_name",
				Prompt:   "Full name:",
			},
		}
		emailStep := types.SetupStep{
			ID:         "git_email",
			Type:       types.StepTypeQuestion,
			Navigation: types.StepNavigation{AllowBack: true},
			Question:   &types.Question{Type: types.QuestionTypeText, Variable: "git_email", Prompt: "Email:"},
		}
		model := newModel(types.SetupStep{ID: "welcome", Type: types.StepTypeInfo}, textStep, emailStep)
		model.Update(enter)
		Expect(model.executor.GetCurrentStep().ID).To(Equal("git_name"))

		model.Update(tea.KeyMsg{Type: tea.KeyEsc})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("welcome"))

		model.Update(enter)
		Expect(model.executor.GetCurrentStep().ID).To(Equal("git_name"))

		for _, r := range "Bob Jakqx" {
			model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
		}
		model.Update(tea.KeyMsg{Type: tea.KeyBackspace})
		model.Update(enter)

		Expect(model.executor.GetState().Answers["git_full_name"]).To(Equal("Bob Jakq"))
		Expect(model.textInput.Value()).To(BeEmpty(), "the next question starts empty")

		// Going back shows the submitted answer, and typing continues at its end.
		model.Update(tea.KeyMsg{Type: tea.KeyEsc})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("git_name"))
		model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'!'}})
		model.Update(enter)
		Expect(model.executor.GetState().Answers["git_full_name"]).To(Equal("Bob Jakq!"))
	})

	boolModel := func() *DynamicSetupModel {
		return newModel(
			types.SetupStep{
				ID:   "confirm_step",
				Type: types.StepTypeQuestion,
				Question: &types.Question{
					Type:     types.QuestionTypeBool,
					Variable: "confirm",
					Prompt:   "Continue?",
				},
			},
			types.SetupStep{ID: "done", Type: types.StepTypeInfo},
		)
	}

	DescribeTable("chooses Yes or No on bool questions with navigation keys",
		func(keys []tea.KeyMsg, expectedCursor int, expectedAnswer bool) {
			model := boolModel()
			for _, key := range keys {
				model.Update(key)
			}
			Expect(model.cursor).To(Equal(expectedCursor))
			model.Update(enter)
			Expect(model.executor.GetState().Answers["confirm"]).To(Equal(expectedAnswer))
		},
		Entry("no key", nil, 0, true),
		Entry("right", []tea.KeyMsg{{Type: tea.KeyRight}}, 1, false),
		Entry("right, left", []tea.KeyMsg{{Type: tea.KeyRight}, {Type: tea.KeyLeft}}, 0, true),
		Entry("down, down", []tea.KeyMsg{{Type: tea.KeyDown}, {Type: tea.KeyDown}}, 1, false),
		Entry("left", []tea.KeyMsg{{Type: tea.KeyLeft}}, 0, true),
		Entry("down", []tea.KeyMsg{{Type: tea.KeyDown}}, 1, false),
		Entry("down, up", []tea.KeyMsg{{Type: tea.KeyDown}, {Type: tea.KeyUp}}, 0, true),
		Entry("l", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune{'l'}}}, 1, false),
		Entry("l, h", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune{'l'}}, {Type: tea.KeyRunes, Runes: []rune{'h'}}}, 0, true),
	)

	It("moves the highlight between Yes and No in the rendered view", func() {
		prevProfile := lipgloss.ColorProfile()
		lipgloss.SetColorProfile(termenv.TrueColor)
		DeferCleanup(func() {
			lipgloss.SetColorProfile(prevProfile)
		})

		styledYes := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("46")).Render("[ Yes ]")
		styledNo := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("196")).Render("[ No ]")
		Expect(styledYes).NotTo(Equal("[ Yes ]"))
		Expect(styledNo).NotTo(Equal("[ No ]"))

		model := boolModel()
		Expect(model.View()).To(ContainSubstring(styledYes + "  [ No ]"))

		model.Update(tea.KeyMsg{Type: tea.KeyRight})
		Expect(model.View()).To(ContainSubstring("[ Yes ]  " + styledNo))
	})
})

var _ = Describe("Action step on_error handling (#1261)", func() {
	newModel := func(steps ...types.SetupStep) *DynamicSetupModel {
		return NewDynamicSetupModel(&types.SetupConfig{Steps: steps}, nil, config.CrossPlatformSettings{}, platform.DetectionResult{OS: "linux"}, nil)
	}
	actionStep := func(id, title string, onError types.ErrorBehavior, allowBack bool) types.SetupStep {
		return types.SetupStep{
			ID:         id,
			Title:      title,
			Type:       types.StepTypeAction,
			Navigation: types.StepNavigation{AllowBack: allowBack},
			Action: &types.StepAction{
				Type:    types.ActionTypeInstall,
				OnError: onError,
			},
		}
	}
	summaryStep := func(allowBack bool) types.SetupStep {
		return types.SetupStep{
			ID:         "complete",
			Title:      "Setup Complete",
			Type:       types.StepTypeInfo,
			Navigation: types.StepNavigation{AllowBack: allowBack},
			Info: &types.InfoContent{
				Message: "{{if .has_errors}}Errors:\n{{range .errors}}- {{.}}\n{{end}}{{else}}All good{{end}}",
			},
		}
	}

	It("continues past a failing action with on_error: continue, renders failures, and reports CompletionError", func() {
		model := newModel(
			actionStep("install_databases", "Installing Databases", types.ErrorBehaviorContinue, false),
			actionStep("configure_git", "Configuring Git", types.ErrorBehaviorContinue, false),
			summaryStep(false),
		)
		// Answers with the same keys must not mask template error fields.
		model.executor.SetAnswer("has_errors", false)
		model.executor.SetAnswer("errors", []string{"masked"})

		dbErr := errors.New("docker not running")
		_, cmd := model.Update(ActionCompleteMsg{err: dbErr})
		Expect(cmd).To(BeNil())
		Expect(model.quitting).To(BeFalse())
		Expect(model.executor.GetCurrentStep().ID).To(Equal("configure_git"))

		_, cmd = model.Update(ActionCompleteMsg{})
		Expect(cmd).To(BeNil())
		Expect(model.executor.GetCurrentStep().ID).To(Equal("complete"))

		view := model.View()
		Expect(view).To(ContainSubstring(`step "Installing Databases" failed: docker not running`))
		Expect(view).NotTo(ContainSubstring("All good"))
		Expect(view).NotTo(ContainSubstring("masked"))

		// Quitting from the final screen still preserves the continued failure.
		_, cmd = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
		Expect(cmd).NotTo(BeNil())
		Expect(model.quitting).To(BeTrue())
		Expect(model.HasErrors()).To(BeTrue())
		Expect(errors.Is(model.CompletionError(), dbErr)).To(BeTrue())
		Expect(model.CompletionError().Error()).To(ContainSubstring(`step "Installing Databases" failed: docker not running`))
	})

	DescribeTable("stops immediately on error when on_error is stop or empty", func(behavior types.ErrorBehavior) {
		model := newModel(
			actionStep("install_databases", "Installing Databases", behavior, false),
			summaryStep(false),
		)
		origErr := errors.New("package install failed")

		_, cmd := model.Update(ActionCompleteMsg{err: origErr})
		Expect(cmd).NotTo(BeNil())
		Expect(cmd()).To(BeAssignableToTypeOf(tea.QuitMsg{}))
		Expect(model.quitting).To(BeTrue())
		Expect(model.executor.GetCurrentStep().ID).To(Equal("install_databases"))
		Expect(model.HasErrors()).To(BeTrue())
		Expect(errors.Is(model.CompletionError(), origErr)).To(BeTrue())
		Expect(model.CompletionError().Error()).To(Equal(origErr.Error()))
	},
		Entry("stop", types.ErrorBehaviorStop),
		Entry("empty", types.ErrorBehavior("")),
	)

	It("stops on context.Canceled even when on_error is continue", func() {
		model := newModel(
			actionStep("install_databases", "Installing Databases", types.ErrorBehaviorContinue, false),
			summaryStep(false),
		)
		cancelErr := fmt.Errorf("installer interrupted: %w", context.Canceled)

		_, cmd := model.Update(ActionCompleteMsg{err: cancelErr})
		Expect(cmd).NotTo(BeNil())
		Expect(cmd()).To(BeAssignableToTypeOf(tea.QuitMsg{}))
		Expect(model.quitting).To(BeTrue())
		Expect(model.executor.GetCurrentStep().ID).To(Equal("install_databases"))
		Expect(model.HasErrors()).To(BeTrue())
		Expect(errors.Is(model.CompletionError(), context.Canceled)).To(BeTrue())
	})

	It("deduplicates repeated step failures in order and clears a step error when a rerun succeeds", func() {
		model := newModel(
			actionStep("step_a", "Step A", types.ErrorBehaviorContinue, false),
			actionStep("step_b", "Step B", types.ErrorBehaviorContinue, true),
			summaryStep(true),
		)

		errA1 := errors.New("first attempt failed")
		errA2 := errors.New("second attempt failed")
		errB := errors.New("step b failed")

		// Step A fails once, advances to Step B.
		model.Update(ActionCompleteMsg{err: errA1})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("step_b"))

		// Go back to Step A and fail again: should replace errA1, not duplicate.
		model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("step_a"))
		model.Update(ActionCompleteMsg{err: errA2})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("step_b"))
		Expect(errors.Is(model.CompletionError(), errA1)).To(BeFalse())
		Expect(errors.Is(model.CompletionError(), errA2)).To(BeTrue())

		// Step B fails too: both failures are recorded in step order.
		model.Update(ActionCompleteMsg{err: errB})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("complete"))
		view := model.View()
		idxA := strings.Index(view, `step "Step A" failed: second attempt failed`)
		idxB := strings.Index(view, `step "Step B" failed: step b failed`)
		Expect(idxA).To(BeNumerically(">=", 0))
		Expect(idxB).To(BeNumerically(">", idxA))
		Expect(strings.Count(view, `step "Step A" failed:`)).To(Equal(1))

		// Go back to Step A and succeed: Step A's failure is dropped, Step B's stays.
		model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
		model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("step_a"))
		model.Update(ActionCompleteMsg{})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("step_b"))
		Expect(errors.Is(model.CompletionError(), errA2)).To(BeFalse())
		Expect(errors.Is(model.CompletionError(), errB)).To(BeTrue())
		Expect(model.HasErrors()).To(BeTrue())

		// Re-run Step B and succeed: all recorded errors are now cleared.
		model.Update(ActionCompleteMsg{})
		Expect(model.executor.GetCurrentStep().ID).To(Equal("complete"))
		Expect(model.CompletionError()).NotTo(HaveOccurred())
		Expect(model.HasErrors()).To(BeFalse())
		Expect(model.View()).To(ContainSubstring("All good"))
	})
})
