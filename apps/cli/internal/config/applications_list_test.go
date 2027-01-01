package config_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
)

// Viper lower-cases every key it loads, the names of aliases included (#849).
var _ = Describe("The applications list of the CLI config file", func() {
	load := func(name, content string) string {
		file := filepath.Join(GinkgoT().TempDir(), name)
		Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.SetConfigFile(file)
		Expect(viper.ReadInConfig()).To(Succeed())
		return file
	}
	aliases := func() any {
		app := config.ApplicationsList().([]any)[1].(map[string]any)
		hook := app["hooks"].(map[string]any)["post_install"].([]any)[0].(map[string]any)
		return hook["alias"]
	}
	const yamlConfig = `Applications:
  - git
  - Name: tool
    Hooks:
      post_install:
        - Alias:
            LL: ls -la
            gS: git status
            "..": cd ..
`

	DescribeTable("keeps the names of aliases as written", func(name, content string, expected map[string]any) {
		load(name, content)
		Expect(aliases()).To(Equal(expected))
	},
		Entry("YAML", "config.yaml", yamlConfig, map[string]any{"LL": "ls -la", "gS": "git status", "..": "cd .."}),
		Entry("names that differ only in case", "config.yaml",
			"applications:\n  - git\n  - name: tool\n    hooks: {post_install: [{alias: {ll: ls -l, LL: ls -la}}]}\n",
			map[string]any{"ll": "ls -l", "LL": "ls -la"}),
		Entry("a number as the name, and a merged mapping", "config.yaml",
			"x-base: &base {LL: ls -la}\napplications:\n  - git\n  - name: tool\n    hooks: {post_install: [{alias: {<<: *base, 1: cd ..}}]}\n",
			map[string]any{"1": "cd ..", "LL": "ls -la"}),
		Entry("JSON", "config.json",
			`{"applications": ["git", {"name": "tool", "hooks": {"post_install": [{"alias": {"LL": "ls -la"}}]}}]}`,
			map[string]any{"LL": "ls -la"}),
		Entry("TOML", "config.toml",
			"applications = [\"git\", {name = \"tool\", hooks = {post_install = [{alias = {LL = \"ls -la\"}}]}}]\n",
			map[string]any{"LL": "ls -la"}),
	)

	It("leaves the other keys, and Viper's own copy, lower-cased", func() {
		load("config.yaml", yamlConfig)
		loaded := viper.Get("applications").([]any)[1].(map[string]any)
		Expect(config.ApplicationsList().([]any)[1]).To(HaveKeyWithValue("name", "tool"))
		hook := loaded["hooks"].(map[string]any)["post_install"].([]any)[0].(map[string]any)
		Expect(hook["alias"]).To(HaveKey("ll"))
	})

	It("keeps what was loaded when the file changed since, or is gone", func() {
		file := load("config.yaml", yamlConfig)
		Expect(os.WriteFile(file, []byte("applications:\n  - git\n  - name: tool\n    hooks: {post_install: [{alias: {LL: other}}]}\n"), 0o600)).To(Succeed())
		Expect(aliases()).To(HaveKeyWithValue("ll", "ls -la"))
		Expect(os.Remove(file)).To(Succeed())
		Expect(aliases()).To(HaveKeyWithValue("ll", "ls -la"))
	})

	It("is nil without a list", func() {
		load("config.yaml", "verbose: true\n")
		Expect(config.ApplicationsList()).To(BeNil())
	})
})
