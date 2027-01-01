package agentapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	sharedToolFile    = ".toolrc"
	sharedToolDest    = "~/" + sharedToolFile
	sharedOtherDest   = "~/.other.conf"
	sharedNvimDest    = "~/.config/nvim/plugin/after/transparency.lua"
	sharedAppA        = "app-a"
	sharedAppB        = "app-b"
	sharedSrcA        = "a.conf"
	sharedSrcB        = "b.conf"
	sharedBothWrite   = "can both write"
	sharedCatalogSrc  = "bundled"
	sharedLinuxOS     = "linux"
	diagFieldSeverity = "Severity"
	diagFieldCategory = "Category"
	diagFieldMessage  = "Message"
)

func sharedDiagMatcher(msgMatcher OmegaMatcher) OmegaMatcher {
	return And(
		HaveField(diagFieldSeverity, agentapi.SeverityWarning),
		HaveField(diagFieldCategory, agentapi.CategoryApplicationConflict),
		HaveField(diagFieldMessage, msgMatcher),
	)
}

func configApp(name, source, dest string, isDefault bool) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name:    name,
		Default: isDefault,
		Install: []types.InstallOption{{
			Provider:    types.InstallMethodConfig,
			ConfigFiles: []types.ConfigFile{{Source: source, Destination: dest}},
		}},
	}
}

func recordInstalledApp(repo *mocks.MockRepository, app types.CrossPlatformApp) {
	GinkgoHelper()
	Expect(repo.AddApp(app.Name)).To(Succeed())
	data, err := json.Marshal(app)
	Expect(err).NotTo(HaveOccurred())
	Expect(repo.Set("installed-app-definition:"+app.Name, string(data))).To(Succeed())
}

func writeUserConfigApp(settings config.CrossPlatformSettings, name, dest string, isDefault bool) {
	GinkgoHelper()
	file := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", name+".yaml")
	Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
	content := fmt.Sprintf(
		"name: %s\ndescription: %s\ncategory: tools\ndefault: %t\ninstall:\n  - provider: config\n    config_files:\n      - source: %s.conf\n        destination: %s\n",
		name, name, isDefault, name, dest,
	)
	Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
}

func loadCLIApplicationsYAML(home, body string) string {
	GinkgoHelper()
	file := filepath.Join(home, "config.yaml")
	Expect(os.WriteFile(file, []byte(body), 0o600)).To(Succeed())
	viper.SetConfigFile(file)
	Expect(viper.ReadInConfig()).To(Succeed())
	return file
}

var _ = Describe("Shared config_files warnings", func() {
	var (
		home     string
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings = config.CrossPlatformSettings{HomeDir: home}
	})

	Describe("ValidateConfig and ValidateConfigFiles", func() {
		It("warns once per shared destination for listed apps, stays valid under --strict, and writes nothing", func() {
			dest := filepath.Join(home, sharedToolFile)
			file := loadCLIApplicationsYAML(home, fmt.Sprintf(`applications:
  - name: app-a
    install:
      - provider: config
        config_files:
          - source: a.conf
            destination: %s
  - name: app-b
    install:
      - provider: config
        config_files:
          - source: b.conf
            destination: %s
`, sharedToolDest, dest))

			before := snapshot(home)
			for _, strict := range []bool{false, true} {
				result, err := agentapi.ValidateConfig(context.Background(), settings, strict)
				Expect(err).NotTo(HaveOccurred())
				Expect(result.Valid).To(BeTrue(), "strict=%t diagnostics=%v", strict, result.Diagnostics)
				Expect(result.Errors).To(Equal(0))
				Expect(result.Warnings).To(Equal(1))
				Expect(result.Diagnostics).To(ConsistOf(And(
					sharedDiagMatcher(ContainSubstring("app-a and app-b can both write "+dest)),
					HaveField("File", file),
					HaveField("Field", "applications"),
				)))

				encoded, err := json.Marshal(result)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(encoded)).To(ContainSubstring(`"severity":"warning"`))
				Expect(string(encoded)).To(ContainSubstring(`"category":"application_conflict"`))
			}
			Expect(snapshot(home)).To(Equal(before))
		})

		It("resolves catalog names referenced in the applications list", func() {
			DeferCleanup(types.PinCatalogOSForTesting(sharedLinuxOS))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: sharedLinuxOS, Distribution: "ubuntu", DistributionLike: []string{"debian"},
			}))
			bundled, err := config.BundledApplications()
			Expect(err).NotTo(HaveOccurred())
			settings.Catalog = &catalog.Result{Source: sharedCatalogSrc, Apps: bundled}

			loadCLIApplicationsYAML(home, fmt.Sprintf(`applications:
  - neovim
  - name: custom-nvim
    install:
      - provider: config
        config_files:
          - source: custom.lua
            destination: %s
`, sharedNvimDest))

			result, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeTrue())
			Expect(result.Warnings).To(Equal(1))
			Expect(result.Diagnostics).To(ContainElement(sharedDiagMatcher(
				And(ContainSubstring("Neovim"), ContainSubstring("custom-nvim")),
			)))
		})

		It("checks default apps when there is no applications list and ignores merely available apps", func() {
			writeUserConfigApp(settings, "avail-a", sharedOtherDest, false)
			writeUserConfigApp(settings, "avail-b", sharedOtherDest, false)

			clean, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(clean.Valid).To(BeTrue())
			Expect(clean.Warnings).To(Equal(0))

			writeUserConfigApp(settings, "def-a", sharedToolDest, true)
			writeUserConfigApp(settings, "def-b", sharedToolDest, true)

			warned, err := agentapi.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(warned.Valid).To(BeTrue())
			Expect(warned.Errors).To(Equal(0))
			Expect(warned.Warnings).To(Equal(1))
			Expect(warned.Diagnostics).To(ConsistOf(And(
				sharedDiagMatcher(ContainSubstring("def-a and def-b can both write")),
				HaveField("File", "def-a"),
				HaveField("Field", "config_files"),
			)))
		})
	})

	It("follows the dependencies of listed apps, as an install does", func() {
		writeUserConfigApp(settings, sharedAppB, sharedToolDest, false)
		loadCLIApplicationsYAML(home, `applications:
  - name: app-a
    install:
      - provider: config
        depends_on: [app-b, app-a, unknown-app]
        config_files:
          - source: a.conf
            destination: ~/.toolrc
`)

		result, err := agentapi.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(
			sharedDiagMatcher(ContainSubstring("app-a and app-b can both write " + filepath.Join(home, sharedToolFile)))))
	})

	Describe("Install plans and digests", func() {
		var repo *readSpy

		BeforeEach(func() {
			repo = &readSpy{Repository: mocks.NewMockRepository()}
			settings.ApplicationOverrides = []types.CrossPlatformApp{
				configApp(sharedAppA, sharedSrcA, sharedToolDest, false),
				configApp(sharedAppB, sharedSrcB, filepath.Join(home, sharedToolFile), false),
				configApp("other", "o.conf", sharedOtherDest, false),
			}
		})

		It("warns for two planned apps with the same destination and yields identical digests across runs", func() {
			dest := filepath.Join(home, sharedToolFile)
			before := snapshot(home)

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA, sharedAppB},
				Repo:  repo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Warnings).To(ContainElement(ContainSubstring("app-a and app-b can both write " + dest)))

			data, err := json.Marshal(plan)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("app-a and app-b can both write"))

			first, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA, sharedAppB},
				Repo:  repo,
			}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())

			second, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA, sharedAppB},
				Repo:  repo,
			}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())

			Expect(second.Digest).To(Equal(first.Digest))
			Expect(second.Plan.Warnings).To(Equal(first.Plan.Warnings))
			Expect(repo.writes).To(BeZero())
			Expect(snapshot(home)).To(Equal(before))
		})

		It("drops the warning in the plan and in validation once conflict_choices keeps one copy", func() {
			settings.ApplicationOverrides[0].Default = true
			settings.ApplicationOverrides[1].Default = true
			warnings := func() ([]string, []agentapi.Diagnostic) {
				GinkgoHelper()
				plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{sharedAppA, sharedAppB}, Repo: repo})
				Expect(err).NotTo(HaveOccurred())
				result, err := agentapi.ValidateConfigFiles(context.Background(), settings, nil, true)
				Expect(err).NotTo(HaveOccurred())
				return plan.Warnings, result.Diagnostics
			}
			planned, validated := warnings()
			Expect(planned).To(ContainElement(ContainSubstring(sharedBothWrite)))
			Expect(validated).To(ContainElement(sharedDiagMatcher(ContainSubstring(sharedBothWrite))))

			viper.Set("conflict_choices", []any{map[string]any{"file": sharedToolDest, "keep": sharedAppA}})
			planned, validated = warnings()
			Expect(planned).To(ContainElement(ContainSubstring("Left out app-b's copy")))
			Expect(planned).NotTo(ContainElement(ContainSubstring(sharedBothWrite)))
			Expect(validated).NotTo(ContainElement(sharedDiagMatcher(ContainSubstring(sharedBothWrite))))
		})

		It("warns for a planned app conflicting with an installed app recorded via definition or configfiles record", func() {
			dest := filepath.Join(home, sharedToolFile)
			mockRepo := mocks.NewMockRepository()
			recordInstalledApp(mockRepo, configApp("installed-def", "d.conf", sharedToolDest, false))

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA},
				Repo:  mockRepo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Warnings).To(ContainElement(ContainSubstring("app-a and installed-def can both write " + dest)))

			By("also checking managed-file records when no recorded definition exists")
			recordOnlyRepo := mocks.NewMockRepository()
			Expect(recordOnlyRepo.AddApp("installed-rec")).To(Succeed())
			source := filepath.Join(home, "rec-source.conf")
			Expect(os.WriteFile(source, []byte("hello"), 0o600)).To(Succeed())
			applied := configfiles.Apply(context.Background(), "installed-rec", []types.ConfigFile{{
				Source:      source,
				Destination: dest,
			}}, false, nil)
			Expect(applied.Warnings).To(BeEmpty())

			before := snapshot(home)
			planRec, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA},
				Repo:  recordOnlyRepo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(planRec.Warnings).To(ContainElement(ContainSubstring("app-a and installed-rec can both write " + dest)))
			Expect(snapshot(home)).To(Equal(before))
		})

		It("warns when a planned app still has a copy at a destination that its new definition dropped", func() {
			mockRepo := mocks.NewMockRepository()
			recordInstalledApp(mockRepo, configApp(sharedAppA, sharedSrcA, sharedToolDest, false))
			source := filepath.Join(home, "old-source.conf")
			Expect(os.WriteFile(source, []byte("old"), 0o600)).To(Succeed())
			applied := configfiles.Apply(context.Background(), sharedAppA, []types.ConfigFile{{
				Source: source, Destination: sharedToolDest,
			}}, false, nil)
			Expect(applied.Warnings).To(BeEmpty())
			settings.ApplicationOverrides[0] = configApp(sharedAppA, sharedSrcA, "~/.moved.conf", false)

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA, sharedAppB},
				Repo:  mockRepo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Warnings).To(ContainElement(ContainSubstring("app-a and app-b can both write " + filepath.Join(home, sharedToolFile))))
		})

		It("does not warn for two already-installed apps when neither is in the plan", func() {
			mockRepo := mocks.NewMockRepository()
			recordInstalledApp(mockRepo, configApp("inst-a", sharedSrcA, sharedToolDest, false))
			recordInstalledApp(mockRepo, configApp("inst-b", sharedSrcB, sharedToolDest, false))

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{"other"},
				Repo:  mockRepo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Warnings).NotTo(ContainElement(ContainSubstring(sharedBothWrite)))
		})

		It("does not warn when reinstalling an app or when its planned definition drops the old shared destination", func() {
			mockRepo := mocks.NewMockRepository()
			recordInstalledApp(mockRepo, configApp(sharedAppA, sharedSrcA, sharedToolDest, false))

			reinstall, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
				Names: []string{sharedAppA},
				Repo:  mockRepo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(reinstall.Warnings).NotTo(ContainElement(ContainSubstring(sharedBothWrite)))

			By("using the planned definition instead of the installed one when the app moves destinations")
			recordInstalledApp(mockRepo, configApp("inst-b", sharedSrcB, sharedToolDest, false))
			movedSettings := config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{
					configApp(sharedAppA, sharedSrcA, sharedOtherDest, false),
				},
			}
			moved, err := agentapi.PlanInstall(context.Background(), movedSettings, agentapi.PlanRequest{
				Names: []string{sharedAppA},
				Repo:  mockRepo,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(moved.Warnings).NotTo(ContainElement(ContainSubstring(sharedBothWrite)))
		})
	})

	Describe("Embedded catalog defaults", func() {
		It("has no shared config_files destinations on linux, darwin, and windows", func() {
			bundled, err := config.BundledApplications()
			Expect(err).NotTo(HaveOccurred())
			Expect(bundled).NotTo(BeEmpty())

			platforms := []struct {
				goos   string
				result platform.DetectionResult
			}{
				{goos: sharedLinuxOS, result: platform.DetectionResult{OS: sharedLinuxOS, Distribution: "ubuntu", DistributionLike: []string{"debian"}}},
				{goos: "darwin", result: platform.DetectionResult{OS: "macos"}},
				{goos: "windows", result: platform.DetectionResult{OS: "windows"}},
			}

			for _, target := range platforms {
				restoreOS := types.PinCatalogOSForTesting(target.goos)
				restorePlatform := types.PinCatalogPlatformForTesting(target.result)

				var defaults []types.CrossPlatformApp
				for _, app := range bundled {
					if app.Default && app.IsSupported() {
						defaults = append(defaults, app)
					}
				}
				Expect(configfiles.SharedDestinations(defaults)).To(BeEmpty(), "shared destination in bundled defaults on %s", target.goos)

				valSettings := config.CrossPlatformSettings{
					HomeDir: home,
					Catalog: &catalog.Result{Source: sharedCatalogSrc, Apps: bundled},
				}
				valResult, err := agentapi.ValidateConfigFiles(context.Background(), valSettings, bundled, true)
				Expect(err).NotTo(HaveOccurred(), target.goos)
				for _, diag := range valResult.Diagnostics {
					Expect(diag.Message).NotTo(ContainSubstring("reverse install order"), "unexpected shared warning on %s: %+v", target.goos, diag)
				}

				restorePlatform()
				restoreOS()
			}
		})
	})
})
