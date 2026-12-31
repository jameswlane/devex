package commands_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Status Command", func() {
	var (
		mockRepo     *mocks.MockRepository
		mockSettings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		mockRepo = mocks.NewMockRepository()
		mockSettings = config.CrossPlatformSettings{
			HomeDir: "/tmp/test",
		}

		// Add test applications to repository
		testApp := types.AppConfig{
			BaseConfig: types.BaseConfig{
				Name:        "git",
				Description: "Version control system",
				Category:    "development",
			},
			InstallMethod:    "apt",
			InstallCommand:   "git",
			UninstallCommand: "git",
			Dependencies:     []string{"curl"},
		}
		_ = mockRepo.SaveApp(testApp)
	})

	Describe("Command Creation", func() {
		It("should create status command with correct structure", func() {
			cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
			Expect(cmd).NotTo(BeNil())
			Expect(cmd.Use).To(Equal("status"))
			Expect(cmd.Short).To(ContainSubstring("Check the status"))
		})

		It("should have all required flags", func() {
			cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)

			appFlag := cmd.Flags().Lookup("app")
			Expect(appFlag).NotTo(BeNil())

			allFlag := cmd.Flags().Lookup("all")
			Expect(allFlag).NotTo(BeNil())

			categoryFlag := cmd.Flags().Lookup("category")
			Expect(categoryFlag).NotTo(BeNil())

			formatFlag := cmd.Flags().Lookup("format")
			Expect(formatFlag).NotTo(BeNil())

			verboseFlag := cmd.Flags().Lookup("verbose")
			Expect(verboseFlag).NotTo(BeNil())

			fixFlag := cmd.Flags().Lookup("fix")
			Expect(fixFlag).NotTo(BeNil())
		})
	})

	Describe("AppStatus Structure", func() {
		It("should have correct JSON tags", func() {
			appStatus := status.AppStatus{
				Name:              "test-app",
				Installed:         true,
				Version:           "1.0.0",
				LatestVersion:     "1.1.0",
				InstallMethod:     "apt",
				InstallDate:       &time.Time{},
				Status:            "healthy",
				Issues:            []string{},
				Dependencies:      []status.DependencyStatus{},
				Services:          []status.ServiceStatus{},
				PathStatus:        true,
				ConfigStatus:      true,
				HealthCheckResult: "healthy",
			}

			jsonData, err := json.Marshal(appStatus)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(jsonData)).To(ContainSubstring("\"name\":\"test-app\""))
			Expect(string(jsonData)).To(ContainSubstring("\"installed\":true"))
			Expect(string(jsonData)).To(ContainSubstring("\"status\":\"healthy\""))
		})
	})

	Describe("Status Checking Logic", func() {
		Context("when checking single application", func() {
			It("should return status for existing app", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "git", "--format", "json"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})

			It("should handle non-existent app gracefully", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "nonexistent", "--format", "json"})

				err := cmd.Execute()
				Expect(err).To(MatchError(ContainSubstring("1 requested application(s) are not known to DevEx")))
			})
		})

		Context("with the real repository", func() {
			var (
				realRepo     types.Repository
				realSettings config.CrossPlatformSettings
			)

			BeforeEach(func() {
				db := datastore.NewInMemorySQLite()
				DeferCleanup(func() {
					Expect(db.Close()).To(Succeed())
				})
				realRepo = repository.NewRepository(db)
				Expect(realRepo).NotTo(BeNil())
				realSettings = config.CrossPlatformSettings{
					ApplicationOverrides: []types.CrossPlatformApp{
						{
							Name: "curl",
							Install: []types.InstallOption{{
								Provider: "apt",
								Config:   map[string]any{"packages": []string{"curl"}},
							}},
						},
					},
				}
			})

			It("checks a tracked app", func() {
				Expect(realRepo.AddApp("git")).To(Succeed())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--app", "git", "--no-tui", "--format", "json"})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring(`"name": "git"`))
			})

			It("falls back to the catalog for an untracked app", func() {
				app, err := realRepo.GetApp("curl")
				Expect(err).NotTo(HaveOccurred())
				Expect(app).To(BeNil())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--app", "curl", "--no-tui", "--format", "json"})

				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring(`"name": "curl"`))
				Expect(output).To(ContainSubstring(`"install_method": "apt"`))
			})

			It("fills in install details for an app tracked by name only", func() {
				// Setup records only the application name in the database.
				Expect(realRepo.AddApp("curl")).To(Succeed())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--app", "curl", "--format", "json"})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring(`"install_method": "apt"`))
				Expect(output).NotTo(ContainSubstring("Invalid install method"))
			})

			It("prints an empty JSON list for an unknown app and keeps stdout parseable", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--app", "unknown-app", "--format", "json"})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).To(HaveOccurred())
				var results []map[string]any
				Expect(json.Unmarshal([]byte(output), &results)).To(Succeed(), "stdout: %q", output)
				Expect(results).To(BeEmpty())
			})

			It("checks every tracked app when no flags are given", func() {
				Expect(realRepo.AddApp("curl")).To(Succeed())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--format", "json"})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring(`"name": "curl"`))
				Expect(output).To(ContainSubstring(`"install_method": "apt"`))
			})

			It("says there is nothing to check when no flags are given and nothing is tracked", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring("No applications to check"))
			})

			It("reports a tracked app missing from the configuration as unknown, not as an error", func() {
				Expect(realRepo.AddApp("removed-from-config")).To(Succeed())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--all", "--format", "json"})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring(`"status": "unknown"`))
				Expect(output).To(ContainSubstring("not in the DevEx configuration"))
			})

			It("resolves a tracked app from applications defined by --config", func() {
				viper.Set("applications", []any{map[string]any{
					"name": "config-only-tool",
					"install": []any{map[string]any{
						"provider": "apt",
						"apt":      map[string]any{"packages": []string{"config-only-tool"}},
					}},
				}})
				DeferCleanup(viper.Reset)
				Expect(realRepo.AddApp("config-only-tool")).To(Succeed())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--all", "--format", "json"})

				var err error
				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(ContainSubstring(`"name": "config-only-tool"`))
				Expect(output).To(ContainSubstring(`"install_method": "apt"`))
				Expect(output).NotTo(ContainSubstring("not in the DevEx configuration"))
			})

			It("reports an unknown app without panicking", func() {
				app, err := realRepo.GetApp("unknown-app")
				Expect(err).NotTo(HaveOccurred())
				Expect(app).To(BeNil())
				cmd := commands.NewStatusCmdWithPluginProvider(realRepo, realSettings, nil)
				cmd.SetArgs([]string{"--app", "unknown-app", "--no-tui"})

				output := captureStatusStdout(func() {
					err = cmd.Execute()
				})

				// The warning goes to stderr; the command fails so scripts notice.
				Expect(err).To(MatchError(ContainSubstring("not known to DevEx")))
				Expect(output).NotTo(ContainSubstring("Unknown application"))
				Expect(output).To(ContainSubstring("No applications to check"))
			})
		})

		Context("when checking multiple applications", func() {
			It("should handle comma-separated app list", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "git,curl", "--format", "json"})

				// git is checked; curl is not in this catalog, so the command fails.
				err := cmd.Execute()
				Expect(err).To(MatchError(ContainSubstring("1 requested application(s) are not known to DevEx")))
			})
		})

		Context("when checking all applications", func() {
			It("should check all installed apps", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--all", "--format", "json"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("when checking by category", func() {
			It("should filter apps by category", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--category", "development", "--format", "json"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})

	Describe("Output Formats", func() {
		Context("JSON output", func() {
			It("should produce valid JSON", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "git", "--format", "json"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("YAML output", func() {
			It("should produce YAML format", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "git", "--format", "yaml"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})
		})

		Context("Table output", func() {
			It("should produce table format", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "git", "--format", "table"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})

			It("should handle verbose mode", func() {
				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "git", "--verbose"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})

	Describe("Dependency Status", func() {
		It("should check dependency installation", func() {
			depStatus := status.DependencyStatus{
				Name:      "curl",
				Installed: true,
				Version:   "7.68.0",
			}

			Expect(depStatus.Name).To(Equal("curl"))
			Expect(depStatus.Installed).To(BeTrue())
			Expect(depStatus.Version).To(Equal("7.68.0"))
		})
	})

	Describe("Service Status", func() {
		It("should track service status", func() {
			svcStatus := status.ServiceStatus{
				Name:   "docker.service",
				Active: true,
				Status: "active",
			}

			Expect(svcStatus.Name).To(Equal("docker.service"))
			Expect(svcStatus.Active).To(BeTrue())
			Expect(svcStatus.Status).To(Equal("active"))
		})
	})

	Describe("Fix Functionality", func() {
		It("should attempt fixes when requested", func() {
			cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
			cmd.SetArgs([]string{"--app", "git", "--fix"})

			err := cmd.Execute()
			Expect(err).NotTo(HaveOccurred())
		})
	})

	Describe("Error Handling", func() {
		Context("with invalid install method", func() {
			It("reports an unavailable provider as a failed status check", func() {
				// Add app with invalid install method
				invalidApp := types.AppConfig{
					BaseConfig: types.BaseConfig{
						Name:     "invalid-app",
						Category: "test",
					},
					InstallMethod: "invalid-method",
				}
				_ = mockRepo.SaveApp(invalidApp)

				cmd := commands.NewStatusCmdWithPluginProvider(mockRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--app", "invalid-app", "--format", "json"})

				var err error
				output := captureStatusStdout(func() { err = cmd.Execute() })
				Expect(err).To(HaveOccurred())
				Expect(output).To(ContainSubstring("plugin_unavailable"))
			})
		})

		Context("with repository errors", func() {
			It("should handle database errors", func() {
				failingRepo := &mocks.FailingMockRepository{}
				cmd := commands.NewStatusCmdWithPluginProvider(failingRepo, mockSettings, nil)
				cmd.SetArgs([]string{"--all", "--no-tui"})

				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
			})
		})
	})

	Describe("Version Detection", func() {
		It("should detect versions for common applications", func() {
			// This would test the getVersionCommand function
			// We'd need to export it or create a test helper
			Skip("Version detection requires system commands")
		})
	})

	Describe("Health Checks", func() {
		It("should perform application-specific health checks", func() {
			// This would test runHealthCheck function
			// We'd need to mock the health check commands
			Skip("Health checks require system commands")
		})
	})

	Describe("PATH Verification", func() {
		It("should check if applications are in PATH", func() {
			// This would test checkInPath function
			// We'd need to mock exec.LookPath
			Skip("PATH verification requires system commands")
		})
	})
})

func captureStatusStdout(fn func()) string {
	oldStdout := os.Stdout
	readPipe, writePipe, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	os.Stdout = writePipe
	defer func() {
		os.Stdout = oldStdout
	}()

	fn()

	Expect(writePipe.Close()).To(Succeed())
	output, err := io.ReadAll(readPipe)
	Expect(err).NotTo(HaveOccurred())
	Expect(readPipe.Close()).To(Succeed())
	return string(output)
}

var _ = Describe("Plain status diagnostics", func() {
	It("reports the Git health and integrity issues that --fix reports", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
			"apt": {Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}},
		}))
		// No ~/.gitconfig and no tool-git plugin in this HOME.
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)

		db := datastore.NewInMemorySQLite()
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
		repo := repository.NewRepository(db)
		Expect(repo.AddApp("git")).To(Succeed())
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{{
			Name:     "git",
			Category: "development",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config:   map[string]any{"packages": []string{"git"}},
			}},
		}}}

		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--app", "git", "--format", "json"})
		Expect(cmd.Execute()).To(Succeed())

		var results []status.AppStatus
		Expect(json.Unmarshal(out.Bytes(), &results)).To(Succeed(), out.String())
		Expect(results).To(HaveLen(1))
		Expect(results[0].Installed).To(BeTrue())
		Expect(results[0].Status).To(Equal("warning"))
		Expect(results[0].Issues).To(ContainElement("Git configuration file missing (~/.gitconfig)"))
		Expect(results[0].Issues).To(ContainElement(ContainSubstring("tool-git is not installed; install it with 'devex plugin install tool-git'")))
	})
})

var _ = Describe("Plain status dependency diagnostics", func() {
	It("checks a dependency defined only by --config through its provider", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
			"apt": {Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}},
		}))
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)
		// The dependency is not on PATH, so only its provider can find it.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		viper.Set("applications", []any{map[string]any{
			"name": "config-only-dep",
			"install": []any{map[string]any{
				"provider": "apt",
				"apt":      map[string]any{"packages": []string{"config-only-dep"}},
			}},
		}})
		DeferCleanup(viper.Reset)

		db := datastore.NewInMemorySQLite()
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
		repo := repository.NewRepository(db)
		Expect(repo.AddApp("needs-dep")).To(Succeed())
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{{
			Name:      "needs-dep",
			DependsOn: []string{"config-only-dep"},
			Install: []types.InstallOption{{
				Provider: "apt",
				Config:   map[string]any{"packages": []string{"needs-dep"}},
			}},
		}}}

		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--app", "needs-dep", "--format", "json"})
		err := cmd.Execute()

		var results []status.AppStatus
		Expect(json.Unmarshal(out.Bytes(), &results)).To(Succeed(), out.String())
		Expect(results).To(HaveLen(1))
		Expect(results[0].Dependencies).To(ConsistOf(HaveField("Installed", BeTrue())))
		Expect(results[0].Issues).NotTo(ContainElement("Missing dependency: config-only-dep"))
		Expect(err).NotTo(HaveOccurred())
	})
})

var _ = Describe("Status error summary", func() {
	It("returns nil when every application is healthy, warned, or unknown", func() {
		Expect(commands.StatusErrorSummary([]status.AppStatus{
			{Name: "git", Status: "healthy"},
			{Name: "fzf", Status: "warning"},
			{Name: "gone", Status: "unknown"},
		})).To(Succeed())
	})

	It("counts missing and failed applications so the command exits non-zero", func() {
		err := commands.StatusErrorSummary([]status.AppStatus{
			{Name: "git", Status: "healthy"},
			{Name: "bat", Status: "not_installed"},
			{Name: "docker", Status: "error"},
		})
		Expect(err).To(MatchError("2 of 3 application(s) not installed or in error (1 not installed, 1 errors)"))
	})
})
