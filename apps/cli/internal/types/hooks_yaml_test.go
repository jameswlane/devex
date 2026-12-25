package types_test

import (
	"fmt"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Strict hook YAML decoding (#1171)", func() {
	DescribeTable("rejects unknown and removed keys in an install option hook",
		func(hookYAML string, expected ...string) {
			raw := "name: probe\ninstall:\n  - provider: script\n    platforms: [linux]\n    hooks:\n      pre_install:\n        - " + hookYAML + "\n"
			var app types.CrossPlatformApp
			err := yaml.Unmarshal([]byte(raw), &app)
			Expect(err).To(HaveOccurred())
			for _, substr := range expected {
				Expect(err.Error()).To(ContainSubstring(substr))
			}
		},
		Entry("unknown key", "bogus: value", `"bogus"`, "line 7", "column"),
		Entry("removed command key", "command: echo hi", `"command"`, "shell", "line 7", "column"),
		Entry("removed update_shell_config key", "update_shell_config: ~/.bashrc", `"update_shell_config"`, "line 7", "column"),
	)

	DescribeTable("rejects unknown and removed keys in an app-level hook",
		func(hookYAML string, expected ...string) {
			raw := "name: probe\nhooks:\n  post_install:\n    - " + hookYAML + "\ninstall:\n  - provider: script\n    platforms: [linux]\n"
			var app types.CrossPlatformApp
			err := yaml.Unmarshal([]byte(raw), &app)
			Expect(err).To(HaveOccurred())
			for _, substr := range expected {
				Expect(err.Error()).To(ContainSubstring(substr))
			}
		},
		Entry("unknown key", "bogus: value", `"bogus"`, "line 4", "column"),
		Entry("removed command key", "command: echo hi", `"command"`, "shell", "line 4", "column"),
		Entry("removed update_shell_config key", "update_shell_config: ~/.bashrc", `"update_shell_config"`, "line 4", "column"),
	)

	DescribeTable("rejects unknown and removed keys in AppConfig hooks",
		func(field, hookYAML string, expected ...string) {
			raw := "name: probe\ninstall_method: script\ninstall_command: true\n" + field + ":\n  - " + hookYAML + "\n"
			var app types.AppConfig
			err := yaml.Unmarshal([]byte(raw), &app)
			Expect(err).To(HaveOccurred())
			for _, substr := range expected {
				Expect(err.Error()).To(ContainSubstring(substr))
			}
		},
		Entry("pre_install unknown key", "pre_install", "bogus: value", `"bogus"`, "line 5", "column"),
		Entry("pre_install removed command key", "pre_install", "command: echo hi", `"command"`, "shell", "line 5", "column"),
		Entry("post_install removed update_shell_config key", "post_install", "update_shell_config: ~/.bashrc", `"update_shell_config"`, "line 5", "column"),
	)

	It("rejects unknown keys in the hooks mapping itself", func() {
		raw := `name: probe
hooks:
  postinstall:
    - shell: echo hi
install:
  - provider: script
    platforms: [linux]
`
		var app types.CrossPlatformApp
		err := yaml.Unmarshal([]byte(raw), &app)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(And(ContainSubstring(`"postinstall"`), ContainSubstring("line 3"), ContainSubstring("column")))
	})

	It("rejects unknown keys in nested copy hooks", func() {
		raw := `name: probe
hooks:
  post_install:
    - copy:
        source: a
        dest: b
install:
  - provider: script
    platforms: [linux]
`
		var app types.CrossPlatformApp
		err := yaml.Unmarshal([]byte(raw), &app)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(And(ContainSubstring(`"dest"`), ContainSubstring("line 6"), ContainSubstring("column")))
	})

	It("supports YAML aliases and merge keys in hooks and still rejects unknown merged keys", func() {
		valid := `name: probe
x_hook: &base_hook
  scope: user
  sleep: 1
hooks:
  post_install:
    - <<: *base_hook
      shell: echo ok
      copy:
        source: a
        destination: b
install:
  - provider: script
    platforms: [linux]
`
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal([]byte(valid), &app)).To(Succeed())
		Expect(app.Hooks.PostInstall).To(Equal([]types.InstallCommand{{
			Scope: "user",
			Sleep: 1,
			Shell: "echo ok",
			Copy:  &types.CopyCommand{Source: "a", Destination: "b"},
		}}))

		invalid := `name: probe
x_hook: &bad_hook
  command: echo bad
hooks:
  post_install:
    - <<: *bad_hook
      shell: echo ok
install:
  - provider: script
    platforms: [linux]
`
		var badApp types.CrossPlatformApp
		err := yaml.Unmarshal([]byte(invalid), &badApp)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(And(ContainSubstring(`"command"`), ContainSubstring("shell")))
	})

	It("lets a key the entry sets itself win over a merged one", func() {
		var hooks types.Hooks
		Expect(yaml.Unmarshal([]byte("pre_install:\n  - &base {shell: one, sleep: 1}\n  - <<: *base\n    shell: two\n"), &hooks)).To(Succeed())
		Expect(hooks.PreInstall).To(Equal([]types.InstallCommand{{Shell: "one", Sleep: 1}, {Shell: "two", Sleep: 1}}))

		var options []types.InstallOption
		Expect(yaml.Unmarshal([]byte("- &base {provider: apt, scope: user}\n- <<: *base\n  scope: system\n"), &options)).To(Succeed())
		Expect(options[1].Scope).To(Equal("system"))

		Expect(yaml.Unmarshal([]byte("pre_install:\n  - shell: one\n    shell: two\n"), &hooks)).To(MatchError(ContainSubstring("already defined")))
		Expect(yaml.Unmarshal([]byte("pre_install:\n  - <<: {shell: one, shell: two}\n"), &hooks)).To(MatchError(ContainSubstring("already defined")))
		Expect(yaml.Unmarshal([]byte("- <<: {provider: apt, provider: dnf}\n"), &options)).To(MatchError(ContainSubstring("already defined")))
	})

	It("expands a mapping merged many times only once", func() {
		// Each entry merges the previous one twice: 2^60 expansions if repeated.
		doc := "pre_install:\n  - &h0 {shell: one}\n"
		for i := 1; i <= 60; i++ {
			doc += fmt.Sprintf("  - &h%d {<<: [*h%d, *h%d]}\n", i, i-1, i-1)
		}
		var hooks types.Hooks
		Expect(yaml.Unmarshal([]byte(doc), &hooks)).To(Succeed())
		Expect(hooks.PreInstall).To(HaveLen(61))
		Expect(hooks.PreInstall[60].Shell).To(Equal("one"))
	})

	It("reports a hook that merges itself instead of recursing", func() {
		var hooks types.Hooks
		Expect(yaml.Unmarshal([]byte("pre_install:\n  - &loop\n    <<: *loop\n    shell: one\n"), &hooks)).To(MatchError(ContainSubstring("merges itself")))
	})
})
