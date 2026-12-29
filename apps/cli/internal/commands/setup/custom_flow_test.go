package setup

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

var _ = Describe("Custom setup flows", func() {
	const (
		number = `
  - {id: number, title: Number, type: question, question: {type: text, variable: x, prompt: "Number:"}}`
		databases = `
  - {id: databases, title: Databases, type: question, question: {type: multiselect, variable: dbs, prompt: "Databases:", options: [{label: MongoDB, value: mongodb, default: true}, {label: PG, value: pg}]}}`
		windowsOnly = `
  - {id: windows, title: Windows only, type: action, show_if: {system: {os: windows}}, action: {type: execute, params: {command: "exit 0"}}}`
		overFive = `
  - {id: guarded, title: Guarded, type: action, show_if: {variable: x, operator: greater_than, value: 5}, action: {type: execute, params: {command: "exit 0"}}}`
		action = `
  - {id: action, title: Action, type: action, action: {type: execute, params: {command: "exit 0"}}}`
		end = `
  - {id: end, title: End, type: info, info: {message: "end"}}`
		endWithBack = `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true}}`
	)

	loadFlow := func(name, flow string) *DynamicSetupModel {
		GinkgoHelper()
		path := filepath.Join(GinkgoT().TempDir(), name)
		Expect(os.WriteFile(path, []byte(flow), 0o600)).To(Succeed())
		cfg, err := config.LoadSetupConfig(path)
		Expect(err).NotTo(HaveOccurred())
		return NewDynamicSetupModel(cfg, nil, config.CrossPlatformSettings{}, platform.DetectionResult{OS: "linux"}, nil)
	}
	newModel := func(steps ...string) *DynamicSetupModel {
		GinkgoHelper()
		return loadFlow("flow.yaml", "metadata: {name: t, version: \"1.0.0\"}\nsteps:"+strings.Join(steps, ""))
	}
	// press sends keys: a named key, or text to type.
	press := func(m *DynamicSetupModel, keys ...string) tea.Cmd {
		named := map[string]tea.KeyType{"enter": tea.KeyEnter, "space": tea.KeySpace, "down": tea.KeyDown, "ctrl+c": tea.KeyCtrlC, "ctrl+u": tea.KeyCtrlU}
		var cmd tea.Cmd
		for _, key := range keys {
			msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
			if keyType, ok := named[key]; ok {
				msg = tea.KeyMsg{Type: keyType}
			}
			_, cmd = m.Update(msg)
		}
		return cmd
	}
	stepID := func(m *DynamicSetupModel) string {
		if step := m.executor.GetCurrentStep(); step != nil {
			return step.ID
		}
		return ""
	}
	footer := func(m *DynamicSetupModel) string {
		lines := strings.Split(strings.TrimSpace(m.View()), "\n")
		return lines[len(lines)-2]
	}

	Describe("a show_if that can't be evaluated (#1427)", func() {
		It("stays on the question until the answer can be compared", func() {
			m := newModel(number, overFive, end)
			press(m, "abc", "enter")
			Expect(stepID(m)).To(Equal("number"))
			Expect(m.View()).To(ContainSubstring(`answer "abc" is not a number`))
			press(m, "enter")
			Expect(stepID(m)).To(Equal("number"))
			Expect(m.executing).To(BeFalse())

			press(m, "ctrl+u", "7", "enter")
			Expect(stepID(m)).To(Equal("guarded"))
			Expect(m.View()).NotTo(ContainSubstring("not a number"))
			Expect(m.CompletionError()).NotTo(HaveOccurred())
		})

		It("stops after an action instead of offering to run it again", func() {
			m := newModel(number, action, overFive, end)
			press(m, "abc", "enter")
			Expect(stepID(m)).To(Equal("action"))
			_, cmd := m.Update(ActionCompleteMsg{})
			Expect(cmd).NotTo(BeNil())
			Expect(cmd()).To(Equal(tea.QuitMsg{}))
			Expect(m.CompletionError()).To(MatchError(ContainSubstring("not a number")))
			press(m, "enter")
			Expect(m.executing).To(BeFalse())
		})

		It("stays put when going back", func() {
			m := newModel(`
  - {id: number, title: Number, type: question, question: {type: text, variable: x, prompt: "Number:"}, navigation: {next_step: end}}`,
				overFive, endWithBack)
			press(m, "abc", "enter", "b")
			Expect(stepID(m)).To(Equal("end"))
			Expect(m.View()).To(ContainSubstring("not a number"))
		})

		It("doesn't continue past a question whose options failed to load", func() {
			m := newModel(number, `
  - {id: pick, title: Pick, type: question, question: {type: select, variable: y, prompt: "Pick:", options: [{label: One, value: one, show_if: {variable: x, operator: greater_than, value: 5}}]}, navigation: {allow_back: true}}`,
				action, end)
			press(m, "abc", "enter")
			Expect(stepID(m)).To(Equal("pick"))
			press(m, "enter")
			Expect(stepID(m)).To(Equal("pick"))
			Expect(footer(m)).To(Equal("Enter: retry • b: back • q: quit"))

			press(m, "b", "ctrl+u", "7", "enter", "enter")
			Expect(stepID(m)).To(Equal("action"))
			Expect(m.CompletionError()).NotTo(HaveOccurred())
		})
	})

	Describe("a show_if on the first step (#1430)", func() {
		It("opens on the first step to show and never goes back to a hidden one", func() {
			m := newModel(windowsOnly, endWithBack)
			Expect(stepID(m)).To(Equal("end"))
			Expect(footer(m)).NotTo(ContainSubstring("back"))
			press(m, "b")
			Expect(stepID(m)).To(Equal("end"))
		})

		It("finishes at once when no step is shown", func() {
			m := newModel(windowsOnly)
			Expect(stepID(m)).To(BeEmpty())
			Expect(m.Init()()).To(Equal(tea.QuitMsg{}))
			Expect(m.View()).To(Equal("Setup complete!\n"))
			Expect(m.CompletionError()).NotTo(HaveOccurred())
		})
	})

	DescribeTable("skips a hidden step that navigation points at (#1430)", func(navigation string) {
		m := newModel(`
  - {id: start, title: Start, type: question, question: {type: text, variable: x, prompt: "X:"}, navigation: {`+navigation+`}}`,
			action, windowsOnly, end)
		press(m, "1", "enter")
		Expect(stepID(m)).To(Equal("end"))
	},
		Entry("next_step", "next_step: windows"),
		Entry("next_step_if", "next_step_if: {x=1: windows}"),
	)

	It("skips a hidden step that prev_step points at (#1430)", func() {
		m := newModel(`
  - {id: start, title: Start, type: info, info: {message: "start"}}`, windowsOnly, `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true, prev_step: windows}}`)
		press(m, "enter")
		Expect(stepID(m)).To(Equal("end"))
		press(m, "b")
		Expect(stepID(m)).To(Equal("start"))
	})

	DescribeTable("applies validation to multiselect answers (#1428)", func(validation string, keys []string, message string) {
		m := newModel(`
  - {id: databases, title: Databases, type: question, question: {type: multiselect, variable: dbs, prompt: "Databases:", validation: {`+validation+`}, options: [{label: MongoDB, value: mongodb, default: true}, {label: PG, value: pg}]}}`,
			end)
		press(m, append(keys, "enter")...)
		if message == "" {
			Expect(stepID(m)).To(Equal("end"))
			return
		}
		Expect(stepID(m)).To(Equal("databases"))
		Expect(m.View()).To(ContainSubstring(message))
	},
		Entry("required, nothing picked", "required: true", []string{"space"}, "this field is required"),
		Entry("required, one picked", "required: true", nil, ""),
		Entry("min without required, nothing picked", "min: 1", []string{"space"}, "select at least 1 option(s)"),
		Entry("min, too few", "min: 2", nil, "select at least 2 option(s)"),
		Entry("min, enough", "min: 2", []string{"down", "space"}, ""),
		Entry("max, too many", "max: 1", []string{"down", "space"}, "select at most 1 option(s)"),
		Entry("max, few enough", "max: 1", nil, ""),
		Entry("custom message", `max: 1, message: "Only one, please"`, []string{"down", "space"}, "Only one, please"),
	)

	DescribeTable("compares whole options of a multiselect answer (#1429)", func(condition string, keys []string, shown bool) {
		m := newModel(databases, `
  - {id: conditional, title: Conditional, type: info, show_if: {variable: dbs, `+condition+`}, info: {message: "shown"}}`, end)
		press(m, append(keys, "enter")...)
		want := "end"
		if shown {
			want = "conditional"
		}
		Expect(stepID(m)).To(Equal(want))
	},
		Entry("contains part of an option", "operator: contains, value: go", nil, false),
		Entry("contains a picked option", "operator: contains, value: mongodb", nil, true),
		Entry("not_contains part of an option", "operator: not_contains, value: go", nil, true),
		Entry("not_contains a picked option", "operator: not_contains, value: mongodb", nil, false),
	)

	Describe("next_step_if (#1431)", func() {
		const rules = `{"x=1": first, "x": other, "x=2": other, "x=3": other, "x=4": other}`
		It("uses the first matching rule in the file, every time", func() {
			yamlFlow := `metadata: {name: t, version: "1.0.0"}
steps:
  - {id: number, title: Number, type: question, question: {type: text, variable: x, prompt: "X:"}, navigation: {next_step_if: ` + rules + `}}
  - {id: other, title: Other, type: info, info: {message: "other"}}
  - {id: first, title: First, type: info, info: {message: "first"}}
`
			jsonFlow := `{"metadata": {"name": "t", "version": "1.0.0"}, "steps": [
  {"id": "number", "title": "Number", "type": "question", "question": {"type": "text", "variable": "x", "prompt": "X:"},
   "navigation": {"next_step_if": {"x=1": "first", "x": "other", "x=2": "other", "x=3": "other", "x=4": "other"}}},
  {"id": "other", "title": "Other", "type": "info", "info": {"message": "other"}},
  {"id": "first", "title": "First", "type": "info", "info": {"message": "first"}}]}`
			for name, flow := range map[string]string{"flow.yaml": yamlFlow, "flow.json": jsonFlow} {
				for range 100 {
					m := loadFlow(name, flow)
					press(m, "1", "enter")
					Expect(stepID(m)).To(Equal("first"), name)
				}
			}
		})

		DescribeTable("reads multiselect answers", func(rule string, keys []string, jumps bool) {
			m := newModel(`
  - {id: databases, title: Databases, type: question, question: {type: multiselect, variable: dbs, prompt: "Databases:", options: [{label: MongoDB, value: mongodb, default: true}, {label: PG, value: pg}]}, navigation: {next_step_if: {`+rule+`: end}}}`,
				action, end)
			press(m, append(keys, "enter")...)
			want := "action"
			if jumps {
				want = "end"
			}
			Expect(stepID(m)).To(Equal(want))
		},
			Entry("variable alone, something picked", "dbs", nil, true),
			Entry("variable alone, nothing picked", "dbs", []string{"space"}, false),
			Entry("variable=value, only that option picked", "dbs=mongodb", nil, true),
			Entry("variable=value, another option picked too", "dbs=mongodb", []string{"down", "space"}, false),
		)
	})

	Describe("how the wizard ends (#1440)", func() {
		DescribeTable("reports quitting early as unfinished", func(step, key string) {
			m := newModel(step, end)
			cmd := press(m, key)
			Expect(cmd).NotTo(BeNil())
			Expect(cmd()).To(Equal(tea.QuitMsg{}))
			Expect(m.View()).To(Equal("Setup didn't finish.\n"))
			Expect(m.CompletionError()).To(MatchError(ContainSubstring("setup didn't finish")))
		},
			Entry("ctrl+c on a text question", number, "ctrl+c"),
			Entry("q on a multiselect question", databases, "q"),
			Entry("q on an action", action, "q"),
			Entry("ctrl+c on an action", action, "ctrl+c"),
			Entry("q on an info step with more to come", `
  - {id: start, title: Start, type: info, info: {message: "start"}}`, "q"),
		)

		It("says so too when quitting after a show_if error", func() {
			m := newModel(number, overFive, end)
			press(m, "abc", "enter", "ctrl+c")
			Expect(m.CompletionError()).To(MatchError(And(
				ContainSubstring("not a number"),
				ContainSubstring(`setup didn't finish: you quit at step "Number"`),
			)))
			Expect(m.CompletionReport()).To(BeEmpty())
		})

		DescribeTable("reports a flow that reached its end as complete", func(key string) {
			m := newModel(end)
			Expect(m.CompletionReport()).To(BeEmpty())
			Expect(press(m, key)()).To(Equal(tea.QuitMsg{}))
			Expect(m.View()).To(Equal("Setup complete!\n"))
			Expect(m.CompletionReport()).To(Equal("Setup complete!\n"), "stays readable after the wizard's screen closes")
			Expect(m.CompletionError()).NotTo(HaveOccurred())
		},
			Entry("enter", "enter"),
			Entry("q on the closing info step, which leaves nothing undone", "q"),
		)

		It("doesn't report a failed action as complete", func() {
			m := newModel(action, end)
			failure := errors.New("sudo password refused")
			m.Update(ActionCompleteMsg{err: failure})
			Expect(m.View()).To(Equal("Setup didn't finish.\n"))
			Expect(m.CompletionError()).To(MatchError(failure))
		})

		It("doesn't report a flow with a continued failure as complete", func() {
			m := newModel(`
  - {id: action, title: Action, type: action, action: {type: execute, on_error: continue, params: {command: "exit 0"}}}`, end)
			m.Update(ActionCompleteMsg{err: errors.New("no network")})
			press(m, "enter")
			Expect(m.View()).To(Equal("Setup finished with errors.\n"))
			Expect(m.CompletionError()).To(MatchError(ContainSubstring("no network")))
		})

		DescribeTable("offers only keys that work", func(steps []string, want string) {
			Expect(footer(newModel(steps...))).To(Equal(want))
		},
			Entry("action", []string{action, end}, "Enter: execute • q: quit"),
			Entry("back on the first step", []string{endWithBack}, "Enter: continue • q: quit"),
			Entry("one option to choose from", []string{`
  - {id: pick, title: Pick, type: question, question: {type: select, variable: y, prompt: "Pick:", options: [{label: One, value: one}]}}`}, "Enter: select • q: quit"),
			Entry("multiselect", []string{databases}, "↑↓: navigate • Space: toggle • Enter: continue • q: quit"),
		)

		It("offers no keys while an action runs", func() {
			m := newModel(action, end)
			press(m, "enter")
			Expect(m.View()).NotTo(ContainSubstring("quit"))
		})
	})
})
