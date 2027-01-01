//go:build windows

package commands_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Shell command on Windows", func() {
	BeforeEach(func() {
		prevDryRun := viper.GetBool("dry-run")
		viper.Set("dry-run", false)
		DeferCleanup(func() {
			viper.Set("dry-run", prevDryRun)
		})
	})

	DescribeTable("refuses with the shared Windows error before PATH lookup and never runs chsh",
		func(dryRun, withFakeBinaries bool) {
			var recorder *sdktest.Recorder
			if withFakeBinaries {
				recorder = sdktest.NewRecorder(GinkgoT(), "zsh", "chsh")
			} else {
				GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			}
			viper.Set("dry-run", dryRun)

			cmd := commands.NewShellCmd(nil, config.CrossPlatformSettings{})
			cmd.SetArgs([]string{"zsh"})
			err := cmd.ExecuteContext(context.Background())

			Expect(err).To(HaveOccurred())
			Expect(errors.Is(err, utils.ErrShellChangeUnsupportedOnWindows)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("Windows Terminal: Settings > Startup > Default profile"))
			if recorder != nil {
				Expect(recorder.Calls("chsh")).To(BeEmpty())
			}
		},
		Entry("real run without zsh on PATH", false, false),
		Entry("real run with zsh and chsh on PATH", false, true),
		Entry("dry run without zsh on PATH", true, false),
		Entry("dry run with zsh and chsh on PATH", true, true),
	)

	It("returns the Windows Terminal advice for any shell name", func() {
		cmd := commands.NewShellCmd(nil, config.CrossPlatformSettings{})
		cmd.SetArgs([]string{"powershell"})
		err := cmd.ExecuteContext(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(errors.Is(err, utils.ErrShellChangeUnsupportedOnWindows)).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("Windows Terminal: Settings > Startup > Default profile"))
	})
})
