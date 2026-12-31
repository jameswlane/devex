package commands

import (
	"bytes"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Zsh switch failure hint", func() {
	It("omits the Unix chsh hint on Windows and keeps it on Unix", func() {
		DeferCleanup(testhelper.SuppressLogs)

		var winBuf bytes.Buffer
		log.InitDefaultLogger(&winBuf)
		reportZshSwitchFailure("windows", errors.New("Windows has no login shell"))
		Expect(winBuf.String()).To(ContainSubstring("Failed to switch to zsh shell"))
		Expect(winBuf.String()).NotTo(ContainSubstring("chsh -s"))

		var linuxBuf bytes.Buffer
		log.InitDefaultLogger(&linuxBuf)
		reportZshSwitchFailure("linux", errors.New("chsh failed"))
		Expect(linuxBuf.String()).To(ContainSubstring("chsh -s $(which zsh)"))
	})
})
