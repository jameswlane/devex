package commands

import (
	"bytes"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/tui"
)

var _ = Describe("Results of an interactive install", func() {
	It("repeats them after the full-screen view", func() {
		outcomes := tui.NewOutcomeRecorder()
		outcomes.Record("WSL", tui.OutcomeInstalled, nil)
		outcomes.Record("Git", tui.OutcomeSkipped, nil)
		outcomes.Record("Editor", tui.OutcomeFailed, nil)
		var out bytes.Buffer
		reportInstalled(&out, outcomes)
		Expect(out.String()).To(Equal("installed WSL\nskipped Git (already installed)\n"))
	})

	It("reads the version that wsl.exe writes as UTF-16", func() {
		Expect(extractGenericVersion("W\x00S\x00L\x00:\x00 \x003\x00.\x000\x00.\x005\x00\r\x00\n\x00")).To(Equal("3.0.5"))
	})

	It("reads a version that the program prints in bold", func() {
		Expect(extractGenericVersion("btop version: \x1b[1m1.4.7\x1b[0m\nCompiled with: g++ (15.2.0)")).To(Equal("1.4.7"))
	})
})
