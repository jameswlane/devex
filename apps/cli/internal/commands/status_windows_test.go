package commands

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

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

	It("prints Docker Desktop and docker-users guidance when --fix sees a failed Docker check", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "usermod", "systemctl")
		var out bytes.Buffer
		attemptFixes(context.Background(), &out, docker, &status.AppStatus{
			Issues: []string{"Configuration validation failed"},
		})
		Expect(out.String()).To(And(
			ContainSubstring("Docker Desktop"),
			ContainSubstring("net localgroup docker-users"),
			ContainSubstring("/add"),
			ContainSubstring("Run as administrator"),
			ContainSubstring("sign out and in"),
		))
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("usermod")).To(BeEmpty())
	})

	It("refuses every privileged status fix on Windows without calling sudo", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "usermod", "systemctl")
		var out bytes.Buffer
		attemptFixes(context.Background(), &out, docker, &status.AppStatus{
			Issues: []string{"User not in docker group - requires 'sudo usermod -aG docker $USER'"},
		})
		Expect(out.String()).To(And(
			ContainSubstring("Run as administrator"),
			ContainSubstring("Docker Desktop"),
		))
		err := runPrivilegedStatusCommand(context.Background(), exec.CommandContext(context.Background(), "/usr/bin/systemctl", "start", "docker.service"))
		Expect(err).To(MatchError(utils.ErrWindowsSudoUnsupported))
		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("usermod")).To(BeEmpty())
		Expect(rec.Calls("systemctl")).To(BeEmpty())
	})
})
