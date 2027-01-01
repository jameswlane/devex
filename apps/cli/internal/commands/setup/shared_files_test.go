package setup

import (
	"encoding/json"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Setup shared config_files warnings", func() {
	It("renders shared destination warnings in the setup plan for planned and installed apps", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dest := filepath.Join(home, ".setup-shared.conf")

		configDefault := func(name string) types.CrossPlatformApp {
			return types.CrossPlatformApp{
				Name:    name,
				Default: true,
				Install: []types.InstallOption{{
					Provider:    types.InstallMethodConfig,
					ConfigFiles: []types.ConfigFile{{Source: name + ".conf", Destination: "~/.setup-shared.conf"}},
				}},
			}
		}

		repo := mocks.NewMockRepository()
		installedApp := configDefault("already-there")
		installedApp.Default = false
		Expect(repo.AddApp(installedApp.Name)).To(Succeed())
		encoded, err := json.Marshal(installedApp)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:"+installedApp.Name, string(encoded))).To(Succeed())

		model := &SetupModel{
			step: StepConfirmation,
			system: SystemInfo{
				shells:           []string{"bash"},
				detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"},
			},
			repo: repo,
			settings: config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{
					configDefault("setup-a"),
					configDefault("setup-b"),
				},
			},
		}

		rendered := model.renderInstallPlan()
		Expect(rendered).To(ContainSubstring("already-there, setup-a and setup-b can all write " + dest))
	})
})
