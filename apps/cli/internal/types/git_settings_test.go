package types_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("GitSettings YAML decoding", func() {
	It("keeps scalar YAML text, preserves case, and resolves anchors and merge keys", func() {
		doc := `
base: &base
  pull.rebase: true
  http.postBuffer: 536870912
  core.pager: less -FRX
helper: &helper '!gh auth git-credential'
git:
  settings:
    <<: *base
    pull.rebase: false
    init.defaultBranch: main
    url.git@github.com:.insteadOf: https://github.com/
    credential.helper: *helper
`
		var wrapper struct {
			Git types.GitConfig `yaml:"git"`
		}
		Expect(yaml.Unmarshal([]byte(doc), &wrapper)).To(Succeed())
		Expect(wrapper.Git.Settings).To(Equal(types.GitSettings{
			"pull.rebase":                   "false",
			"http.postBuffer":               "536870912",
			"core.pager":                    "less -FRX",
			"init.defaultBranch":            "main",
			"url.git@github.com:.insteadOf": "https://github.com/",
			"credential.helper":             "!gh auth git-credential",
		}))
	})

	DescribeTable("rejects invalid shapes and entries", func(input, wantErr string) {
		var cfg types.GitConfig
		err := yaml.Unmarshal([]byte(input), &cfg)
		Expect(err).To(MatchError(ContainSubstring(wantErr)))
	},
		Entry("old nested pull shape", "settings:\n  pull:\n    rebase: true\n", `settings.pull must be a single value; write nested settings as one key, such as "pull.rebase: true"`),
		Entry("list value", "settings:\n  credential.helper:\n    - cache\n", "settings.credential.helper must be a single value, not a list"),
		Entry("null value", "settings:\n  pull.rebase: null\n", "settings.pull.rebase cannot be null"),
		Entry("tilde null value", "settings:\n  pull.rebase: ~\n", "settings.pull.rebase cannot be null"),
		Entry("empty value", "settings:\n  pull.rebase: \"\"\n", "cannot be empty"),
		Entry("non-mapping settings", "settings:\n  - pull.rebase\n", "settings must be a mapping"),
		Entry("duplicate case-insensitive keys", "settings:\n  pull.rebase: true\n  Pull.Rebase: false\n", `duplicates`),
		Entry("reserved user.name", "settings:\n  user.name: Ada\n", "top-level name"),
		Entry("reserved alias.*", "settings:\n  alias.st: status\n", "use aliases"),
	)
})
