package utils_test

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Install hooks with sudo on Windows", func() {
	var rec *sdktest.Recorder

	BeforeEach(func() {
		original := utils.CommandExec
		DeferCleanup(func() { utils.CommandExec = original })
		utils.CommandExec = utils.OSCommandExecutor{}
		rec = sdktest.NewRecorder(GinkgoT(), "bash")
	})

	DescribeTable("refuses hooks that invoke sudo without running bash or sudo",
		func(scope, shell string) {
			_, err := utils.ExecInstallHookWithContext(context.Background(), types.InstallCommand{Scope: scope, Shell: shell})
			Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported))
			Expect(rec.Calls("sudo")).To(BeEmpty())
			Expect(rec.Calls("bash")).To(BeEmpty())
		},
		Entry("user direct sudo", "user", "sudo apt-get update"),
		Entry("system direct sudo", "system", "sudo apt-get update"),
		Entry("quoted sudo", "user", `"sudo" echo hi`),
		Entry("variable assignment sudo", "user", "SUDO=\"sudo\"\n$SUDO echo hi"),
		Entry("nested bash -c sudo", "user", `bash -c 'sudo echo hi'`),
	)

	It("reports the refusal through a caller that wraps hook errors", func() {
		err := utils.RunInstallHooks(context.Background(), []types.InstallCommand{
			{Shell: "sudo echo hi"},
		}, utils.InstallHookRunOptions{
			OnShellError: func(err error, _ string) error { return fmt.Errorf("install hook failed: %w", err) },
		})
		Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported))
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("bash")).To(BeEmpty())
	})
})
