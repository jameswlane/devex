package config_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("SetupConfigLoader action on_error validation (#1261)", func() {
	writeSetupYAML := func(onError string) string {
		onErrorLine := ""
		if onError != "" {
			onErrorLine = fmt.Sprintf("      on_error: %s\n", onError)
		}
		yaml := fmt.Sprintf(`metadata:
  name: "Test Setup"
  version: "1.0.0"
steps:
  - id: install_tools
    title: "Install Tools"
    type: action
    action:
      type: install
%s      params:
        install_languages: "Go"
`, onErrorLine)
		path := filepath.Join(GinkgoT().TempDir(), "setup.yaml")
		Expect(os.WriteFile(path, []byte(yaml), 0o600)).To(Succeed())
		return path
	}

	DescribeTable("validates action on_error values", func(value string, wantValid bool, wantBehavior types.ErrorBehavior) {
		cfg, err := config.LoadSetupConfig(writeSetupYAML(value))
		if wantValid {
			Expect(err).NotTo(HaveOccurred())
			Expect(cfg.Steps).To(HaveLen(1))
			Expect(cfg.Steps[0].Action.OnError).To(Equal(wantBehavior))
			return
		}

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("install_tools"))
		Expect(err.Error()).To(ContainSubstring(value))
		Expect(err.Error()).To(ContainSubstring("stop"))
		Expect(err.Error()).To(ContainSubstring("continue"))
	},
		Entry("omitted defaults to stop", "", true, types.ErrorBehaviorStop),
		Entry("stop is accepted", "stop", true, types.ErrorBehaviorStop),
		Entry("continue is accepted", "continue", true, types.ErrorBehaviorContinue),
		Entry("retry is rejected", "retry", false, types.ErrorBehavior("")),
		Entry("skip is rejected", "skip", false, types.ErrorBehavior("")),
		Entry("typo is rejected", "contniue", false, types.ErrorBehavior("")),
	)
})

var _ = Describe("SetupConfigLoader strict loading (#1262)", func() {
	writeSetupFile := func(name, content string) string {
		path := filepath.Join(GinkgoT().TempDir(), name)
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}

	withStep := func(stepYAML string) string {
		return "metadata:\n  name: \"Test Setup\"\n  version: \"1.0.0\"\nsteps:\n" + stepYAML
	}

	DescribeTable("rejects invalid setup configs", func(filename, content string, wantSubstrings []string) {
		_, err := config.LoadSetupConfig(writeSetupFile(filename, content))
		Expect(err).To(HaveOccurred())
		for _, sub := range wantSubstrings {
			Expect(err.Error()).To(ContainSubstring(sub))
		}
	},
		Entry("unknown key in show_if (has_value)", "setup.yaml", withStep(`  - id: ask_more
    title: "Ask More"
    type: info
    show_if:
      has_value: never_asked
    info:
      message: "hi"
`), []string{"(YAML)", "line 9", "has_value"}),

		Entry("mistyped step key", "setup.yaml", withStep(`  - id: welcome
    title: "Welcome"
    type: info
    skipable: true
    info:
      message: "hi"
`), []string{"(YAML)", "line 8", "skipable"}),

		Entry("null show_if on step", "setup.yaml", withStep(`  - id: hidden_step
    title: "Hidden Step"
    type: info
    show_if:
      # variable: foo
    info:
      message: "hi"
`), []string{"hidden_step", "show_if", "line 8", "empty"}),

		Entry("null or next to a system condition", "setup.yaml", withStep(`  - id: null_or
    title: "Null Or"
    type: info
    show_if:
      system:
        os: linux
      or:
        # - variable: foo
    info:
      message: "hi"
`), []string{"null_or", "show_if.or", "line 11", "empty"}),

		Entry("empty show_if mapping", "setup.yaml", withStep(`  - id: empty_cond
    title: "Empty Condition"
    type: info
    show_if: {}
    info:
      message: "hi"
`), []string{"empty_cond", "show_if", "empty"}),

		Entry("system mixed with or", "setup.yaml", withStep(`  - id: mixed_sys_or
    title: "Mixed"
    type: info
    show_if:
      system:
        os: linux
      or:
        - variable: foo
          operator: exists
    info:
      message: "hi"
`), []string{"mixed_sys_or", "show_if", "or", "system", "and"}),

		Entry("variable mixed with system", "setup.yaml", withStep(`  - id: mixed_var_sys
    title: "Mixed"
    type: info
    show_if:
      variable: foo
      operator: exists
      system:
        os: linux
    info:
      message: "hi"
`), []string{"mixed_var_sys", "show_if", "system", "variable", "and"}),

		Entry("operator without variable", "setup.yaml", withStep(`  - id: missing_var
    title: "Missing Var"
    type: info
    show_if:
      operator: equals
      value: "yes"
    info:
      message: "hi"
`), []string{"missing_var", "show_if", "variable"}),

		Entry("unknown operator on step", "setup.yaml", withStep(`  - id: bad_op
    title: "Bad Operator"
    type: info
    show_if:
      variable: selected_shell
      operator: exsits
    info:
      message: "hi"
`), []string{"bad_op", "show_if", `"exsits"`, "equals", "exists"}),

		Entry("missing operator nested under and/not", "setup.yaml", withStep(`  - id: nested_missing_op
    title: "Nested Missing Operator"
    type: info
    show_if:
      and:
        - not:
            variable: skip_shell
    info:
      message: "hi"
`), []string{"nested_missing_op", "show_if", "and[0]", "not", "operator is required", "equals", "not_matches"}),

		Entry("unknown operator on question option", "setup.yaml", withStep(`  - id: pick_shell
    title: "Pick Shell"
    type: question
    question:
      type: select
      variable: shell
      prompt: "Pick:"
      options:
        - label: "Bash"
          value: "bash"
        - label: "Zsh"
          value: "zsh"
          show_if:
            variable: os_name
            operator: eq
            value: linux
`), []string{"pick_shell", "question.options[1].show_if", `"eq"`, "equals", "not_equals"}),

		Entry("empty or list", "setup.yaml", withStep(`  - id: empty_or
    title: "Empty Or"
    type: info
    show_if:
      or: []
    info:
      message: "hi"
`), []string{"empty_or", "show_if", "or", "empty"}),

		Entry("null item in or list", "setup.yaml", withStep(`  - id: null_or_item
    title: "Null Or Item"
    type: info
    show_if:
      or:
        - system:
            os: linux
        - null
    info:
      message: "hi"
`), []string{"null_or_item", "show_if", "or[1]", "empty"}),

		Entry("empty condition nested in and/not", "setup.yaml", withStep(`  - id: nested_empty
    title: "Nested Empty"
    type: info
    show_if:
      and:
        - not: {}
    info:
      message: "hi"
`), []string{"nested_empty", "show_if", "and[0]", "not", "empty"}),

		Entry("empty system condition", "setup.yaml", withStep(`  - id: empty_sys
    title: "Empty System"
    type: info
    show_if:
      system: {}
    info:
      message: "hi"
`), []string{"empty_sys", "show_if", "system", "empty"}),

		Entry("bad show_if on question option", "setup.yaml", withStep(`  - id: pick_tool
    title: "Pick Tool"
    type: question
    question:
      type: select
      variable: tool
      prompt: "Pick:"
      options:
        - label: "A"
          value: "a"
        - label: "B"
          value: "b"
          show_if: {}
`), []string{"pick_tool", "question.options[1].show_if", "empty"}),

		Entry("null show_if on question option", "setup.yaml", withStep(`  - id: pick_tool_null
    title: "Pick Tool"
    type: question
    question:
      type: select
      variable: tool
      prompt: "Pick:"
      options:
        - label: "A"
          value: "a"
          show_if:
`), []string{"pick_tool_null", "question.options[0].show_if", "line 15", "empty"}),

		Entry("plugin action with no params", "setup.yaml", withStep(`  - id: run_plugin
    title: "Run Plugin"
    type: action
    action:
      type: plugin
`), []string{"run_plugin", "plugin_name"}),

		Entry("plugin action without plugin_name", "setup.yaml", withStep(`  - id: run_plugin
    title: "Run Plugin"
    type: action
    action:
      type: plugin
      params:
        command: setup
`), []string{"run_plugin", "plugin_name"}),

		Entry("plugin action with empty plugin_name", "setup.yaml", withStep(`  - id: run_plugin
    title: "Run Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: ""
`), []string{"run_plugin", "plugin_name"}),

		Entry("unknown key in json file with line", "setup.json", `{
  "metadata": { "name": "Test Setup", "version": "1.0.0" },
  "steps": [
    {
      "id": "ask_more",
      "title": "Ask More",
      "type": "info",
      "show_if": {
        "has_value": "never_asked"
      },
      "info": { "message": "hi" }
    }
  ]
}
`, []string{"(JSON)", "line 9", "has_value"}),

		Entry("unsupported on_error in json file (#1358)", "setup.json", `{
  "metadata": { "name": "Test Setup", "version": "1.0.0" },
  "steps": [
    { "id": "tools", "title": "Tools", "type": "action", "action": { "type": "install", "on_error": "retry" } }
  ]
}
`, []string{"step tools", "on_error", "retry"}),

		Entry("empty yaml file still reports metadata.name required", "setup.yaml", "", []string{"metadata.name is required"}),
	)

	DescribeTable("accepts valid setup configs", func(filename, content string, check func(*types.SetupConfig)) {
		cfg, err := config.LoadSetupConfig(writeSetupFile(filename, content))
		Expect(err).NotTo(HaveOccurred())
		if check != nil {
			check(cfg)
		}
	},
		Entry("nested and/or/not/system/variable conditions", "setup.yaml", withStep(`  - id: complex_cond
    title: "Complex"
    type: info
    show_if:
      and:
        - system:
            os: linux
        - or:
            - variable: selected_shell
              operator: equals
              value: zsh
            - not:
                variable: skip_shell
                operator: exists
                value: null
    info:
      message: "ok"
`), func(cfg *types.SetupConfig) {
			Expect(cfg.Steps).To(HaveLen(1))
			Expect(cfg.Steps[0].ShowIf).NotTo(BeNil())
			Expect(cfg.Steps[0].ShowIf.And).To(HaveLen(2))
		}),

		Entry("plugin action with plugin_name", "setup.yaml", withStep(`  - id: configure_git
    title: "Configure Git"
    type: action
    action:
      type: plugin
      params:
        plugin_name: tool-git
`), func(cfg *types.SetupConfig) {
			Expect(cfg.Steps).To(HaveLen(1))
			Expect(cfg.Steps[0].Action.Params["plugin_name"]).To(Equal("tool-git"))
		}),

		Entry("json flow decodes show_if and preserves json string escapes", "setup.json", `{
  "metadata": { "name": "JSON Setup", "version": "1.0.0" },
  "steps": [
    {
      "id": "welcome",
      "title": "Welcome",
      "type": "info",
      "show_if": {
        "variable": "env_ready",
        "operator": "equals",
        "value": "yes"
      },
      "info": {
        "message": "visit https:\/\/devex.sh \ud83d\ude00"
      }
    }
  ]
}
`, func(cfg *types.SetupConfig) {
			Expect(cfg.Steps).To(HaveLen(1))
			step := cfg.Steps[0]
			Expect(step.ShowIf).NotTo(BeNil())
			Expect(step.ShowIf.Variable).To(Equal("env_ready"))
			Expect(step.ShowIf.Operator).To(Equal(types.OperatorEquals))
			Expect(step.ShowIf.Value).To(Equal("yes"))
			Expect(step.Info.Message).To(Equal("visit https://devex.sh 😀"))
		}),
	)

	It("accepts every supported condition operator", func() {
		allOps := []types.ConditionOperator{
			types.OperatorEquals,
			types.OperatorNotEquals,
			types.OperatorContains,
			types.OperatorNotContains,
			types.OperatorExists,
			types.OperatorNotExists,
			types.OperatorGreaterThan,
			types.OperatorLessThan,
			types.OperatorMatches,
			types.OperatorNotMatches,
		}
		for _, op := range allOps {
			content := withStep(fmt.Sprintf(`  - id: check_op
    title: "Check Operator"
    type: info
    show_if:
      variable: answer
      operator: %s
      value: "1"
    info:
      message: "ok"
`, op))
			cfg, err := config.LoadSetupConfig(writeSetupFile("setup.yaml", content))
			Expect(err).NotTo(HaveOccurred(), "operator %q should load", op)
			Expect(cfg.Steps).To(HaveLen(1))
			Expect(cfg.Steps[0].ShowIf.Operator).To(Equal(op))
		}
	})

	It("loads the shipped config/setup.yaml", func() {
		cfg, err := config.LoadSetupConfig(filepath.Join("..", "..", "config", "setup.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Steps).NotTo(BeEmpty())
	})
})

var _ = Describe("SetupConfigLoader full validation (#1388)", func() {
	writeSetupFile := func(content string) string {
		path := filepath.Join(GinkgoT().TempDir(), "setup.yaml")
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}

	withSteps := func(stepsYAML string) string {
		return "metadata:\n  name: \"Test Setup\"\n  version: \"1.0.0\"\nsteps:\n" + stepsYAML
	}

	DescribeTable("rejects invalid conditions, templates, options_source, navigation, validation, and action params on load",
		func(stepsYAML string, wantSubstrings []string) {
			_, err := config.LoadSetupConfig(writeSetupFile(withSteps(stepsYAML)))
			Expect(err).To(HaveOccurred())
			for _, sub := range wantSubstrings {
				Expect(err.Error()).To(ContainSubstring(sub))
			}
		},
		Entry("invalid matches regex on step show_if", `  - id: bad_re
    title: "Bad Regex"
    type: info
    show_if:
      variable: x
      operator: matches
      value: "["
    info:
      message: "hi"
`, []string{"bad_re", "show_if", "regex"}),

		Entry("invalid not_matches regex nested under and/not", `  - id: nested_re
    title: "Nested Regex"
    type: info
    show_if:
      and:
        - not:
            variable: x
            operator: not_matches
            value: "(unclosed"
    info:
      message: "hi"
`, []string{"nested_re", "show_if", "and[0]", "not", "regex"}),

		Entry("invalid matches regex on question option show_if", `  - id: opt_re
    title: "Option Regex"
    type: question
    question:
      type: select
      variable: choice
      prompt: "Pick:"
      options:
        - label: "A"
          value: "a"
        - label: "B"
          value: "b"
          show_if:
            variable: x
            operator: matches
            value: "["
`, []string{"opt_re", "question.options[1].show_if", "regex"}),

		Entry("missing value for matches", `  - id: missing_re
    title: "Missing Regex"
    type: info
    show_if:
      variable: x
      operator: matches
    info:
      message: "hi"
`, []string{"missing_re", "show_if", "value is required"}),

		Entry("mapping value for not_matches", `  - id: map_re
    title: "Map Regex"
    type: info
    show_if:
      variable: x
      operator: not_matches
      value: {a: b}
    info:
      message: "hi"
`, []string{"map_re", "show_if", "not a mapping"}),

		Entry("non-numeric string 8GB for greater_than", `  - id: bad_num_unit
    title: "Bad Num"
    type: info
    show_if:
      variable: mem
      operator: greater_than
      value: "8GB"
    info:
      message: "hi"
`, []string{"bad_num_unit", "show_if", "must be a number"}),

		Entry("version string 1.2.3 for less_than", `  - id: bad_num_ver
    title: "Bad Ver"
    type: info
    show_if:
      variable: ver
      operator: less_than
      value: "1.2.3"
    info:
      message: "hi"
`, []string{"bad_num_ver", "show_if", "must be a number"}),

		Entry("empty string for greater_than", `  - id: empty_num
    title: "Empty Num"
    type: info
    show_if:
      variable: n
      operator: greater_than
      value: ""
    info:
      message: "hi"
`, []string{"empty_num", "show_if", "must be a number"}),

		Entry("NaN string for greater_than", `  - id: nan_str
    title: "NaN"
    type: info
    show_if:
      variable: n
      operator: greater_than
      value: "NaN"
    info:
      message: "hi"
`, []string{"nan_str", "show_if", "must be a number"}),

		Entry("YAML .inf for less_than", `  - id: inf_yaml
    title: "Inf"
    type: info
    show_if:
      variable: n
      operator: less_than
      value: .inf
    info:
      message: "hi"
`, []string{"inf_yaml", "show_if", "must be a number"}),

		Entry("bool value for greater_than", `  - id: bool_num
    title: "Bool Num"
    type: info
    show_if:
      variable: n
      operator: greater_than
      value: true
    info:
      message: "hi"
`, []string{"bool_num", "show_if", "must be a number"}),

		Entry("list value for less_than", `  - id: list_num
    title: "List Num"
    type: info
    show_if:
      variable: n
      operator: less_than
      value: [1, 2]
    info:
      message: "hi"
`, []string{"list_num", "show_if", "must be a number"}),

		Entry("missing value for greater_than", `  - id: nil_num
    title: "Nil Num"
    type: info
    show_if:
      variable: n
      operator: greater_than
    info:
      message: "hi"
`, []string{"nil_num", "show_if", "value is required"}),

		Entry("greater_than on bool question variable", `  - id: ask_bool
    title: "Confirm"
    type: question
    question:
      type: bool
      variable: enable_feature
      prompt: "Enable?"
  - id: check_bool
    title: "Check"
    type: info
    show_if:
      variable: enable_feature
      operator: greater_than
      value: 1
    info:
      message: "ok"
`, []string{"check_bool", "show_if", "enable_feature", "cannot be a number"}),

		Entry("less_than on multiselect question variable", `  - id: ask_multi
    title: "Pick"
    type: question
    question:
      type: multiselect
      variable: picked
      prompt: "Pick:"
      options:
        - label: "1"
          value: "1"
  - id: check_multi
    title: "Check"
    type: info
    show_if:
      variable: picked
      operator: less_than
      value: 5
    info:
      message: "ok"
`, []string{"check_multi", "show_if", "picked", "cannot be a number"}),

		Entry("greater_than on select with only non-numeric static options", `  - id: ask_shell
    title: "Shell"
    type: question
    question:
      type: select
      variable: shell
      prompt: "Shell:"
      options:
        - label: "Bash"
          value: "bash"
        - label: "Zsh"
          value: "zsh"
  - id: check_shell
    title: "Check"
    type: info
    show_if:
      variable: shell
      operator: greater_than
      value: 1
    info:
      message: "ok"
`, []string{"check_shell", "show_if", "shell", "cannot be a number"}),

		Entry("greater_than on system variable os", `  - id: check_os
    title: "Check OS"
    type: info
    show_if:
      variable: os
      operator: greater_than
      value: 1
    info:
      message: "ok"
`, []string{"check_os", "show_if", "os", "cannot be a number"}),

		Entry("next_step_if with missing targets, first rule in the file first", `  - id: start
    title: "Start"
    type: info
    info:
      message: "hi"
    navigation:
      next_step_if:
        z_cond: missing_z
        a_cond: missing_a
`, []string{"start", "next_step_if", "'z_cond'", "'missing_z'"}),

		Entry("next_step_if that is not a mapping", `  - id: start
    title: "Start"
    type: info
    info:
      message: "hi"
    navigation:
      next_step_if: [start]
`, []string{"next_step_if must be a mapping", "line"}),

		Entry("next_step_if with the same rule twice", `  - id: start
    title: "Start"
    type: info
    info:
      message: "hi"
    navigation:
      next_step_if:
        x: start
        x: start
`, []string{"\"x\" already defined", "line"}),

		Entry("invalid question.validation.pattern", `  - id: email
    title: "Email"
    type: question
    question:
      type: text
      variable: email
      prompt: "Email:"
      validation:
        pattern: "[invalid"
`, []string{"email", "question.validation.pattern"}),

		Entry("question.validation min greater than max", `  - id: name
    title: "Name"
    type: question
    question:
      type: text
      variable: name
      prompt: "Name:"
      validation:
        min: 10
        max: 5
`, []string{"name", "question.validation", "min (10)", "max (5)"}),

		Entry("question.validation max that no answer can meet", `  - id: name
    title: "Name"
    type: question
    question:
      type: text
      variable: name
      prompt: "Name:"
      validation:
        required: true
        max: -1
`, []string{"name", "question.validation", "max (-1)"}),

		Entry("second YAML document", `  - id: hi
    title: "Hi"
    type: info
    info:
      message: "hi"
---
steps:
  - id: typo
`, []string{"only one document"}),

		Entry("options_source type static gives no options", `  - id: pick
    title: "Pick"
    type: question
    question:
      type: select
      variable: x
      prompt: "Pick:"
      options_source:
        type: static
`, []string{"pick", "provides no options", "config", "system"}),

		Entry("options_source type plugin gives no options", `  - id: pick
    title: "Pick"
    type: question
    question:
      type: multiselect
      variable: x
      prompt: "Pick:"
      options_source:
        type: plugin
`, []string{"pick", "provides no options", "config", "system"}),

		Entry("options_source config unknown transform", `  - id: pick
    title: "Pick"
    type: question
    question:
      type: select
      variable: x
      prompt: "Pick:"
      options_source:
        type: config
        transform: bogus
`, []string{"pick", "bogus", "get_language_names", "get_theme_names", "filter_by_platform", "load_directory"}),

		Entry("options_source load_directory without path", `  - id: pick
    title: "Pick"
    type: question
    question:
      type: select
      variable: x
      prompt: "Pick:"
      options_source:
        type: config
        transform: load_directory
`, []string{"pick", "options_source.path", "load_directory"}),

		Entry("options_source system unknown system_type", `  - id: pick
    title: "Pick"
    type: question
    question:
      type: select
      variable: x
      prompt: "Pick:"
      options_source:
        type: system
        system_type: editors
`, []string{"pick", "editors", "shells", "desktop_environments"}),

		Entry("invalid info.message template", `  - id: summary
    title: "Summary"
    type: info
    info:
      message: "Hello {{if .name}}unclosed"
`, []string{"summary", "info.message", "invalid template"}),

		Entry("info.message calling a template nothing defines", `  - id: summary
    title: "Summary"
    type: info
    info:
      message: '{{if .name}}{{ template "missing" . }}{{end}}'
`, []string{"summary", "info.message", `template "missing" is not defined`}),

		Entry("info.message calling a template with an empty name", `  - id: summary
    title: "Summary"
    type: info
    info:
      message: '{{template "" .}}'
`, []string{"summary", "info.message", `template "" is not defined`}),

		Entry("text question with an unknown options_source", `  - id: name
    title: "Name"
    type: question
    question:
      type: text
      variable: name
      prompt: "Name:"
      options_source:
        type: system
        system_type: bogus
`, []string{"name", "options_source.system_type", "bogus"}),

		Entry("plugin name that no plugin can have", `  - id: plug
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "bad name"
`, []string{"plug", "params.plugin_name", "bad name"}),

		Entry("plugin setting that JSON can't hold", `  - id: plug
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-git"
        config_mapping:
          limit: .inf
`, []string{"plug", "config_mapping.limit", "unsupported value"}),

		Entry("install action with unknown param", `  - id: inst
    title: "Install"
    type: action
    action:
      type: install
      params:
        tools: "Docker"
`, []string{"inst", `"tools"`, "install_languages", "install_databases", "install_desktop_apps"}),

		Entry("install action with multiple install_* params", `  - id: inst
    title: "Install"
    type: action
    action:
      type: install
      params:
        install_languages: "Go"
        install_databases: "postgresql"
`, []string{"inst", "exactly one"}),

		Entry("install action referencing unknown variable", `  - id: inst
    title: "Install"
    type: action
    action:
      type: install
      params:
        install_languages: "{{.missing_langs}}"
`, []string{"inst", "missing_langs"}),

		Entry("install action referencing bool question", `  - id: ask
    title: "Ask"
    type: question
    question:
      type: bool
      variable: want_go
      prompt: "Go?"
  - id: inst
    title: "Install"
    type: action
    action:
      type: install
      params:
        install_languages: "{{.want_go}}"
`, []string{"inst", "bool", "want_go"}),

		Entry("install action with malformed template reference", `  - id: ask
    title: "Ask"
    type: question
    question:
      type: text
      variable: langs
      prompt: "Langs:"
  - id: inst
    title: "Install"
    type: action
    action:
      type: install
      params:
        install_languages: "{{langs}}"
`, []string{"inst", "{{.variable}}"}),

		Entry("configure action with both configure_shell and configure_git", `  - id: cfg
    title: "Configure"
    type: action
    action:
      type: configure
      params:
        configure_shell: "zsh"
        configure_git: true
`, []string{"cfg", "exactly one"}),

		Entry("configure_git non-bool", `  - id: cfg
    title: "Configure"
    type: action
    action:
      type: configure
      params:
        configure_git: "yes"
`, []string{"cfg", "configure_git", "true or false"}),

		Entry("configure_shell referencing multiselect question", `  - id: ask
    title: "Shells"
    type: question
    question:
      type: multiselect
      variable: shells
      prompt: "Shells:"
      options:
        - label: "zsh"
          value: "zsh"
  - id: cfg
    title: "Configure"
    type: action
    action:
      type: configure
      params:
        configure_shell: "{{.shells}}"
`, []string{"cfg", "configure_shell", "multiselect"}),

		Entry("configure_shell with malformed template reference", `  - id: cfg
    title: "Configure"
    type: action
    action:
      type: configure
      params:
        configure_shell: "shell={{.selected_shell}}"
`, []string{"cfg", "{{.variable}}"}),

		Entry("execute action missing command", `  - id: exec
    title: "Run"
    type: action
    action:
      type: execute
      params: {}
`, []string{"exec", "params.command"}),

		Entry("execute action unknown param", `  - id: exec
    title: "Run"
    type: action
    action:
      type: execute
      params:
        command: "echo hi"
        shell: "bash"
`, []string{"exec", `"shell"`, "command"}),

		Entry("plugin action unknown param", `  - id: plug
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-git"
        detect_platform: true
`, []string{"plug", `"detect_platform"`, "plugin_name", "command", "config_mapping"}),

		Entry("plugin action config_mapping referencing unknown variable", `  - id: plug
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-git"
        config_mapping:
          email: "{{missing_email}}"
`, []string{"plug", "config_mapping.email", "missing_email"}),

		Entry("plugin action config_mapping using dot syntax", `  - id: ask
    title: "Email"
    type: question
    question:
      type: text
      variable: git_email
      prompt: "Email:"
  - id: plug
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-git"
        config_mapping:
          email: "{{.git_email}}"
`, []string{"plug", "config_mapping.email", "without a dot"}),

		Entry("plugin action config_mapping string referencing unknown variable", `  - id: plug
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-git"
        config_mapping: unknown_var
`, []string{"plug", "config_mapping", "unknown_var"}),
	)

	DescribeTable("accepts valid numeric variables, options_source, templates, and action params",
		func(stepsYAML string) {
			_, err := config.LoadSetupConfig(writeSetupFile(withSteps(stepsYAML)))
			Expect(err).NotTo(HaveOccurred())
		},
		Entry("greater_than on text question with string number", `  - id: ask
    title: "Port"
    type: question
    question:
      type: text
      variable: port
      prompt: "Port:"
  - id: check
    title: "Check"
    type: info
    show_if:
      variable: port
      operator: greater_than
      value: "1024"
    info:
      message: "ok"
`),
		Entry("greater_than on select with numeric option", `  - id: ask
    title: "Count"
    type: question
    question:
      type: select
      variable: workers
      prompt: "Workers:"
      options:
        - label: "Auto"
          value: "auto"
        - label: "Four"
          value: "4"
  - id: check
    title: "Check"
    type: info
    show_if:
      variable: workers
      operator: greater_than
      value: 2
    info:
      message: "ok"
`),
		Entry("greater_than on select whose options start with a number", `  - id: ask
    title: "Memory"
    type: question
    question:
      type: select
      variable: memory
      prompt: "Memory:"
      options:
        - label: "8 GB"
          value: "8GB"
        - label: "16 GB"
          value: "16GB"
  - id: check
    title: "Check"
    type: info
    show_if:
      variable: memory
      operator: greater_than
      value: 10
    info:
      message: "ok"
`),
		Entry("greater_than on select with options_source", `  - id: ask
    title: "Dynamic"
    type: question
    question:
      type: select
      variable: choice
      prompt: "Choice:"
      options_source:
        type: system
        system_type: shells
  - id: check
    title: "Check"
    type: info
    show_if:
      variable: choice
      operator: less_than
      value: 10
    info:
      message: "ok"
`),
		Entry("greater_than on unset non-system variable", `  - id: check
    title: "Check"
    type: info
    show_if:
      variable: custom_metric
      operator: greater_than
      value: 18446744073709551615
    info:
      message: "ok"
`),
		Entry("matches with an unquoted character class, which YAML reads as a list", `  - id: check
    title: "Check"
    type: info
    show_if:
      variable: a
      operator: matches
      value: [0-9]
    info:
      message: '{{define "name"}}{{.a}}{{end}}{{template "name" .}}{{/* {{template "missing"}} */}}'
`),
		Entry("nothing after a closing document line", `  - id: hi
    title: "Hi"
    type: info
    info:
      message: "hi"
---
`),
		Entry("matches with scalar number and bool", `  - id: check
    title: "Check"
    type: info
    show_if:
      and:
        - variable: a
          operator: matches
          value: 42
        - variable: b
          operator: not_matches
          value: true
    info:
      message: "ok"
`),
		Entry("all valid action types and config_mapping forms", `  - id: q_lang
    title: "Lang"
    type: question
    question:
      type: select
      variable: lang
      prompt: "Lang:"
      options:
        - label: "Go"
          value: "Go"
  - id: q_shell
    title: "Shell"
    type: question
    question:
      type: text
      variable: shell_name
      prompt: "Shell:"
  - id: a_install_list
    title: "Install List"
    type: action
    action:
      type: install
      params:
        install_desktop_apps: ["Docker", "LazyGit"]
  - id: a_install_ref
    title: "Install Ref"
    type: action
    action:
      type: install
      params:
        install_languages: "{{.lang}}"
  - id: a_shell
    title: "Shell"
    type: action
    action:
      type: configure
      params:
        configure_shell: "{{.shell_name}}"
  - id: a_git
    title: "Git"
    type: action
    action:
      type: configure
      params:
        configure_git: true
  - id: a_exec
    title: "Exec"
    type: action
    action:
      type: execute
      params:
        command: "echo ready"
  - id: a_plugin
    title: "Plugin"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-git"
        command: "setup"
        config_mapping:
          shell: "{{shell_name}}"
          literal: "value"
  - id: a_plugin_var
    title: "Plugin Var"
    type: action
    action:
      type: plugin
      params:
        plugin_name: "tool-shell"
        config_mapping: shell_name
  - id: done
    title: "Done"
    type: info
    info:
      message: "{{join .errors \", \"}}"
    navigation:
      next_step_if:
        lang=Go: a_exec
`),
	)

	Describe("CompileCondition", func() {
		It("preserves answered and unanswered semantics for all operators", func() {
			cases := []struct {
				op             types.ConditionOperator
				value          any
				answer         any
				wantAnswered   bool
				wantUnanswered bool
			}{
				{types.OperatorEquals, "go", "go", true, false},
				{types.OperatorNotEquals, "go", "rust", true, true},
				{types.OperatorContains, "go", []any{"go", "rust"}, true, false},
				{types.OperatorNotContains, "go", []any{"rust"}, true, true},
				{types.OperatorExists, nil, "go", true, false},
				{types.OperatorNotExists, nil, "", true, true},
				{types.OperatorGreaterThan, uint64(5), "8GB", true, false},
				{types.OperatorLessThan, 10, "3.5", true, false},
				{types.OperatorGreaterThan, " 10 ", "11", true, false},
				{types.OperatorMatches, "^go$", "go", true, false},
				{types.OperatorNotMatches, "^go$", "rust", true, true},
				{types.OperatorMatches, []any{"0-9"}, "port 80", true, false},
			}
			for _, tc := range cases {
				test, err := config.CompileCondition(&types.Condition{Variable: "v", Operator: tc.op, Value: tc.value})
				Expect(err).NotTo(HaveOccurred(), "operator %s", tc.op)
				gotUnanswered, err := test(nil, false)
				Expect(err).NotTo(HaveOccurred(), "unanswered %s", tc.op)
				Expect(gotUnanswered).To(Equal(tc.wantUnanswered), "unanswered %s", tc.op)
				gotAnswered, err := test(tc.answer, true)
				Expect(err).NotTo(HaveOccurred(), "answered %s", tc.op)
				Expect(gotAnswered).To(Equal(tc.wantAnswered), "answered %s", tc.op)
			}
		})

		DescribeTable("compares whole options of a multiselect answer (#1429)", func(op types.ConditionOperator, value any, answer []string, want bool) {
			test, err := config.CompileCondition(&types.Condition{Variable: "v", Operator: op, Value: value})
			Expect(err).NotTo(HaveOccurred())
			Expect(test(answer, true)).To(Equal(want))
		},
			Entry("contains part of an option", types.OperatorContains, "go", []string{"mongodb"}, false),
			Entry("contains text across options", types.OperatorContains, "a b", []string{"a", "b"}, false),
			Entry("contains an option", types.OperatorContains, "go", []string{"rust", "go"}, true),
			Entry("contains a number", types.OperatorContains, 18, []string{"18"}, true),
			Entry("contains every listed option", types.OperatorContains, []any{"go", "rust"}, []string{"rust", "zig", "go"}, true),
			Entry("contains only some listed options", types.OperatorContains, []any{"go", "rust"}, []string{"go"}, false),
			Entry("not_contains part of an option", types.OperatorNotContains, "go", []string{"mongodb"}, true),
			Entry("equals the only option", types.OperatorEquals, "go", []string{"go"}, true),
			Entry("equals one of two options", types.OperatorEquals, "go", []string{"go", "rust"}, false),
			Entry("equals a list in another order", types.OperatorEquals, []any{"rust", "go"}, []string{"go", "rust"}, true),
			Entry("equals a list that only prints the same", types.OperatorEquals, []any{"a", "b"}, []string{"a b"}, false),
			Entry("not_equals the only option", types.OperatorNotEquals, "go", []string{"go"}, false),
			Entry("matches one option", types.OperatorMatches, "^rust$", []string{"go", "rust"}, true),
			Entry("matches no option", types.OperatorMatches, "^o$", []string{"go", "rust"}, false),
			Entry("not_matches one option", types.OperatorNotMatches, "^rust$", []string{"go", "rust"}, false),
		)

		It("returns an error naming a non-numeric answer", func() {
			test, err := config.CompileCondition(&types.Condition{Variable: "n", Operator: types.OperatorGreaterThan, Value: 5})
			Expect(err).NotTo(HaveOccurred())
			_, err = test("not-a-number", true)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("not-a-number"))
			Expect(err.Error()).To(ContainSubstring("not a number"))
		})
	})
})

var _ = Describe("SetupConfigLoader remote caching (#1380)", func() {
	const validFlow = `metadata:
  name: "Remote Setup"
  version: "1.0.0"
steps:
  - id: welcome
    title: "Welcome"
    type: info
    info:
      message: "hello"
`

	var cacheDir string

	BeforeEach(func() {
		cacheDir = GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_CACHE_DIR", cacheDir)
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
	})

	DescribeTable("does not cache a remote flow that fails to parse or validate", func(badBody, wantErrSub string) {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				_, _ = w.Write([]byte(badBody))
				return
			}
			_, _ = w.Write([]byte(validFlow))
		}))
		DeferCleanup(srv.Close)

		url := srv.URL + "/setup.yaml"

		_, err := config.LoadSetupConfig(url)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(wantErrSub))
		Expect(err.Error()).NotTo(ContainSubstring("failed to load remote config:"))
		Expect(filepath.Join(cacheDir, "setup")).NotTo(BeAnExistingFile())

		cfg, err := config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))
		Expect(requests.Load()).To(Equal(int32(2)))
	},
		Entry("missing metadata.version", `metadata:
  name: "Remote Setup"
steps:
  - id: welcome
    title: "Welcome"
    type: info
    info:
      message: "hello"
`, "metadata.version is required"),
		Entry("unparseable YAML", "metadata:\n  name: [unterminated\n", "failed to parse setup config (YAML)"),
	)

	It("caches a valid remote flow across loads", func() {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = w.Write([]byte(validFlow))
		}))
		DeferCleanup(srv.Close)

		url := srv.URL + "/setup.yaml"

		cfg, err := config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))

		cfg, err = config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))
		Expect(requests.Load()).To(Equal(int32(1)))
	})

	It("re-downloads when a fresh cached copy no longer validates", func() {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			_, _ = w.Write([]byte(validFlow))
		}))
		DeferCleanup(srv.Close)

		url := srv.URL + "/setup.yaml"

		cfg, err := config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))
		Expect(requests.Load()).To(Equal(int32(1)))

		setupCacheDir := filepath.Join(cacheDir, "setup")
		entries, err := os.ReadDir(setupCacheDir)
		Expect(err).NotTo(HaveOccurred())

		var cacheFile string
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".meta") {
				cacheFile = filepath.Join(setupCacheDir, entry.Name())
				break
			}
		}
		Expect(cacheFile).NotTo(BeEmpty())
		Expect(os.WriteFile(cacheFile, []byte("metadata:\n  name: \"Stale\"\n"), 0o600)).To(Succeed())

		cfg, err = config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))
		Expect(requests.Load()).To(Equal(int32(2)))

		cfg, err = config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))
		Expect(requests.Load()).To(Equal(int32(2)))
	})

	It("leaves only the flow and metadata files in the cache directory (#1402)", func() {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(validFlow))
		}))
		DeferCleanup(srv.Close)

		_, err := config.LoadSetupConfig(srv.URL + "/setup.yaml")
		Expect(err).NotTo(HaveOccurred())

		entries, err := os.ReadDir(filepath.Join(cacheDir, "setup"))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(2))
		var hasMeta, hasFlow bool
		for _, entry := range entries {
			info, err := entry.Info()
			Expect(err).NotTo(HaveOccurred())
			if runtime.GOOS != "windows" {
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
			}
			if strings.HasSuffix(entry.Name(), ".meta") {
				hasMeta = true
			} else {
				hasFlow = true
			}
		}
		Expect(hasMeta).To(BeTrue())
		Expect(hasFlow).To(BeTrue())
	})

	It("replaces cached files atomically by rename rather than writing in place (#1402)", func() {
		if runtime.GOOS == "windows" {
			Skip("hard-link inode isolation check requires POSIX rename semantics")
		}
		const updatedFlow = `metadata:
  name: "Updated Remote Setup"
  version: "2.0.0"
steps:
  - id: welcome
    title: "Updated Welcome"
    type: info
    info:
      message: "updated"
`
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if requests.Add(1) == 1 {
				_, _ = w.Write([]byte(validFlow))
				return
			}
			_, _ = w.Write([]byte(updatedFlow))
		}))
		DeferCleanup(srv.Close)

		url := srv.URL + "/setup.yaml"
		cfg, err := config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Remote Setup"))

		setupCacheDir := filepath.Join(cacheDir, "setup")
		entries, err := os.ReadDir(setupCacheDir)
		Expect(err).NotTo(HaveOccurred())
		var cacheFile string
		for _, entry := range entries {
			if !strings.HasSuffix(entry.Name(), ".meta") {
				cacheFile = filepath.Join(setupCacheDir, entry.Name())
				break
			}
		}
		Expect(cacheFile).NotTo(BeEmpty())

		// Hard-link the original cached file before forcing a refresh: an in-place
		// os.WriteFile overwrites the linked inode, while temp+rename leaves it intact.
		snapshotLink := filepath.Join(GinkgoT().TempDir(), "old-cache")
		Expect(os.Link(cacheFile, snapshotLink)).To(Succeed())

		expired := time.Now().Add(-25 * time.Hour)
		Expect(os.Chtimes(cacheFile, expired, expired)).To(Succeed())

		cfg, err = config.LoadSetupConfig(url)
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Updated Remote Setup"))
		Expect(requests.Load()).To(Equal(int32(2)))

		oldBytes, err := os.ReadFile(snapshotLink)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(oldBytes)).To(Equal(validFlow))

		newBytes, err := os.ReadFile(cacheFile)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(newBytes)).To(Equal(updatedFlow))
	})

	It("ignores config/setup.yaml in the current working directory when loading default setup config (#1298)", func() {
		home := GinkgoT().TempDir()
		workDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Chdir(workDir)

		relPath := filepath.Join(workDir, "config", "setup.yaml")
		Expect(os.MkdirAll(filepath.Dir(relPath), 0o750)).To(Succeed())
		Expect(os.WriteFile(relPath, []byte("not: [valid\n"), 0o600)).To(Succeed())

		cfg, err := config.NewSetupConfigLoader("").Load()
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Steps).NotTo(BeEmpty())

		// A valid relative setup.yaml is still loaded when explicitly requested.
		Expect(os.WriteFile(relPath, []byte(`metadata:
  name: "Explicit Relative Setup"
  version: "1.0.0"
steps:
  - id: welcome
    title: "Welcome"
    type: info
    info:
      message: "ok"
`), 0o600)).To(Succeed())
		cfg, err = config.LoadSetupConfig(filepath.Join("config", "setup.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(cfg.Metadata.Name).To(Equal("Explicit Relative Setup"))
	})
})
