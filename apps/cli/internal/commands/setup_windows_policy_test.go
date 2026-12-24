package commands

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Windows prerequisite app policy check", func() {
	var (
		home     string
		teamDir  string
		repo     *mocks.MockRepository
		settings config.CrossPlatformSettings
	)

	writePolicy := func(contents string) {
		GinkgoHelper()
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:           "windows",
			Architecture: "amd64",
		}))
		viper.Reset()
		DeferCleanup(viper.Reset)

		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		teamDir = filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		previous := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
		DeferCleanup(func() { security.SystemOrgPolicyPath = previous })

		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{
			HomeDir: home,
			ApplicationOverrides: []types.CrossPlatformApp{
				{
					Name: "PowerShell",
					Install: []types.InstallOption{{
						Provider:  "winget",
						Platforms: []string{"windows"},
						Config:    map[string]any{"packages": []string{"Microsoft.PowerShell"}},
					}},
				},
				{
					Name: "Windows Terminal",
					Install: []types.InstallOption{{
						Provider:  "winget",
						Platforms: []string{"windows"},
						Config:    map[string]any{"packages": []string{"Microsoft.WindowsTerminal"}},
					}},
				},
			},
		}
	})

	It("returns a policy error for a denied prerequisite app and nil for an allowed one", func() {
		writePolicy("version: '1'\napplications:\n  deny: [PowerShell]\n")

		err := checkWindowsPrerequisiteAppPolicy(context.Background(), settings, repo, "PowerShell")
		Expect(err).To(MatchError(And(
			ContainSubstring("organization policy denied installation:"),
			ContainSubstring(`"PowerShell"`),
		)))

		Expect(checkWindowsPrerequisiteAppPolicy(context.Background(), settings, repo, "Windows Terminal")).To(Succeed())
	})
})
