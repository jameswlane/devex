package commands_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("config version show", func() {
	It("prints the placeholder hash of a new home whole", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		cmd := commands.NewConfigCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
		cmd.SetArgs([]string{"version", "show"})

		output, err := captureCmdStdout(cmd.Execute)

		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Hash: initial\n"))
	})
})
