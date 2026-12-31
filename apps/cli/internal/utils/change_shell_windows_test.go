package utils_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("ChangeUserShell on Windows", func() {
	It("refuses before running any command and points to terminal settings", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "chsh", "sh", "zsh")
		err := utils.ChangeUserShell("zsh")
		Expect(err).To(MatchError(And(
			ContainSubstring("no login shell"),
			ContainSubstring("Windows Terminal: Settings > Startup > Default profile"),
		)))
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("chsh")).To(BeEmpty())
		Expect(rec.Calls("sh")).To(BeEmpty())
	})
})
