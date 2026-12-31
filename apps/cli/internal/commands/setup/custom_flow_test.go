package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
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
		named := map[string]tea.KeyPressMsg{
			"enter": {Code: tea.KeyEnter}, "space": {Code: tea.KeySpace, Text: " "},
			"up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "left": {Code: tea.KeyLeft}, "right": {Code: tea.KeyRight},
			"esc": {Code: tea.KeyEsc}, "ctrl+c": {Code: 'c', Mod: tea.ModCtrl}, "ctrl+u": {Code: 'u', Mod: tea.ModCtrl},
		}
		var cmd tea.Cmd
		for _, key := range keys {
			if msg, ok := named[key]; ok {
				_, cmd = m.Update(msg)
				continue
			}
			for _, r := range key {
				_, cmd = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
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
		lines := strings.Split(strings.TrimSpace(ansi.Strip(m.View().Content)), "\n")
		return lines[len(lines)-2]
	}

	Describe("a show_if that can't be evaluated (#1427)", func() {
		It("stays on the question until the answer can be compared", func() {
			m := newModel(number, overFive, end)
			press(m, "abc", "enter")
			Expect(stepID(m)).To(Equal("number"))
			Expect(m.View().Content).To(ContainSubstring(`answer "abc" is not a number`))
			press(m, "enter")
			Expect(stepID(m)).To(Equal("number"))
			Expect(m.executing).To(BeFalse())

			press(m, "ctrl+u", "7", "enter")
			Expect(stepID(m)).To(Equal("guarded"))
			Expect(m.View().Content).NotTo(ContainSubstring("not a number"))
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
				overFive, `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true, prev_step: guarded}}`)
			press(m, "abc", "enter", "b")
			Expect(stepID(m)).To(Equal("end"))
			Expect(m.View().Content).To(ContainSubstring("not a number"))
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
			Expect(m.View().Content).To(Equal("Setup complete!\n"))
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
		Expect(m.View().Content).To(ContainSubstring(message))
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
			Expect(m.View().Content).To(Equal("Setup didn't finish.\n"))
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
			Expect(m.View().Content).To(Equal("Setup complete!\n"))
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
			Expect(m.View().Content).To(Equal("Setup didn't finish.\n"))
			Expect(m.CompletionError()).To(MatchError(failure))
		})

		It("doesn't report a flow with a continued failure as complete", func() {
			m := newModel(`
  - {id: action, title: Action, type: action, action: {type: execute, on_error: continue, params: {command: "exit 0"}}}`, end)
			m.Update(ActionCompleteMsg{err: errors.New("no network")})
			press(m, "enter")
			Expect(m.View().Content).To(Equal("Setup finished with errors.\n"))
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
			Expect(m.View().Content).NotTo(ContainSubstring("quit"))
		})
	})

	Describe("answers of skipped questions (#1519)", func() {
		const (
			wantDB = `
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Databases?"}}`
			pickDB = `
  - {id: db, title: DB, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: select, variable: db, prompt: "Which?", options: [{label: PG, value: pg}, {label: MySQL, value: mysql}]}, navigation: {allow_back: true}}`
			midBack = `
  - {id: mid, title: Mid, type: info, info: {message: "mid"}, navigation: {allow_back: true}}`
			installDB = `
  - {id: install, title: Install, type: action, show_if: {variable: db, operator: exists}, action: {type: execute, params: {command: "exit 0"}}}`
		)

		It("drops a skipped question's answer from conditions after going back", func() {
			m := newModel(wantDB, pickDB, midBack, installDB, end)
			press(m, "enter", "enter")
			Expect(stepID(m)).To(Equal("mid"))

			press(m, "b", "b", "right", "enter")
			Expect(stepID(m)).To(Equal("mid"))

			press(m, "enter")
			Expect(stepID(m)).To(Equal("end"))
		})

		It("drops a skipped question's answer from info.message templates", func() {
			summary := `
  - {id: summary, title: Summary, type: info, info: {message: "{{if .db}}picked:{{.db}}{{else}}none{{end}}"}, navigation: {allow_back: true}}`
			m := newModel(wantDB, pickDB, summary, end)
			press(m, "enter", "enter")
			Expect(stepID(m)).To(Equal("summary"))
			Expect(m.View().Content).To(ContainSubstring("picked:pg"))

			press(m, "b", "b", "right", "enter")
			Expect(stepID(m)).To(Equal("summary"))
			Expect(m.View().Content).To(ContainSubstring("none"))
			Expect(m.View().Content).NotTo(ContainSubstring("picked:pg"))
		})

		It("drops a skipped question's answer from action parameters", func() {
			cfgAction := `
  - {id: act, title: Act, type: action, action: {type: install, params: {install_languages: "{{.db}}"}}}`
			m := newModel(wantDB, pickDB, midBack, cfgAction, end)
			var installed []string
			m.actionExecutor.installApps = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) error {
				for _, app := range apps {
					installed = append(installed, app.Name)
				}
				return nil
			}

			press(m, "enter", "enter", "b", "b", "right", "enter", "enter")
			Expect(stepID(m)).To(Equal("act"))

			err := m.actionExecutor.Execute(context.Background(), m.executor.GetCurrentStep().Action, m.executor.GetState())
			Expect(err).To(MatchError(ContainSubstring(`selection "db" is missing`)))
			Expect(installed).To(BeEmpty())
		})

		It("offers a remembered answer when a hidden question returns, without exposing it before Enter", func() {
			pickWithOptCond := `
  - {id: db, title: DB, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: select, variable: db, prompt: "Which?", options: [{label: PG, value: pg}, {label: MySQL, value: mysql}, {label: Extra, value: extra, show_if: {variable: db, operator: exists}}]}, navigation: {allow_back: true}}`
			noteStep := `
  - {id: note, title: Note, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: note, prompt: "Note:"}, navigation: {allow_back: true}}`
			m := newModel(wantDB, pickWithOptCond, noteStep, midBack, end)

			// Round 1: want=true, db=mysql, note="saved".
			press(m, "enter", "down", "enter", "saved", "enter")
			Expect(stepID(m)).To(Equal("mid"))

			// Go back to want and turn it off; db and note are skipped.
			press(m, "b", "esc", "b", "right", "enter")
			Expect(stepID(m)).To(Equal("mid"))
			_, hasDB := m.executor.GetAnswer("db")
			Expect(hasDB).To(BeFalse())

			// Go back from mid (jumps directly to want) and turn it back on.
			press(m, "b")
			Expect(stepID(m)).To(Equal("want"))
			Expect(m.cursor).To(Equal(1)) // No was remembered.
			press(m, "left", "enter")
			Expect(stepID(m)).To(Equal("db"))

			// Before Enter on db: old answer is offered, not in state.Answers, and not visible to option show_if.
			_, hasDB = m.executor.GetAnswer("db")
			Expect(hasDB).To(BeFalse())
			Expect(m.options).To(HaveLen(2))
			Expect(m.options[m.cursor].Value).To(Equal("mysql"))

			// Confirm db -> enters note with "saved" offered, not yet in state.Answers.
			press(m, "enter")
			Expect(stepID(m)).To(Equal("note"))
			Expect(m.executor.GetState().Answers["db"]).To(Equal("mysql"))
			_, hasNote := m.executor.GetAnswer("note")
			Expect(hasNote).To(BeFalse())
			Expect(m.textInput.Value()).To(Equal("saved"))

			press(m, "enter")
			Expect(stepID(m)).To(Equal("mid"))
			Expect(m.executor.GetState().Answers["note"]).To(Equal("saved"))
		})

		It("tracks answers per step when two steps set the same variable", func() {
			m := newModel(`
  - {id: first, title: First, type: question, question: {type: text, variable: target, prompt: "First:"}}`, `
  - {id: override, title: Override, type: question, question: {type: bool, variable: use_second, prompt: "Override?"}, navigation: {allow_back: true}}`, `
  - {id: second, title: Second, type: question, show_if: {variable: use_second, operator: equals, value: true}, question: {type: text, variable: target, prompt: "Second:"}, navigation: {allow_back: true}}`, `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Loop?"}, navigation: {allow_back: true, next_step_if: {"again=true": override}}}`, `
  - {id: show, title: Show, type: info, info: {message: "target={{.target}}"}}`)

			// Round 1: first="from-first", use_second=true, second starts empty and sets "from-second", again=true -> loops to override.
			press(m, "from-first", "enter", "enter")
			Expect(stepID(m)).To(Equal("second"))
			Expect(m.textInput.Value()).To(BeEmpty())
			press(m, "from-second", "enter", "enter")
			Expect(stepID(m)).To(Equal("override"))

			// Round 2: turn off override -> second is hidden, so first's answer remains.
			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("again"))
			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("show"))
			Expect(m.executor.GetState().Answers["target"]).To(Equal("from-first"))
			Expect(m.View().Content).To(ContainSubstring("target=from-first"))
			Expect(m.View().Content).NotTo(ContainSubstring("from-second"))
		})

		It("goes back to the last visited step after a next_step jump, and respects prev_step to an unvisited step", func() {
			m := newModel(`
  - {id: start, title: Start, type: question, question: {type: text, variable: a, prompt: "A:"}, navigation: {next_step: dest}}`, `
  - {id: bypassed, title: Bypassed, type: question, question: {type: text, variable: b, prompt: "B:"}, navigation: {allow_back: true}}`, `
  - {id: dest, title: Dest, type: info, info: {message: "dest"}, navigation: {allow_back: true}}`)
			press(m, "alpha", "enter")
			Expect(stepID(m)).To(Equal("dest"))
			press(m, "b")
			Expect(stepID(m)).To(Equal("start"))

			// When prev_step names an unvisited step, keep visits to earlier steps in the file and drop the rest.
			mPrev := newModel(`
  - {id: s0, title: S0, type: question, question: {type: text, variable: a, prompt: "A:"}, navigation: {next_step: s2}}`, `
  - {id: s1, title: S1, type: question, question: {type: text, variable: b, prompt: "B:"}, navigation: {allow_back: true}}`, `
  - {id: s2, title: S2, type: question, question: {type: text, variable: c, prompt: "C:"}, navigation: {allow_back: true, prev_step: s1}}`, `
  - {id: s3, title: S3, type: info, info: {message: "a={{.a}} c={{.c}}"}, navigation: {allow_back: true}}`)
			press(mPrev, "one", "enter", "three", "enter")
			Expect(stepID(mPrev)).To(Equal("s3"))
			press(mPrev, "b", "esc")
			Expect(stepID(mPrev)).To(Equal("s1"))
			Expect(mPrev.executor.GetState().Answers["a"]).To(Equal("one"))
			_, hasC := mPrev.executor.GetAnswer("c")
			Expect(hasC).To(BeFalse())
		})

		It("drops answers hidden on a backwards next_step loop while keeping answers jumped over", func() {
			m := newModel(wantDB, pickDB, `
  - {id: kept, title: Kept, type: question, question: {type: text, variable: kept, prompt: "Kept:"}}`, `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": want}}}`,
				installDB, end)

			// Round 1: want=true, db=pg, kept="keep-me", again=true -> loops back to want.
			press(m, "enter", "enter", "keep-me", "enter", "enter")
			Expect(stepID(m)).To(Equal("want"))
			_, hasWant := m.executor.GetAnswer("want")
			Expect(hasWant).To(BeFalse())

			// Round 2: want=false -> db is hidden and loses its answer; kept is re-entered; again=false -> install is skipped.
			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("kept"))
			_, hasDB := m.executor.GetAnswer("db")
			Expect(hasDB).To(BeFalse())
			press(m, "enter", "right", "enter")
			Expect(stepID(m)).To(Equal("end"))

			// Now verify a step jumped over by next_step in a loop keeps its answer.
			mJump := newModel(`
  - {id: gate, title: Gate, type: question, question: {type: bool, variable: skip_kept, prompt: "Skip kept?"}, navigation: {next_step_if: {"skip_kept=true": again}}}`, `
  - {id: kept, title: Kept, type: question, question: {type: text, variable: kept, prompt: "Kept:"}}`, `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": gate}}}`, `
  - {id: show, title: Show, type: info, info: {message: "kept={{.kept}}"}}`)

			// Round 1: skip_kept=false, kept="stay", again=true -> jumps to gate.
			press(mJump, "right", "enter", "stay", "enter", "enter")
			Expect(stepID(mJump)).To(Equal("gate"))
			// Round 2: skip_kept=true -> jumps over kept directly to again; kept keeps "stay".
			press(mJump, "left", "enter", "right", "enter")
			Expect(stepID(mJump)).To(Equal("show"))
			Expect(mJump.View().Content).To(ContainSubstring("kept=stay"))
		})

		It("offers remembered answers for select, multiselect, and bool questions, falling back when options disappear", func() {
			m := newModel(`
  - {id: show_opt, title: ShowOpt, type: question, question: {type: bool, variable: allow_b, prompt: "Allow B?"}}`, `
  - {id: sel, title: Sel, type: question, question: {type: select, variable: sel, prompt: "Select:", options: [{label: A, value: a, default: true}, {label: B, value: b, show_if: {variable: allow_b, operator: equals, value: true}}]}, navigation: {allow_back: true}}`, `
  - {id: ms, title: MS, type: question, question: {type: multiselect, variable: ms, prompt: "Multi:", options: [{label: One, value: one, default: true}, {label: Two, value: two, show_if: {variable: allow_b, operator: equals, value: true}}]}, navigation: {allow_back: true}}`,
				endWithBack)

			// Pick allow_b=true, sel=b, ms=[two] (uncheck default one, check two).
			press(m, "enter", "down", "enter", "space", "down", "space", "enter")
			Expect(stepID(m)).To(Equal("end"))
			Expect(m.executor.GetState().Answers["sel"]).To(Equal("b"))
			Expect(m.executor.GetState().Answers["ms"]).To(Equal([]string{"two"}))

			// Go back to ms -> "two" is still ticked; pressing Enter keeps it.
			press(m, "b")
			Expect(stepID(m)).To(Equal("ms"))
			Expect(m.selected[0]).To(BeFalse())
			Expect(m.selected[1]).To(BeTrue())
			press(m, "enter")
			Expect(m.executor.GetState().Answers["ms"]).To(Equal([]string{"two"}))

			// Go back to ms, uncheck "two" to confirm an empty selection, then go back again -> nothing is ticked.
			press(m, "b", "space", "enter")
			Expect(m.executor.GetState().Answers["ms"]).To(BeEmpty())
			press(m, "b")
			Expect(m.selected).To(BeEmpty())
			press(m, "enter")
			Expect(m.executor.GetState().Answers["ms"]).To(BeEmpty())

			// Go back to sel -> "b" is highlighted; pressing Enter keeps "b".
			press(m, "b", "b")
			Expect(stepID(m)).To(Equal("sel"))
			Expect(m.options[m.cursor].Value).To(Equal("b"))
			// Now pick ms=[two] again, then hide option B/Two via allow_b=false -> both fall back to defaults.
			press(m, "enter", "down", "space", "enter")
			Expect(m.executor.GetState().Answers["ms"]).To(Equal([]string{"two"}))
			press(m, "b", "b", "b")
			Expect(stepID(m)).To(Equal("show_opt"))
			Expect(m.cursor).To(Equal(0)) // true was remembered.
			press(m, "right", "enter")    // allow_b=false hides B and Two.
			Expect(stepID(m)).To(Equal("sel"))
			Expect(m.options[m.cursor].Value).To(Equal("a")) // falls back to default A.
			press(m, "enter")
			Expect(stepID(m)).To(Equal("ms"))
			Expect(m.selected[0]).To(BeTrue()) // falls back to default One.
			// Go back to show_opt -> No (false) is remembered.
			press(m, "b", "b")
			Expect(stepID(m)).To(Equal("show_opt"))
			Expect(m.cursor).To(Equal(1))
			press(m, "enter")
			Expect(m.executor.GetState().Answers["allow_b"]).To(BeFalse())
		})

		It("evaluates prev_step guards with rewound answers", func() {
			// (a) Unvisited action whose guard reads a later answer is skipped when rewinding.
			mUnvisited := newModel(`
  - {id: start, title: Start, type: info, info: {message: "start"}}`, `
  - {id: guarded_act, title: GuardedAct, type: action, show_if: {variable: later, operator: equals, value: yes}, action: {type: execute, params: {command: "exit 0"}}}`, `
  - {id: later, title: Later, type: question, question: {type: text, variable: later, prompt: "Later:"}}`, `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true, prev_step: guarded_act}}`)
			press(mUnvisited, "enter", "yes", "enter")
			Expect(stepID(mUnvisited)).To(Equal("end"))
			press(mUnvisited, "b")
			Expect(stepID(mUnvisited)).To(Equal("start"))

			// (b) Visited target whose guard variable was overwritten later is still reached.
			mVisited := newModel(`
  - {id: mode, title: Mode, type: question, question: {type: select, variable: mode, prompt: "Mode:", options: [{label: A, value: a}, {label: B, value: b}]}}`, `
  - {id: target, title: Target, type: info, show_if: {variable: mode, operator: equals, value: a}, info: {message: "target"}}`, `
  - {id: overwrite, title: Overwrite, type: question, question: {type: select, variable: mode, prompt: "Overwrite:", options: [{label: B, value: b}, {label: A, value: a}]}}`, `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true, prev_step: target}}`)
			press(mVisited, "enter", "enter", "enter")
			Expect(stepID(mVisited)).To(Equal("end"))
			press(mVisited, "b")
			Expect(stepID(mVisited)).To(Equal("target"))

			// (c) Back is not blocked by an invalid number answered after the guarded step.
			mInvalidLater := newModel(`
  - {id: start, title: Start, type: info, info: {message: "start"}}`,
				overFive, number, `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true, prev_step: guarded}}`)
			press(mInvalidLater, "enter", "abc", "enter")
			Expect(stepID(mInvalidLater)).To(Equal("end"))
			press(mInvalidLater, "b")
			Expect(stepID(mInvalidLater)).To(Equal("start"))
			Expect(mInvalidLater.View().Content).NotTo(ContainSubstring("not a number"))
		})

		It("cuts at the first visit at or after an unvisited prev_step target", func() {
			// Visited order: start(0) -> reveal(3) -> payload(1) -> end(4).
			// Rewinding to unvisited target(2) must drop both reveal(3) and payload(1).
			m := newModel(`
  - {id: start, title: Start, type: question, question: {type: text, variable: keep, prompt: "Keep:"}, navigation: {next_step: reveal}}`, `
  - {id: payload, title: Payload, type: question, question: {type: text, variable: secret, prompt: "Secret:"}, navigation: {next_step: end}}`, `
  - {id: target, title: Target, type: info, info: {message: "keep={{.keep}} secret={{.secret}}"}}`, `
  - {id: reveal, title: Reveal, type: question, question: {type: bool, variable: revealed, prompt: "Reveal?"}, navigation: {next_step: payload}}`, `
  - {id: end, title: End, type: info, info: {message: "end"}, navigation: {allow_back: true, prev_step: target}}`)

			press(m, "kept", "enter", "enter", "leaked", "enter")
			Expect(stepID(m)).To(Equal("end"))
			Expect(m.executor.GetState().Answers["secret"]).To(Equal("leaked"))

			press(m, "b")
			Expect(stepID(m)).To(Equal("target"))
			Expect(m.executor.GetState().Answers["keep"]).To(Equal("kept"))
			_, hasSecret := m.executor.GetAnswer("secret")
			Expect(hasSecret).To(BeFalse())
			_, hasRevealed := m.executor.GetAnswer("revealed")
			Expect(hasRevealed).To(BeFalse())
		})

		It("drops a bypassed answer whose guard depends on a step later in the file", func() {
			m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step_if: {"want=true": detail, "want=false": again}}}`, `
  - {id: payload, title: Payload, type: question, show_if: {variable: detail, operator: exists}, question: {type: text, variable: payload, prompt: "Payload:"}, navigation: {next_step: again}}`, `
  - {id: detail, title: Detail, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: detail, prompt: "Detail:"}, navigation: {next_step: payload}}`, `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": want}}}`, `
  - {id: act, title: Act, type: action, show_if: {variable: payload, operator: exists}, action: {type: execute, params: {command: "exit 0"}}}`, end)
			press(m, "enter", "d", "enter", "p", "enter")
			Expect(stepID(m)).To(Equal("again"))
			Expect(m.executor.GetState().Answers).To(HaveKeyWithValue("payload", "p"))

			press(m, "enter", "right", "enter")
			Expect(stepID(m)).To(Equal("again"))
			Expect(m.executor.GetState().Answers).To(SatisfyAll(Not(HaveKey("detail")), Not(HaveKey("payload"))))
			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("end"))
		})

		It("drops a bypassed answer whose guard depends on a step skipped after the jump", func() {
			m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step_if: {"want=false": detail, "want=true": detail}}}`, `
  - {id: payload, title: Payload, type: question, show_if: {variable: detail, operator: exists}, question: {type: text, variable: payload, prompt: "Payload:"}, navigation: {next_step: again}}`, `
  - {id: detail, title: Detail, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: detail, prompt: "Detail:"}, navigation: {next_step: payload}}`, `
  - {id: again, title: Again, type: question, show_if: {variable: want, operator: exists}, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": want}}}`, end)
			press(m, "enter", "d", "enter", "p", "enter", "enter")
			Expect(stepID(m)).To(Equal("want"))

			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("again"))
			Expect(m.executor.GetState().Answers).To(SatisfyAll(Not(HaveKey("detail")), Not(HaveKey("payload"))))
		})

		Context("when a jump passes over answered questions that depend on each other", func() {
			const (
				again = `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": want}}}`
				payloadStep = `
  - {id: payload, title: Payload, type: question, show_if: {variable: detail, operator: exists}, question: {type: text, variable: payload, prompt: "Payload:"}, navigation: {next_step: again}}`
			)

			It("drops the answer that the destination's own earlier answer showed", func() {
				m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step: detail}}`, payloadStep, `
  - {id: detail, title: Detail, type: question, question: {type: select, variable: detail, prompt: "Detail:", options: [{label: A, value: a}, {label: Extra, value: extra, show_if: {variable: payload, operator: exists}}]}, navigation: {next_step: payload}}`, again, end)
				press(m, "enter", "enter", "p", "enter", "enter", "enter")
				Expect(stepID(m)).To(Equal("detail"))
				Expect(m.executor.GetState().Answers).NotTo(HaveKey("payload"))
				Expect(m.options).To(HaveLen(1))
			})

			It("doesn't stop at a guard that a dropped answer would break", func() {
				m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step: detail}}`, payloadStep, `
  - {id: detail, title: Detail, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: detail, prompt: "Detail:"}, navigation: {next_step: payload}}`, `
  - {id: number, title: Number, type: info, show_if: {variable: payload, operator: greater_than, value: 5}, info: {message: "large"}}`, again, end)
				press(m, "enter", "d", "enter", "abc", "enter", "enter")
				Expect(stepID(m)).To(Equal("want"))
				press(m, "right", "enter")
				Expect(m.err).NotTo(HaveOccurred())
				Expect(stepID(m)).To(Equal("again"))
				Expect(m.executor.GetState().Answers).NotTo(HaveKey("payload"))
			})

			DescribeTable("gives the same result in any file order", func(detailFirst bool) {
				detail := `
  - {id: detail, title: Detail, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: detail, prompt: "Detail:"}, navigation: {next_step: again}}`
				payload := `
  - {id: payload, title: Payload, type: question, show_if: {variable: detail, operator: not_exists}, question: {type: text, variable: payload, prompt: "Payload:"}, navigation: {next_step: detail}}`
				steps := []string{payload, detail}
				if detailFirst {
					steps = []string{detail, payload}
				}
				m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step_if: {"want=true": payload, "want=false": again}}}`, steps[0], steps[1], again, end)
				press(m, "enter", "p", "enter", "d", "enter", "enter", "right", "enter")
				Expect(stepID(m)).To(Equal("again"))
				Expect(m.executor.GetState().Answers).To(SatisfyAll(Not(HaveKey("detail")), HaveKeyWithValue("payload", "p")))
			},
				Entry("detail first", true),
				Entry("payload first", false),
			)

			It("keeps an answer from this round when a step skipped before is shown", func() {
				m := newModel(`
  - {id: start, title: Start, type: info, info: {message: "start"}}`, `
  - {id: prompt, title: Prompt, type: info, show_if: {variable: fresh, operator: exists}, info: {message: "prompt"}, navigation: {next_step: show}}`, `
  - {id: gate, title: Gate, type: question, question: {type: bool, variable: gate, prompt: "Gate?"}}`, `
  - {id: fresh, title: Fresh, type: question, show_if: {variable: gate, operator: equals, value: true}, question: {type: text, variable: fresh, prompt: "Fresh:"}}`, `
  - {id: gate2, title: Gate2, type: question, question: {type: bool, variable: gate, prompt: "Still?"}, navigation: {next_step: prompt}}`, `
  - {id: show, title: Show, type: info, info: {message: "fresh={{.fresh}}"}}`)
				press(m, "enter", "enter", "new", "enter", "right", "enter")
				Expect(stepID(m)).To(Equal("prompt"))
				press(m, "enter")
				Expect(stepID(m)).To(Equal("show"))
				Expect(m.View().Content).To(ContainSubstring("fresh=new"))
			})

			It("keeps an answer from this round after reaching a step from an earlier round", func() {
				m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step_if: {"want=true": anchor, "want=false": gate}}}`, `
  - {id: anchor, title: Anchor, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": want, "again=false": show}}}`, `
  - {id: gate, title: Gate, type: question, question: {type: bool, variable: gate, prompt: "Gate?"}}`, `
  - {id: fresh, title: Fresh, type: question, show_if: {variable: gate, operator: equals, value: true}, question: {type: text, variable: fresh, prompt: "Fresh:"}}`, `
  - {id: gate2, title: Gate2, type: question, question: {type: bool, variable: gate, prompt: "Still?"}, navigation: {next_step: anchor}}`, `
  - {id: show, title: Show, type: info, info: {message: "fresh={{.fresh}}"}}`)
				press(m, "enter", "enter")
				Expect(stepID(m)).To(Equal("want"))
				press(m, "right", "enter", "enter", "new", "enter", "right", "enter")
				Expect(stepID(m)).To(Equal("anchor"))
				press(m, "right", "enter")
				Expect(stepID(m)).To(Equal("show"))
				Expect(m.View().Content).To(ContainSubstring("fresh=new"))
			})

			It("drops an answer from an inner loop when an outer loop starts again", func() {
				m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step_if: {"want=true": payload, "want=false": use}}}`, `
  - {id: payload, title: Payload, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: payload, prompt: "Payload:"}}`, `
  - {id: redo, title: Redo, type: question, question: {type: bool, variable: redo, prompt: "Redo?"}, navigation: {next_step_if: {"redo=true": payload, "redo=false": restart}}}`, `
  - {id: restart, title: Restart, type: question, question: {type: bool, variable: restart, prompt: "Restart?"}, navigation: {next_step_if: {"restart=true": want, "restart=false": use}}}`, `
  - {id: use, title: Use, type: info, show_if: {variable: payload, operator: exists}, info: {message: "payload={{.payload}}"}}`, end)
				press(m, "enter", "p", "enter", "enter")
				Expect(stepID(m)).To(Equal("payload"))
				press(m, "2", "enter", "right", "enter")
				Expect(stepID(m)).To(Equal("restart"))
				Expect(m.executor.GetState().Answers).To(HaveKey("payload"))
				press(m, "enter")
				Expect(stepID(m)).To(Equal("want"))
				press(m, "right", "enter")
				Expect(stepID(m)).To(Equal("end"))
				Expect(m.executor.GetState().Answers).NotTo(HaveKey("payload"))
			})

			It("ignores a hidden question further down when asking the next one", func() {
				m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}}`, `
  - {id: extra, title: Extra, type: question, show_if: {variable: detail, operator: exists}, question: {type: text, variable: extra, prompt: "Extra:"}}`, `
  - {id: detail, title: Detail, type: question, show_if: {variable: want, operator: equals, value: true}, question: {type: text, variable: detail, prompt: "Detail:"}}`, again, end)
				press(m, "enter", "d", "enter", "enter")
				Expect(stepID(m)).To(Equal("want"))
				press(m, "right", "enter")
				Expect(stepID(m)).To(Equal("again"))
				Expect(m.executor.GetState().Answers).To(SatisfyAll(Not(HaveKey("detail")), Not(HaveKey("extra"))))
			})

			It("keeps an answer whose own guard it satisfies", func() {
				m := newModel(`
  - {id: enabled, title: Enabled, type: question, question: {type: bool, variable: enabled, prompt: "Enabled?"}, navigation: {next_step_if: {"enabled=false": last}}}`, `
  - {id: payload, title: Payload, type: question, show_if: {or: [{variable: enabled, operator: equals, value: true}, {variable: payload, operator: exists}]}, question: {type: text, variable: payload, prompt: "Payload:"}}`, `
  - {id: last, title: Last, type: question, question: {type: bool, variable: last, prompt: "Again?"}, navigation: {next_step_if: {"last=true": enabled}}}`, end)
				press(m, "enter", "p", "enter", "enter", "right", "enter")
				Expect(stepID(m)).To(Equal("last"))
				Expect(m.executor.GetState().Answers).To(HaveKeyWithValue("payload", "p"))
			})

			It("settles when two guards contradict each other", func() {
				m := newModel(`
  - {id: start, title: Start, type: question, question: {type: bool, variable: start, prompt: "Start?"}, navigation: {next_step_if: {"start=false": last}}}`, `
  - {id: a, title: A, type: question, show_if: {variable: b, operator: not_exists}, question: {type: text, variable: a, prompt: "A:"}}`, `
  - {id: b, title: B, type: question, show_if: {variable: a, operator: exists}, question: {type: text, variable: b, prompt: "B:"}}`, `
  - {id: last, title: Last, type: question, question: {type: bool, variable: last, prompt: "Again?"}, navigation: {next_step_if: {"last=true": start}}}`, end)
				press(m, "enter", "1", "enter", "2", "enter", "enter", "right", "enter")
				Expect(stepID(m)).To(Equal("last"))
				Expect(m.executor.GetState().Answers).To(SatisfyAll(HaveKeyWithValue("a", "1"), Not(HaveKey("b"))))
			})
		})

		It("doesn't show a question because of its own earlier answer", func() {
			m := newModel(`
  - {id: enabled, title: Enabled, type: question, question: {type: bool, variable: enabled, prompt: "Enabled?"}}`, `
  - {id: payload, title: Payload, type: question, show_if: {or: [{variable: enabled, operator: equals, value: true}, {variable: payload, operator: exists}]}, question: {type: text, variable: payload, prompt: "Payload:"}}`, `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": enabled}}}`, end)
			press(m, "enter", "p", "enter", "enter")
			Expect(stepID(m)).To(Equal("enabled"))

			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("again"))
			Expect(m.executor.GetState().Answers).NotTo(HaveKey("payload"))
		})

		It("drops bypassed answered steps whose show_if is false or errors on a forward jump", func() {
			// Round 1 answers payload (show_if want==true) and chained extra (show_if db exists).
			// Round 2 turns want off and jumps forward past both -> both answers drop, dependent action skipped.
			m := newModel(`
  - {id: want, title: Want, type: question, question: {type: bool, variable: want, prompt: "Want?"}, navigation: {next_step_if: {"want=false": again}}}`,
				pickDB, `
  - {id: extra, title: Extra, type: question, show_if: {variable: db, operator: exists}, question: {type: text, variable: extra, prompt: "Extra:"}}`, `
  - {id: again, title: Again, type: question, question: {type: bool, variable: again, prompt: "Again?"}, navigation: {next_step_if: {"again=true": want}}}`, `
  - {id: act, title: Act, type: action, show_if: {variable: extra, operator: exists}, action: {type: execute, params: {command: "exit 0"}}}`, end)

			// Round 1: want=true, db=pg, extra="yes", again=true -> loops to want.
			press(m, "enter", "enter", "yes", "enter", "enter")
			Expect(stepID(m)).To(Equal("want"))

			// Round 2: want=false jumps forward over db and extra -> both drop; again=false skips act -> end.
			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("again"))
			_, hasDB := m.executor.GetAnswer("db")
			Expect(hasDB).To(BeFalse())
			_, hasExtra := m.executor.GetAnswer("extra")
			Expect(hasExtra).To(BeFalse())
			press(m, "right", "enter")
			Expect(stepID(m)).To(Equal("end"))

			// Bypassed answered step whose show_if errors drops its answer without blocking the jump;
			// bypassed answered step whose show_if is true keeps its answer.
			mErr := newModel(`
  - {id: num, title: Num, type: question, question: {type: text, variable: x, prompt: "X:"}, navigation: {next_step_if: {"x=abc": dest}}}`, `
  - {id: badguard, title: BadGuard, type: question, show_if: {variable: x, operator: greater_than, value: 5}, question: {type: text, variable: dropped, prompt: "Dropped:"}}`, `
  - {id: goodguard, title: GoodGuard, type: question, show_if: {variable: x, operator: exists}, question: {type: text, variable: stayed, prompt: "Stayed:"}}`, `
  - {id: dest, title: Dest, type: question, question: {type: bool, variable: loop, prompt: "Loop?"}, navigation: {next_step_if: {"loop=true": num}}}`, `
  - {id: show, title: Show, type: info, info: {message: "dropped={{.dropped}} stayed={{.stayed}}"}}`)

			// Round 1: x=7 -> badguard="gone", goodguard="here", loop=true -> back to num.
			press(mErr, "7", "enter", "gone", "enter", "here", "enter", "enter")
			Expect(stepID(mErr)).To(Equal("num"))
			// Round 2: x=abc jumps forward over badguard (guard errors -> dropped) and goodguard (guard true -> kept).
			press(mErr, "ctrl+u", "abc", "enter")
			Expect(stepID(mErr)).To(Equal("dest"))
			_, hasDropped := mErr.executor.GetAnswer("dropped")
			Expect(hasDropped).To(BeFalse())
			Expect(mErr.executor.GetState().Answers["stayed"]).To(Equal("here"))
		})
	})

	It("shows an answer, not the system value, for a variable named like system info", func() {
		m := newModel(`
  - {id: q, title: Q, type: question, question: {type: text, variable: os, prompt: "Target OS:"}}`, `
  - {id: match, title: Match, type: info, show_if: {variable: os, operator: equals, value: plan9}, info: {message: "target={{.os}}"}}`)
		press(m, "plan9", "enter")
		Expect(stepID(m)).To(Equal("match"))
		Expect(m.View().Content).To(ContainSubstring("target=plan9"))
	})

	Describe("character length validation on text questions (#1520)", func() {
		DescribeTable("counts grapheme clusters for min and max",
			func(validation, input string, wantErr string) {
				m := newModel(`
  - {id: name, title: Name, type: question, question: {type: text, variable: x, prompt: "Name:", validation: {`+validation+`}}}`, end)
				press(m, input, "enter")
				if wantErr == "" {
					Expect(stepID(m)).To(Equal("end"))
					Expect(m.executor.GetState().Answers["x"]).To(Equal(input))
					return
				}
				Expect(stepID(m)).To(Equal("name"))
				Expect(m.View().Content).To(ContainSubstring(wantErr))
			},
			Entry("precomposed accent fits max", "max: 4", "Zo\u00eb!", ""),
			Entry("decomposed accent fits max", "max: 4", "Zoe\u0308!", ""),
			Entry("non-Latin fits max", "max: 4", "日本語!", ""),
			Entry("precomposed accent exceeds max", "max: 4", "Zo\u00eb!!", "maximum length is 4 characters"),
			Entry("decomposed accent exceeds max", "max: 4", "Zoe\u0308!!", "maximum length is 4 characters"),
			Entry("precomposed accent meets min", "min: 4", "Zo\u00eb!", ""),
			Entry("decomposed accent meets min", "min: 4", "Zoe\u0308!", ""),
			Entry("non-Latin below min rejected despite >=4 bytes", "min: 4", "日本語", "minimum length is 4 characters"),
			Entry("decomposed accent below min rejected despite >=4 bytes", "min: 4", "Zoe\u0308", "minimum length is 4 characters"),
		)
	})
})
