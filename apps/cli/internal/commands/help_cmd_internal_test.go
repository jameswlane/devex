package commands

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Help through the root command", func() {
	var terminalChecks int

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM", "DEVEX_CONFIG"} {
			GinkgoT().Setenv(key, "")
		}
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		// Help looks for a terminal only once nothing has ruled prompting out.
		// Reporting none keeps the help browser from starting either way.
		terminalChecks = 0
		original := isTerminal
		isTerminal = func() bool { terminalChecks++; return false }
		DeferCleanup(func() { isTerminal = original })
	})

	help := func() {
		var output bytes.Buffer
		cmd := NewRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{})
		cmd.SetOut(&output)
		cmd.SetErr(&output)
		cmd.SetArgs([]string{"help"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(output.String()).To(ContainSubstring("Available Commands:"))
	}

	It("may prompt when nothing opts out", func() {
		help()
		Expect(terminalChecks).To(Equal(1))
	})

	// The root hook returns before loading configuration for help.
	DescribeTable("honors the environment opt-outs", func(key string) {
		GinkgoT().Setenv(key, "1")
		help()
		Expect(terminalChecks).To(BeZero())
	},
		Entry("DEVEX_NONINTERACTIVE", "DEVEX_NONINTERACTIVE"),
		Entry("DEVEX_NON_INTERACTIVE", "DEVEX_NON_INTERACTIVE"),
	)
})
