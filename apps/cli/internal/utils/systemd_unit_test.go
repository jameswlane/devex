package utils_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("systemd_user hooks (#848)", func() {
	const unit = "demo.service"
	var (
		home, source, installed string
		fake                    testhelper.Systemctl
		hook                    types.InstallCommand
		lines                   []string
	)
	run := func(ctx context.Context, hooks ...types.InstallCommand) error {
		return utils.RunInstallHooks(ctx, hooks, utils.InstallHookRunOptions{
			Policy: utils.InstallHookPolicy{AppName: "demo"},
			OnUnit: func(line string) { lines = append(lines, line) },
		})
	}
	BeforeEach(func() {
		home, lines = GinkgoT().TempDir(), nil
		testhelper.SetProfileEnv(GinkgoT(), home)
		fake = testhelper.FakeSystemctl(GinkgoT())
		original := sdk.NewPrivilegeResolver
		resolver := original()
		resolver.Elevated = false
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		source = filepath.Join(home, unit)
		installed = filepath.Join(home, ".config", "systemd", "user", unit)
		Expect(os.WriteFile(source, []byte("[Service]\nExecStart=/bin/true\n[Install]\n"), 0o600)).To(Succeed())
		hook = types.InstallCommand{SystemdUser: &types.SystemdUserUnit{Unit: unit, Source: "$HOME/" + unit}}
	})

	It("says what it did, and nothing when a unit is set up already", func() {
		Expect(run(context.Background(), hook)).To(Succeed())
		Expect(lines).To(Equal([]string{
			"Install " + installed + " from " + source, "Reload the unit files of the user's systemd", "Enable " + unit, "Start " + unit,
		}))
		lines = nil
		Expect(run(context.Background(), hook)).To(Succeed())
		Expect(lines).To(BeEmpty())
	})

	It("reads ~ and variables in the source as the user's", func() {
		user := sdk.UserIdentity{HomeDir: "/home/me", Username: "me"}
		for source, want := range map[string]string{"~/a.service": "/home/me/a.service", "$HOME/$USER": "/home/me/me", "files/~/a": "files/~/a"} {
			Expect(utils.SystemdUnitSource(types.SystemdUserUnit{Source: source}, user)).To(Equal(want))
		}
	})

	It("fails without a user systemd, but only after the other hooks", func() {
		fake.Set(GinkgoT(), "off", "")
		target := filepath.Join(home, "copied")
		err := run(context.Background(), hook, types.InstallCommand{Copy: &types.CopyCommand{Source: source, Destination: target}})
		Expect(err).To(MatchError(systemduser.ErrUnavailable))
		Expect(err).To(MatchError(ContainSubstring("systemd user unit demo.service: no user systemd is running here")))
		Expect(utils.IsHookRejection(err)).To(BeTrue(), "an optional hook doesn't hide it")
		Expect(target).To(BeAnExistingFile())
		Expect(installed).NotTo(BeAnExistingFile())
	})

	It("stops at a unit that can't be started", func() {
		fake.Set(GinkgoT(), "refuse-start", "")
		target := filepath.Join(home, "copied")
		err := run(context.Background(), hook, types.InstallCommand{Copy: &types.CopyCommand{Source: source, Destination: target}})
		Expect(err).To(MatchError(ContainSubstring("Job for demo.service failed")))
		Expect(target).NotTo(BeAnExistingFile())
	})

	It("installs only the content of a confirmed plan", func() {
		pin := func() context.Context {
			return execinputs.With(context.Background(), execinputs.Inputs{Files: map[string]string{source: execinputs.Fingerprint(source)}})
		}
		confirmed := pin()
		Expect(os.WriteFile(source, []byte("[Service]\nExecStart=/bin/false\n[Install]\n"), 0o600)).To(Succeed())
		Expect(run(confirmed, hook)).To(MatchError(execinputs.ErrChanged))
		Expect(run(execinputs.With(context.Background(), execinputs.Inputs{}), hook)).To(MatchError(execinputs.ErrChanged))
		Expect(installed).NotTo(BeAnExistingFile())
		Expect(os.WriteFile(source, []byte("[Service]\nExecStart=/bin/true\n[Install]\n"), 0o600)).To(Succeed())
		Expect(run(pin(), hook)).To(Succeed())
	})

	It("isn't for system hooks", func() {
		hook.Scope, hook.Shell = "system", "true"
		_, err := utils.InstallHookPrivilege(hook)
		Expect(err).To(MatchError(ContainSubstring("systemd_user")))
	})
})
