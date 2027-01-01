package sdk_test

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Plugin name validation", func() {
	DescribeTable("rejects a name with a path in it", func(name string) {
		Expect(sdk.ValidatePluginName(name)).To(MatchError(ContainSubstring("path separators or traversal")))
	},
		Entry("parent directory", "../etc/passwd"),
		Entry("forward slashes", "plugin/../../etc/passwd"),
		Entry("backslashes", `plugin\..\..\etc\passwd`),
		Entry("absolute path", "/etc/passwd"),
		Entry("Windows absolute path", `C:\Windows\System32`),
	)

	It("rejects an empty name", func() {
		Expect(sdk.ValidatePluginName("")).To(MatchError(ContainSubstring("plugin name cannot be empty")))
	})

	It("rejects a name over the length limit", func() {
		Expect(sdk.ValidatePluginName(strings.Repeat("a", sdk.MaxPluginNameLength))).To(Succeed())
		Expect(sdk.ValidatePluginName(strings.Repeat("a", sdk.MaxPluginNameLength+1))).To(MatchError(ContainSubstring("plugin name too long")))
	})

	It("rejects special characters", func() {
		for _, char := range "$@#%&*()=+[]{}|;:'\"<>?,.`~! " {
			name := "plugin" + string(char) + "name"
			Expect(sdk.ValidatePluginName(name)).To(MatchError(ContainSubstring("invalid plugin name")), name)
		}
	})

	It("rejects a name that starts with a special character", func() {
		for _, name := range []string{"-plugin", "_plugin", ".plugin"} {
			Expect(sdk.ValidatePluginName(name)).To(MatchError(ContainSubstring("invalid plugin name")), name)
		}
	})

	It("accepts valid names", func() {
		for _, name := range []string{"plugin-name", "plugin_name", "plugin123", "123plugin", "a", "A", "Plugin-Name_123", "devex-plugin-docker"} {
			Expect(sdk.ValidatePluginName(name)).To(Succeed(), name)
		}
	})
})
