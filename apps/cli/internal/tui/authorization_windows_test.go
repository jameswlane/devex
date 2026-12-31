package tui

import (
	"bytes"
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type observingWindowsAdapter struct {
	sdk.PrivilegeAdapter
	plan sdk.ExecutionPlan
}

func (a *observingWindowsAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	a.plan = plan
	return a.PrivilegeAdapter.Run(ctx, plan, streams)
}

var _ = Describe("Windows hook authorization (#1564)", func() {
	ctx := context.Background()
	It("rejects direct sudo commands before creating a process (#1564)", func() {
		rec := windowsTerminal(false)
		cmd, err := NewDefaultCommandExecutor().ExecuteCommand(ctx, "sudo -v")
		Expect(cmd).To(BeNil())
		Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported))
		cmd, err = NewSecureCommandExecutor(security.SecurityLevelModerate, nil).ExecuteCommand(ctx, "sudo -v")
		Expect(cmd).To(BeNil())
		Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported))
		Expect(rec.Calls("sudo")).To(BeEmpty())
	})
	It("refuses hooks that invoke sudo during planning without running sudo or bash", func() {
		rec := windowsTerminal(false, "bash")
		app := hookedApp("user", "user", false)
		app.Hooks.PostInstall[0].Shell = "SUDO=\"sudo\"\n$SUDO apt-get update"
		for _, preview := range []bool{true, false} {
			var out bytes.Buffer
			plan := PlanTerminalInstalls(ctx, []types.CrossPlatformApp{app}, nil, sdk.NewExecutableManager(GinkgoT().TempDir()), preview)
			err := plan.Report(&out, nil)
			Expect(plan.Ready).To(BeEmpty())
			Expect(out.String()).To(ContainSubstring("Run as administrator"))
			if preview {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(HaveOccurred())
			}
		}
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("bash")).To(BeEmpty())
	})
	It("finds sudo by the command that runs, not by its text (#1564)", func() {
		windowsTerminal(false)
		for _, command := range []string{`"sudo" -v`, `echo ok && 'sudo.exe' -v`, `env sudo -v`} {
			_, err := NewDefaultCommandExecutor().ExecuteCommand(ctx, command)
			Expect(err).To(MatchError(ContainSubstring("Run as administrator")), command)
		}
		for _, command := range []string{`cmd /c echo "run sudo now"`, "cmd /c echo 'a; sudo b'"} {
			_, err := NewDefaultCommandExecutor().ExecuteCommand(ctx, command)
			Expect(err).NotTo(HaveOccurred(), command)
		}
	})
	It("never probes Docker for a sudo socket on Windows (#1564)", func() {
		rec := windowsTerminal(false, "docker")
		rec.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "permission denied while trying to connect to the Docker daemon"})
		rec.Fallback("docker", sdktest.Response{Stdout: "unix:///var/run/docker.sock"})
		Expect(dockerSudoHost(ctx)).To(BeEmpty())
		Expect(rec.Calls("docker")).To(BeEmpty())
		Expect(rec.Calls("sudo")).To(BeEmpty())
	})
	It("runs system hooks through bash without an env utility and sets the invoking user", func() {
		rec := windowsTerminal(true, "bash")
		adapter := &observingWindowsAdapter{PrivilegeAdapter: sdk.DefaultPrivilegeAdapter}
		sdk.DefaultPrivilegeAdapter = adapter
		app := hookedApp("system", "system", false)
		Expect(utils.RunInstallHooks(ctx, app.Hooks.PostInstall, utils.InstallHookRunOptions{})).To(Succeed())
		Expect(rec.Calls("bash")).To(HaveLen(1))
		Expect(adapter.plan.Env).To(ContainElement("DEVEX_INVOKING_USER=devex-test-user"))
		Expect(rec.Calls("sudo")).To(BeEmpty())
	})
	It("never launches a sudo probe or a streamed sudo command", func() {
		rec := windowsTerminal(true, "bash")
		apps := []types.CrossPlatformApp{hookedApp("system", "system", false)}
		_ = AuthorizeInstallation(ctx, apps, false)
		_ = authorizeBeforeTUI(ctx, apps)
		_ = authorizeSudo(ctx, false)
		_ = runSudoProbe(ctx, &bytes.Buffer{}, "-v")
		installer := &StreamingInstaller{ctx: ctx, config: DefaultInstallerConfig(), executor: NewDefaultCommandExecutor()}
		err := installer.executeCommandStream(ctx, "sudo -v")
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(err).To(MatchError(ContainSubstring("Run as administrator")))
		Expect(NeedsElevation(apps)).To(BeFalse())
	})
	It("directs a regular terminal to Run as administrator in the dry run and the real run", func() {
		windowsTerminal(false, "bash")
		app := hookedApp("system", "system", true)
		for _, preview := range []bool{true, false} {
			var out bytes.Buffer
			plan := PlanTerminalInstalls(ctx, []types.CrossPlatformApp{app}, nil, sdk.NewExecutableManager(GinkgoT().TempDir()), preview)
			Expect(plan.Report(&out, nil)).To(MatchError(ErrPendingInstalls))
			Expect(out.String()).To(ContainSubstring("Editor needs another terminal: system shell hooks require a terminal opened with Run as administrator"))
			Expect(out.String()).NotTo(ContainSubstring("would fail"))
		}
	})
})
