package setup

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Setup terminal handoff", func() {
	It("preserves pending work in the wizard summary and gives failures precedence", func() {
		m := &SetupModel{step: StepComplete}
		m.installation.terminalReport = "Run as administrator: Chrome\ndevex install -- 'Chrome'\n"
		Expect(m.CompletionReport()).To(ContainSubstring(m.installation.terminalReport))
		Expect(m.CompletionReport()).NotTo(ContainSubstring("successfully set up"))
		Expect(m.CompletionReport()).To(ContainSubstring("Your environment is configured for"))
		Expect(m.CompletionError()).To(MatchError(tui.ErrPendingInstalls))
		m.recordInstallationErrors(errors.New("editor failed"))
		Expect(m.CompletionReport()).To(ContainSubstring(m.installation.terminalReport))
		Expect(m.CompletionError()).To(MatchError(ContainSubstring("editor failed")))
	})
	It("finishes the rest of setup in the wizard when apps are left", func() {
		original := runAppInstallation
		DeferCleanup(func() { runAppInstallation = original })
		runAppInstallation = func(_ context.Context, _ []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings, report io.Writer, _ func([]types.CrossPlatformApp) error) error {
			fmt.Fprintln(report, "Run as administrator: Chrome")
			return tui.ErrPendingInstalls
		}
		m := newOhMyZshTestModel(GinkgoT().TempDir(), "zsh", false)
		m.repo = mocks.NewMockRepository()
		// The stubbed initialization failure shows that finalization ran.
		m.pluginOnce.Do(func() { m.pluginError = errors.New("plugins offline") })
		sdktest.CaptureStdout(GinkgoT(), m.installSelectedApps)

		Expect(m.installation.terminalReport).To(ContainSubstring("Chrome"))
		Expect(m.installation.getErrors()).To(ConsistOf(ContainSubstring("plugins offline")))
	})
})
