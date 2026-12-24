package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Table dry-run organization policy", func() {
	var (
		home       string
		teamDir    string
		policyPath string
		settings   config.CrossPlatformSettings
	)

	writePolicy := func(contents string) {
		Expect(os.MkdirAll(filepath.Dir(policyPath), 0o750)).To(Succeed())
		Expect(os.WriteFile(policyPath, []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Reset()
		DeferCleanup(viper.Reset)

		home = GinkgoT().TempDir()
		teamDir = filepath.Join(home, "team")
		policyPath = filepath.Join(teamDir, "policy.yaml")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})

		settings = config.CrossPlatformSettings{
			HomeDir: home,
			ApplicationOverrides: []types.CrossPlatformApp{
				{
					Name: "base",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"packages": []string{"base"},
							"options":  map[string]any{"uninstall_command": "base"},
						},
					}},
				},
				{
					Name:      "app",
					Default:   true,
					DependsOn: []string{"base"},
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"packages": []string{"app"},
							"options":  map[string]any{"uninstall_command": "app"},
						},
					}},
				},
			},
		}
	})

	DescribeTable("rejects policy violations before printing a preview",
		func(policy string, mutate func(*config.CrossPlatformSettings), rule, subject string) {
			writePolicy(policy)
			if mutate != nil {
				mutate(&settings)
			}
			var out bytes.Buffer
			err := executeInstallWithOutputAndChannel(context.Background(), []string{"app"}, nil, "", false, true, nil, settings, &out, nil)
			Expect(err).To(MatchError(And(ContainSubstring(rule), ContainSubstring(subject))))
			Expect(out.String()).NotTo(ContainSubstring("Would install"))
		},
		Entry("denied application",
			"version: '1'\napplications:\n  deny: [app]\n",
			nil,
			"applications.deny",
			`"app"`,
		),
		Entry("denied install method",
			"version: '1'\ninstall_methods:\n  deny: [apt]\n",
			nil,
			"install_methods.deny",
			"apt",
		),
		Entry("denied source",
			"version: '1'\nsources:\n  allow: ['https://allowed.example/']\n",
			func(s *config.CrossPlatformSettings) {
				s.ApplicationOverrides[1].Install[0].Config["sources"] = []any{
					map[string]any{
						"name":    "app",
						"uri":     "https://denied.example/apt",
						"key_url": "https://allowed.example/key.gpg",
					},
				}
			},
			"sources.allow",
			"https://denied.example/apt",
		),
	)

	It("rejects a malformed policy file before printing a preview", func() {
		writePolicy("version: [\n")
		var out bytes.Buffer
		err := executeInstallWithOutputAndChannel(context.Background(), []string{"app"}, nil, "", false, true, nil, settings, &out, nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("invalid organization policy"))
		Expect(out.String()).NotTo(ContainSubstring("Would install"))
	})

	It("prints the preview when the policy allows the selection", func() {
		writePolicy("version: '1'\napplications:\n  allow: [app, base]\n")
		var out bytes.Buffer
		err := executeInstallWithOutputAndChannel(context.Background(), []string{"app"}, nil, "", false, true, nil, settings, &out, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("Would install"))
	})
})
