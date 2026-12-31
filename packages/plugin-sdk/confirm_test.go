package sdk_test

import (
	"context"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ConfirmRestore", func() {
	BeforeEach(func() {
		GinkgoT().Setenv(sdk.UnattendedEnv, "")
		GinkgoT().Setenv("CI", "")
	})

	DescribeTable("accepts typed yes and cancels typed decline or blank line",
		func(input string, want bool) {
			sdktest.ProvideStdin(GinkgoT(), input)
			var (
				ok  bool
				err error
			)
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				ok, err = sdk.ConfirmRestore(context.Background(), "/tmp/backup.conf", "WARNING: overwrites settings")
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(ok).To(Equal(want))
			Expect(output).To(ContainSubstring("Restoring from backup: /tmp/backup.conf"))
			Expect(output).To(ContainSubstring("WARNING: overwrites settings"))
			Expect(output).To(ContainSubstring("Continue? [y/N]: "))
		},
		Entry("lowercase y with newline", "y\n", true),
		Entry("uppercase Y with newline", "Y\n", true),
		Entry("piped y without newline", "y", true),
		Entry("typed n", "n\n", false),
		Entry("empty line", "\n", false),
		Entry("other text", "no thanks\n", false),
	)

	DescribeTable("refuses without a terminal or in unattended mode",
		func(setup func() context.Context, expectPrompt bool) {
			ctx := setup()
			var (
				ok  bool
				err error
			)
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				ok, err = sdk.ConfirmRestore(ctx, "/tmp/backup.conf", "WARNING: overwrites settings")
			})
			Expect(ok).To(BeFalse())
			Expect(errors.Is(err, sdk.ErrRestoreConfirmationRequired)).To(BeTrue())
			Expect(err.Error()).To(Equal("restore needs a typed confirmation. Run it in a terminal without --non-interactive"))
			if expectPrompt {
				Expect(output).To(ContainSubstring("Continue? [y/N]: "))
			} else {
				Expect(output).To(BeEmpty())
			}
		},
		Entry("closed stdin", func() context.Context {
			sdktest.CloseStdin(GinkgoT())
			return context.Background()
		}, true),
		Entry("empty stdin", func() context.Context {
			sdktest.ProvideStdin(GinkgoT(), "")
			return context.Background()
		}, true),
		Entry("unattended context", func() context.Context {
			sdktest.ProvideStdin(GinkgoT(), "y\n")
			return sdk.WithUnattended(context.Background())
		}, false),
		Entry("DEVEX_UNATTENDED=1", func() context.Context {
			GinkgoT().Setenv(sdk.UnattendedEnv, "1")
			sdktest.ProvideStdin(GinkgoT(), "y\n")
			return context.Background()
		}, false),
		Entry("CI=true", func() context.Context {
			GinkgoT().Setenv("CI", "true")
			sdktest.ProvideStdin(GinkgoT(), "y\n")
			return context.Background()
		}, false),
	)
})
