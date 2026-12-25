package catalog

import (
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Catalog strict hook decoding (#1171)", func() {
	DescribeTable("rejects unknown and removed hook keys from registry JSON",
		func(hookJSON string, expected ...string) {
			a := Application{
				Name: "tool",
				Platforms: map[string]json.RawMessage{
					"install": json.RawMessage(`[{
						"provider": "apt",
						"platforms": ["linux"],
						"hooks": {"pre_install": [` + hookJSON + `]},
						"apt": {"packages": ["tool"]}
					}]`),
				},
			}
			_, err := Map(a)
			Expect(err).To(HaveOccurred())
			for _, substr := range expected {
				Expect(err.Error()).To(ContainSubstring(substr))
			}
		},
		Entry("unknown key", `{"bogus": "x"}`, `"bogus"`),
		Entry("removed command key", `{"command": "echo hi"}`, `"command"`, "shell"),
		Entry("removed update_shell_config key", `{"update_shell_config": "~/.bashrc"}`, `"update_shell_config"`),
	)
})
