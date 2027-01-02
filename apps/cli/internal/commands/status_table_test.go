package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/fatih/color"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func statusProbe(ctx context.Context, app types.AppConfig) (bool, error) {
	installed, _, err := statusProbeWithVersion(ctx, app)
	return installed, err
}

func probeAppInstalled(ctx context.Context, app types.AppConfig) (bool, error) {
	installed, _, err := probeAppInstalledWithVersion(ctx, app)
	return installed, err
}

func packagesOrCopyInstalled(ctx context.Context, installer types.BaseInstaller, app types.AppConfig) (bool, error) {
	installed, _, err := packagesOrCopyInstalledWithVersion(ctx, installer, app)
	return installed, err
}

func statusDiagnostics(repo types.Repository, verbose bool) agentapi.StatusDiagnose {
	return statusDiagnosticsWithVersions(repo, verbose, nil)
}

type versionedFakeInstaller struct {
	version string
}

func (f *versionedFakeInstaller) Install(string, types.Repository) error   { return nil }
func (f *versionedFakeInstaller) Uninstall(string, types.Repository) error { return nil }
func (f *versionedFakeInstaller) IsInstalled(string) (bool, error)         { return true, nil }
func (f *versionedFakeInstaller) IsInstalledWithVersion(string) (bool, string, error) {
	return true, f.version, nil
}
func (f *versionedFakeInstaller) IsInstalledItem(string, map[string]any) (bool, error) {
	return true, nil
}
func (f *versionedFakeInstaller) IsInstalledItemVersion(string, map[string]any) (bool, string, error) {
	return true, f.version, nil
}

var _ = Describe("Status table next step and plugin versions (#1756)", func() {
	BeforeEach(func() {
		prevNoColor := color.NoColor
		color.NoColor = true
		DeferCleanup(func() { color.NoColor = prevNoColor })
	})

	Describe("outputTable", func() {
		DescribeTable("prints actionable next steps without --verbose and never repeats them in --verbose", func(issue string) {
			results := []status.AppStatus{{
				Name:          "Docker",
				Installed:     true,
				Version:       "4.37.1",
				InstallMethod: "vendor",
				Status:        "warning",
				Issues:        []string{issue},
			}}

			plain := sdktest.CaptureStdout(GinkgoT(), func() { outputTable(results, false) })
			Expect(plain).To(ContainSubstring("  • " + issue + "\n"))
			Expect(strings.Count(plain, "  • "+issue)).To(Equal(1))

			verbose := sdktest.CaptureStdout(GinkgoT(), func() { outputTable(results, true) })
			Expect(strings.Count(verbose, "  • "+issue)).To(Equal(1))
		},
			Entry("Docker Desktop new terminal", string(dockerdesktop.NewTerminal)),
			Entry("Docker Desktop first start", string(dockerdesktop.FirstStart)),
			Entry("Docker Desktop needs start", string(dockerdesktop.NeedsStart)),
			Entry("Docker Desktop needs restart", string(dockerdesktop.NeedsRestart)),
			Entry("Docker Desktop starting", string(dockerdesktop.Starting)),
			Entry("Docker Desktop denied", string(dockerdesktop.Denied)),
			Entry("Windows restart required", "Restart Windows to finish"),
			Entry("unfinished config install", "Its last install did not finish; run 'devex install starship' to apply the configuration"),
			Entry("docker group membership", "User not in docker group - requires 'sudo usermod -aG docker $USER'"),
			Entry("missing tool-git plugin", "tool-git is not installed; install it with 'devex plugin install tool-git'"),
		)

		It("keeps non-actionable issues as a count until --verbose", func() {
			results := []status.AppStatus{{
				Name:          "curl",
				Installed:     true,
				Version:       "8.5.0-2",
				InstallMethod: "apt",
				Status:        "warning",
				Issues:        []string{"Package curl has available updates"},
			}}

			plain := sdktest.CaptureStdout(GinkgoT(), func() { outputTable(results, false) })
			Expect(plain).To(ContainSubstring("1 issue(s)"))
			Expect(plain).NotTo(ContainSubstring("Package curl has available updates"))

			verbose := sdktest.CaptureStdout(GinkgoT(), func() { outputTable(results, true) })
			Expect(verbose).To(ContainSubstring("  • Package curl has available updates\n"))
		})

		It("aligns columns when versions are longer than 10 characters", func() {
			results := []status.AppStatus{
				{Name: "Docker", Installed: true, Version: "5:28.1.1-1~ubuntu.24.04~noble", InstallMethod: "apt", Status: "healthy"},
				{Name: "Warp", Installed: true, Version: "0.2025.01.15.08.02.stable_02", InstallMethod: "brew", Status: "warning", Issues: []string{"Package warp has available updates"}},
				{Name: "Slack", Installed: true, Version: "4.41.97", InstallMethod: "vendor", Status: "healthy"},
			}

			out := sdktest.CaptureStdout(GinkgoT(), func() { outputTable(results, false) })
			lines := strings.Split(strings.TrimSpace(out), "\n")
			Expect(lines).To(HaveLen(5))
			header := lines[0]
			statusCol := strings.Index(header, "STATUS")
			versionCol := strings.Index(header, "VERSION")
			methodCol := strings.Index(header, "METHOD")
			issuesCol := strings.Index(header, "ISSUES")
			Expect(statusCol).To(BeNumerically(">", 0))
			Expect(versionCol).To(BeNumerically(">", statusCol))
			Expect(methodCol).To(BeNumerically(">", versionCol))
			Expect(issuesCol).To(BeNumerically(">", methodCol))

			Expect(strings.Index(lines[2], "healthy")).To(Equal(statusCol))
			Expect(strings.Index(lines[2], "5:28.1.1-1~ubuntu.24.04~noble")).To(Equal(versionCol))
			Expect(strings.Index(lines[2], "apt")).To(Equal(methodCol))

			Expect(strings.Index(lines[3], "warning")).To(Equal(statusCol))
			Expect(strings.Index(lines[3], "0.2025.01.15.08.02.stable_02")).To(Equal(versionCol))
			Expect(strings.Index(lines[3], "brew")).To(Equal(methodCol))
			Expect(strings.Index(lines[3], "1 issue(s)")).To(Equal(issuesCol))

			Expect(strings.Index(lines[4], "healthy")).To(Equal(statusCol))
			Expect(strings.Index(lines[4], "4.41.97")).To(Equal(versionCol))
			Expect(strings.Index(lines[4], "vendor")).To(Equal(methodCol))
		})
	})

	Describe("plugin-reported version end to end in devex status", func() {
		var (
			repo types.Repository
			home string
		)

		BeforeEach(func() {
			home = GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			GinkgoT().Setenv("USERPROFILE", home)
			// Empty PATH guarantees the version comes from the plugin, not a binary on PATH.
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())

			db := datastore.NewInMemorySQLite()
			DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
			repo = repository.NewRepository(db)
		})

		It("shows vendor version and Docker Desktop next step on macOS without --verbose and preserves JSON fields", func() {
			DeferCleanup(types.PinCatalogOSForTesting("darwin"))
			prevDesktop := desktopState
			desktopState = func(context.Context) dockerdesktop.Status { return dockerdesktop.NewTerminal }
			DeferCleanup(func() { desktopState = prevDesktop })

			DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
				"vendor": {Schemas: []string{"item"}, Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}},
			}))
			prevNative := nativeInstaller
			nativeInstaller = func(_ context.Context, method string) types.BaseInstaller {
				Expect(method).To(Equal("vendor"))
				return &versionedFakeInstaller{version: "4.37.1"}
			}
			DeferCleanup(func() { nativeInstaller = prevNative })

			settings := config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{{
					Name:     "Docker",
					Category: "Development Tools",
					Install: []types.InstallOption{{
						Provider:  "vendor",
						Platforms: []string{"macos"},
						Config: map[string]any{
							"url":       "https://desktop.docker.com/mac/main/arm64/Docker.dmg",
							"publisher": "9BNSXJN65R",
							"app":       "Docker.app",
						},
					}},
				}},
			}

			run := func(args ...string) (string, error) {
				cmd := NewStatusCmdWithPluginProvider(repo, settings, nil)
				var out, errOut bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetErr(&errOut)
				cmd.SetArgs(args)
				var err error
				captured := sdktest.CaptureStdout(GinkgoT(), func() { err = cmd.Execute() })
				return captured + out.String(), err
			}

			table, err := run("--app", "Docker")
			Expect(err).NotTo(HaveOccurred())
			Expect(table).To(ContainSubstring("4.37.1"))
			Expect(table).NotTo(ContainSubstring("unknown"))
			Expect(table).To(ContainSubstring("  • " + string(dockerdesktop.NewTerminal)))

			verbose, err := run("--app", "Docker", "--verbose")
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Count(verbose, "  • "+string(dockerdesktop.NewTerminal))).To(Equal(1))

			rawJSON, err := run("--app", "Docker", "--format", "json")
			Expect(err).NotTo(HaveOccurred())
			var decoded []map[string]any
			Expect(json.Unmarshal([]byte(rawJSON), &decoded)).To(Succeed(), rawJSON)
			Expect(decoded).To(HaveLen(1))
			Expect(decoded[0]).To(HaveKeyWithValue("name", "Docker"))
			Expect(decoded[0]).To(HaveKeyWithValue("installed", true))
			Expect(decoded[0]).To(HaveKeyWithValue("version", "4.37.1"))
			Expect(decoded[0]).To(HaveKeyWithValue("install_method", "vendor"))
			Expect(decoded[0]).To(HaveKeyWithValue("status", "warning"))
			Expect(decoded[0]).To(HaveKey("in_path"))
			Expect(decoded[0]).To(HaveKey("config_valid"))
			Expect(decoded[0]).To(HaveKey("health_check"))
			Expect(decoded[0]["issues"]).To(ConsistOf(string(dockerdesktop.NewTerminal)))
		})

		It("shows the version reported by Homebrew on macOS and APT on Linux", func() {
			DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
				"brew": {Schemas: []string{"item"}, Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}},
				"apt":  {Schemas: []string{"item"}, Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}},
			}))
			prevNative := nativeInstaller
			nativeInstaller = func(_ context.Context, method string) types.BaseInstaller {
				switch method {
				case "brew":
					return &versionedFakeInstaller{version: "1.0.1"}
				case "apt":
					return &versionedFakeInstaller{version: "1.7.1-3ubuntu0.24.04.1"}
				default:
					return nil
				}
			}
			DeferCleanup(func() { nativeInstaller = prevNative })

			By("checking a Homebrew cask on macOS")
			restoreOS := types.PinCatalogOSForTesting("darwin")
			brewSettings := config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{{
					Name:     "Ghostty",
					Category: "Terminal",
					Install: []types.InstallOption{{
						Provider:  "brew",
						Platforms: []string{"macos"},
						Config:    map[string]any{"packages": []any{"ghostty"}, "cask": true},
					}},
				}},
			}
			cmd := NewStatusCmdWithPluginProvider(repo, brewSettings, nil)
			cmd.SetArgs([]string{"--app", "Ghostty"})
			var err error
			out := sdktest.CaptureStdout(GinkgoT(), func() { err = cmd.Execute() })
			restoreOS()
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(ContainSubstring("1.0.1"))
			Expect(out).NotTo(ContainSubstring("unknown"))

			By("checking an APT package on Linux in plain and --fix modes")
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			aptSettings := config.CrossPlatformSettings{
				HomeDir: home,
				ApplicationOverrides: []types.CrossPlatformApp{{
					Name:     "jq",
					Category: "Utilities",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []any{"jq"}},
					}},
				}},
			}
			for _, args := range [][]string{{"--app", "jq"}, {"--app", "jq", "--fix"}} {
				aptCmd := NewStatusCmdWithPluginProvider(repo, aptSettings, nil)
				aptCmd.SetArgs(args)
				out = sdktest.CaptureStdout(GinkgoT(), func() { err = aptCmd.Execute() })
				Expect(err).NotTo(HaveOccurred())
				Expect(out).To(ContainSubstring("1.7.1-3ubuntu0.24.04.1"))
				Expect(out).NotTo(ContainSubstring("unknown"))
			}
		})
	})
})

var _ = Describe("Declared status command (#1785)", func() {
	DescribeTable("uses provider versions before the declared executable", func(dependency bool, pluginVersion, want string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "nvim")
		recorder.Script("nvim", []string{"--version"}, sdktest.Response{Stdout: "NVIM v0.10.1\nBuild type: Release\n"})
		app := types.CrossPlatformApp{
			Name:    "Neovim",
			Verify:  types.Verify{StatusCommands: map[string]string{"dnf": "nvim"}},
			Install: []types.InstallOption{{Provider: "dnf", Config: map[string]any{"packages": []string{"neovim", "python3-neovim"}}}},
		}
		if dependency {
			DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
				"dnf": {Schemas: []string{"item"}, Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}},
			}))
			previous := nativeInstaller
			DeferCleanup(func() { nativeInstaller = previous })
			nativeInstaller = func(context.Context, string) types.BaseInstaller {
				return &versionedFakeInstaller{version: pluginVersion}
			}
			settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), ApplicationOverrides: []types.CrossPlatformApp{app}}
			deps := checkDependencies(context.Background(), []string{app.Name}, nil, settings)
			Expect(deps).To(Equal([]status.DependencyStatus{{Name: app.Name, Installed: true, Status: "installed", Version: want}}))
		} else {
			cfg := app.ToLegacyAppConfig()
			result := status.AppStatus{Name: app.Name, Installed: true, Version: pluginVersion}
			diagnoseInstalledApp(context.Background(), &cfg, nil, config.CrossPlatformSettings{}, false, &result)
			Expect(result.PathStatus).To(BeTrue())
			Expect(result.Version).To(Equal(want))
		}
		if pluginVersion != "" {
			Expect(recorder.Calls("nvim")).To(BeEmpty())
		}
	},
		Entry("application command", false, "", "0.10.1"),
		Entry("application provider", false, "0.10.1-2.el10", "0.10.1-2.el10"),
		Entry("dependency command", true, "", "0.10.1"),
		Entry("dependency provider", true, "0.10.1-2.el10", "0.10.1-2.el10"),
	)
})
