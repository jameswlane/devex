package commands_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Setup config flags", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)

		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"DEVEX_CONFIG", "DEVEX_CONFIG_DIR", "XDG_CONFIG_HOME", "DEVEX_TEAM_CONFIG_DIR", "DEVEX_APPLICATIONS", "DEVEX_SETUP_CONFIG"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("DEVEX_OFFLINE", "true")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")

		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64",
		}))

		base := config.CrossPlatformSettings{HomeDir: home}
		Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())
		var err error
		settings, err = config.LoadCrossPlatformSettings(home)
		Expect(err).NotTo(HaveOccurred())
	})

	writeFile := func(contents string) string {
		path := filepath.Join(GinkgoT().TempDir(), "rig.yaml")
		Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
		return path
	}

	runRootSetup := func(args ...string) (string, error) {
		root := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		var buf bytes.Buffer
		root.SetOut(&buf)
		root.SetErr(&buf)
		root.SetArgs(append([]string{"setup", "--non-interactive", "--dry-run"}, args...))
		stdout, err := captureCmdStdout(root.Execute)
		return stdout + buf.String(), err
	}

	It("previews the applications list of the --config file, not the default selections", func() {
		out, err := runRootSetup("--config", writeFile("applications: [ripgrep]\n"))
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Would install ripgrep"))
		Expect(strings.Count(out, "Would install")).To(Equal(1))
		Expect(out).NotTo(ContainSubstring("Starting automated DevEx setup"))
	})

	It("reads the setup workflow from --setup-config", func() {
		_, err := runRootSetup("--setup-config", writeFile("applications: [ripgrep]\n"))
		Expect(err).To(MatchError(ContainSubstring("metadata.name is required")))
	})
})
