package config_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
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
%s`, onErrorLine)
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

	It("accepts every operator in types.ConditionOperators", func() {
		for _, op := range types.ConditionOperators {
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
})
