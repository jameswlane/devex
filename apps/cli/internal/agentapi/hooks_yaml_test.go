package agentapi_test

import (
	"context"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Inline config strict hook decoding (#1171)", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Reset()
		viper.SetConfigType("yaml")
		DeferCleanup(viper.Reset)
	})

	DescribeTable("rejects unknown and removed hook keys in inline applications",
		func(hookYAML string, expected ...string) {
			cfg := `applications:
  - name: hookprobe
    description: probe
    category: Utilities
    install:
      - provider: script
        platforms: [linux]
        hooks:
          pre_install:
            - ` + hookYAML + `
        script:
          options:
            command: "true"
`
			Expect(viper.ReadConfig(strings.NewReader(cfg))).To(Succeed())
			_, _, _, err := agentapi.ConfiguredApplications(context.Background(), config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
			Expect(err).To(HaveOccurred())
			for _, substr := range expected {
				Expect(err.Error()).To(ContainSubstring(substr))
			}
		},
		Entry("unknown key", "bogus: value", `"bogus"`),
		Entry("removed command key", "command: touch ran", `"command"`, "shell"),
		Entry("removed update_shell_config key", "update_shell_config: ~/.bashrc", `"update_shell_config"`),
	)
})
