package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Setup dry-run organization policy with applications and vcs-host", func() {
	var (
		home     string
		teamDir  string
		settings config.CrossPlatformSettings
	)

	writePolicy := func(contents string) {
		GinkgoHelper()
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
	}

	runSetupDryRun := func(apps ...any) (cmdOut, stdout string, err error) {
		GinkgoHelper()
		viper.Set("dry-run", true)
		viper.Set("applications", apps)
		viper.Set("stack", map[string]any{"vcs-host": "github"})

		var buf bytes.Buffer
		stdout = sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := NewSetupCmd(mocks.NewMockRepository(), settings)
			cmd.SetOut(&buf)
			cmd.SetErr(&buf)
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			cmd.SetArgs([]string{"--non-interactive"})
			err = cmd.Execute()
		})
		return buf.String(), stdout, err
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)

		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		// Empty PATH ensures host binaries such as gh are not detected as
		// already installed on the machine running the test.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())

		teamDir = filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		previousSystemPolicy := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
		DeferCleanup(func() { security.SystemOrgPolicyPath = previousSystemPolicy })

		ubuntu := platform.DetectionResult{
			OS:           "linux",
			Distribution: "ubuntu",
			Version:      "24.04",
			Architecture: "amd64",
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))

		base := config.CrossPlatformSettings{HomeDir: home}
		Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())
		var err error
		settings, err = config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
	})

	It("reports denials for both listed apps and vcs-host prerequisites in one error before any preview", func() {
		writePolicy("version: '1'\napplications:\n  deny: [ripgrep, 'GitHub CLI']\n")

		cmdOut, stdout, err := runSetupDryRun("ripgrep")

		Expect(err).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"ripgrep"`),
			ContainSubstring(`"GitHub CLI"`),
		)))
		Expect(strings.Count(err.Error(), "organization policy denied installation:")).To(Equal(1))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Would install ripgrep"))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Required by vcs-host"))
	})

	It("denies a vcs-host prerequisite without printing the application preview", func() {
		writePolicy("version: '1'\napplications:\n  deny: ['GitHub CLI']\n")

		cmdOut, stdout, err := runSetupDryRun("ripgrep")

		Expect(err).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"GitHub CLI"`),
		)))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Would install ripgrep"))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Required by vcs-host"))
	})

	It("reports a denied app once when it is both listed and required by vcs-host", func() {
		writePolicy("version: '1'\napplications:\n  deny: ['GitHub CLI']\n")

		cmdOut, stdout, err := runSetupDryRun("GitHub CLI")

		Expect(err).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"GitHub CLI"`),
		)))
		Expect(strings.Count(err.Error(), `"GitHub CLI"`)).To(Equal(1))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Would install GitHub CLI"))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Required by vcs-host"))
	})

	It("checks a prerequisite that the list defines differently before the preview", func() {
		writePolicy("version: '1'\ninstall_methods:\n  deny: [mise]\n")
		settings.ApplicationOverrides = []types.CrossPlatformApp{{
			Name: "GitHub CLI",
			Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": "gh", "version": "2"}}},
			}},
		}}

		cmdOut, stdout, err := runSetupDryRun(map[string]any{
			"name": "GitHub CLI",
			"install": []any{map[string]any{
				"provider": "apt",
				"apt":      map[string]any{"packages": []any{"gh"}},
			}},
		})

		Expect(err).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring("install_methods.deny"),
		)))
		Expect(cmdOut + stdout).NotTo(ContainSubstring("Would install GitHub CLI"))
	})

	It("prints both the application preview and vcs-host preview when nothing is denied", func() {
		cmdOut, stdout, err := runSetupDryRun("ripgrep")

		Expect(err).NotTo(HaveOccurred())
		Expect(cmdOut).To(ContainSubstring("Would install ripgrep"))
		Expect(stdout).To(ContainSubstring("Required by vcs-host: GitHub CLI"))
	})
})
