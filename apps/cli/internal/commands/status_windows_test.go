package commands

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Status permissions and fixes on Windows", func() {
	docker := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "docker"}}

	It("does not report Unix SSH mode issues for git on Windows", func() {
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)
		sshDir := filepath.Join(home, ".ssh")
		Expect(os.MkdirAll(sshDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(sshDir, "id_ed25519"), []byte("key"), 0o600)).To(Succeed())

		git := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "git"}}
		Expect(checkAppPermissions(context.Background(), git)).To(BeEmpty())
	})

	It("points to the terminal settings when zsh cannot become the login shell", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		Expect(switchToZsh()).To(MatchError(ContainSubstring("Windows Terminal: Settings > Startup > Default profile")))
	})

	It("does not report Linux docker group issues on Windows", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "groups")
		Expect(checkAppPermissions(context.Background(), docker)).To(BeEmpty())
		Expect(rec.Calls("groups")).To(BeEmpty())
		Expect(rec.Calls("sudo")).To(BeEmpty())
	})

	DescribeTable("says how to fix Docker without calling sudo", func(issue string) {
		rec := sdktest.NewRecorder(GinkgoT(), "usermod", "systemctl")
		var out bytes.Buffer
		attemptFixes(context.Background(), &out, docker, &status.AppStatus{Issues: []string{issue}})
		for _, advice := range []string{"Docker Desktop", "net localgroup docker-users", "/add", "Run as administrator", "sign out and in"} {
			Expect(out.String()).To(ContainSubstring(advice))
		}
		start := exec.CommandContext(context.Background(), "/usr/bin/systemctl", "start", "docker.service")
		Expect(runPrivilegedStatusCommand(context.Background(), start)).To(MatchError(utils.ErrWindowsSudoUnsupported))
		for _, command := range []string{"sudo", "usermod", "systemctl"} {
			Expect(rec.Calls(command)).To(BeEmpty(), command)
		}
	},
		Entry("failed Docker check", "Configuration validation failed"),
		Entry("no access to the engine", string(dockerdesktop.Denied)),
		Entry("missing docker group", "User not in docker group - requires 'sudo usermod -aG docker $USER'"),
	)
})
