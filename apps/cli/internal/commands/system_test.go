package commands_test

import (
	"context"
	"io"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("System command documentation link", func() {
	It("prints a docs.devex.sh link that matches an existing docs page", func() {
		log.InitDefaultLogger(io.Discard)
		DeferCleanup(testhelper.SuppressLogs)

		var execErr error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := commands.NewSystemCmd(config.CrossPlatformSettings{})
			cmd.SetArgs([]string{})
			execErr = cmd.ExecuteContext(context.Background())
		})
		Expect(execErr).NotTo(HaveOccurred())
		Expect(expectDocsLinksExist(output, "devex system")).NotTo(BeEmpty())
	})
})
