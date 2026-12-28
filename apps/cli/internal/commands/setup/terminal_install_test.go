package setup

import (
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/tui"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Setup terminal handoff", func() {
	It("preserves pending work in the wizard summary and gives failures precedence", func() {
		m := &SetupModel{step: StepComplete}
		m.installation.terminalReport = "Run as administrator: Chrome\ndevex install -- 'Chrome'\n"
		Expect(m.CompletionReport()).To(ContainSubstring(m.installation.terminalReport))
		Expect(m.CompletionReport()).NotTo(ContainSubstring("successfully set up"))
		Expect(m.CompletionError()).To(MatchError(tui.ErrPendingInstalls))
		m.recordInstallationErrors(errors.New("editor failed"))
		Expect(m.CompletionReport()).To(ContainSubstring(m.installation.terminalReport))
		Expect(m.CompletionError()).To(MatchError(ContainSubstring("editor failed")))
	})
})
