package agentapi_test

import (
	"context"
	"sort"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Sandbox prerequisite selection expansion", func() {
	var settings config.CrossPlatformSettings

	appNames := func(apps []types.CrossPlatformApp) []string {
		names := make([]string, 0, len(apps))
		for _, app := range apps {
			names = append(names, app.Name)
		}
		return names
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))

		settings = config.CrossPlatformSettings{
			HomeDir: GinkgoT().TempDir(),
			ApplicationOverrides: []types.CrossPlatformApp{
				{
					Name:     "Bubblewrap",
					Category: "Dependency",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"packages": []string{"bubblewrap"},
							"options":  map[string]any{"uninstall_command": "bubblewrap"},
						},
					}},
				},
				{
					Name:     "socat",
					Category: "Dependency",
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"packages": []string{"socat"},
							"options":  map[string]any{"uninstall_command": "socat"},
						},
					}},
				},
				{
					Name:     "Claude Code",
					Category: "AI Coding Agents",
					Install: []types.InstallOption{
						{
							Provider:             "curlpipe",
							Platforms:            []string{"linux"},
							Scope:                "user",
							Verify:               types.Verify{Binary: "claude"},
							SandboxPrerequisites: []string{"Bubblewrap", "socat"},
							Config: map[string]any{"options": map[string]any{
								"url":               "https://claude.ai/install.sh",
								"uninstall_command": `rm -f "$HOME/.local/bin/claude"`,
							}},
						},
						{
							Provider:  "brew",
							Platforms: []string{"macos"},
							Config: map[string]any{
								"packages": []string{"claude-code"},
								"options":  map[string]any{"uninstall_command": "claude-code"},
							},
						},
					},
				},
				{
					Name:     "Codex CLI",
					Category: "AI Coding Agents",
					Install: []types.InstallOption{
						{
							Provider:             "mise",
							Platforms:            []string{"linux"},
							SandboxPrerequisites: []string{"Bubblewrap"},
							Config: map[string]any{
								"packages": []string{"codex@latest"},
								"options":  map[string]any{"uninstall_command": "codex"},
							},
						},
						{
							Provider:  "brew",
							Platforms: []string{"macos"},
							// Declared on macOS to verify unsupported prerequisites are skipped.
							SandboxPrerequisites: []string{"Bubblewrap"},
							Config: map[string]any{
								"packages": []string{"codex"},
								"options":  map[string]any{"uninstall_command": "codex"},
							},
						},
					},
				},
				{
					Name:     "Gemini CLI",
					Category: "AI Coding Agents",
					Install: []types.InstallOption{{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"packages": []string{"node@lts", "npm:@google/gemini-cli@latest"},
							"options":  map[string]any{"uninstall_command": "npm:@google/gemini-cli"},
						},
					}},
				},
			},
		}
	})

	It("prepends sandbox prerequisites before a named app and includes them in JSON plans", func() {
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Claude Code"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Claude Code"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))

		snapshot, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Claude Code"},
		}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.RootNames()).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))
	})

	Context("with channel preferences (N4)", func() {
		BeforeEach(func() {
			settings.ApplicationOverrides[0].Install = append(settings.ApplicationOverrides[0].Install, types.InstallOption{
				Provider: "mise", Platforms: []string{"linux"},
				Config: map[string]any{"packages": []string{"bubblewrap@latest"}, "options": map[string]any{"uninstall_command": "bubblewrap"}},
			})
		})

		It("reports a bad channels: preference for an auto-added prerequisite", func() {
			viper.Set("channels", map[string]string{"Bubblewrap": "flatpak"})
			_, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Codex CLI"}})
			Expect(err).To(MatchError(And(ContainSubstring("sandbox prerequisite of Codex CLI"), ContainSubstring(`"flatpak"`))))
		})

		It("keeps the channel chosen for a prerequisite the user also asked for", func() {
			apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
				Names:   []string{"Bubblewrap", "Codex CLI"},
				Channel: "mise",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(appNames(apps)).To(Equal([]string{"Bubblewrap", "Codex CLI"}))
			Expect(apps[0].SelectedChannel()).To(Equal("mise"))
		})
	})

	It("skips a graphical sandbox prerequisite on a headless host with a skip message", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		// Skipped before its channel resolves, so a bad preference can't fail the install.
		viper.Set("channels", map[string]string{"GUI Helper": "flatpak"})
		settings.ApplicationOverrides = append(settings.ApplicationOverrides,
			types.CrossPlatformApp{
				Name: "GUI Helper", Category: "Dependency", DesktopEnvironments: []string{"graphical"},
				Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"gui-helper"}, "options": map[string]any{"uninstall_command": "gui-helper"}}}},
			},
			types.CrossPlatformApp{
				Name: "Terminal Agent", Category: "AI Coding Agents",
				Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, SandboxPrerequisites: []string{"GUI Helper"}, Config: map[string]any{"packages": []string{"terminal-agent"}, "options": map[string]any{"uninstall_command": "terminal-agent"}}}},
			},
		)
		result, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(result.Apps)).To(Equal([]string{"Terminal Agent"}))
		Expect(result.Warnings).To(Equal([]string{agentapi.HeadlessSkipMessage("GUI Helper")}))
	})

	It("deduplicates prerequisites when the user also selected Bubblewrap", func() {
		appsBefore, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Bubblewrap", "Claude Code"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(appsBefore)).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))

		appsAfter, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Claude Code", "Bubblewrap"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(appsAfter)).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))
	})

	It("expands and deduplicates prerequisites across an AI Coding Agents category selection", func() {
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
			Categories: []string{"AI Coding Agents"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"Bubblewrap", "socat", "Claude Code", "Codex CLI", "Gemini CLI"}))
	})

	It("skips prerequisites not supported on the current platform", func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))

		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Claude Code", "Codex CLI"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"Claude Code", "Codex CLI"}))
	})

	It("keeps the same roots and order when the sorted expanded names are resolved again", func() {
		// MCP confirmation sorts the expanded root names and resolves them again.
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
			Name:     "Build Essential",
			Category: "Dependency",
			Install:  []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"build-essential"}, "options": map[string]any{"uninstall_command": "build-essential"}}}},
		})
		first, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Build Essential", "Claude Code"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(first)).To(Equal([]string{"Bubblewrap", "socat", "Build Essential", "Claude Code"}))

		replayed := append([]string(nil), appNames(first)...)
		sort.Strings(replayed)
		again, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: replayed})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(again)).To(Equal(appNames(first)))
	})

	It("does not add prerequisites for requested-only selections such as update", func() {
		apps, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Claude Code"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"Claude Code"}))
	})

	It("skips OS-unsupported apps in install selections and reports unsupported_platform in ResolveAppsByName", func() {
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
			Name:     "Mac Only Harness",
			Category: "AI Agent Harnesses",
			Install: []types.InstallOption{{
				Provider:  "brew",
				Platforms: []string{"macos"},
				Config: map[string]any{
					"packages": []string{"mac-only-harness"},
					"cask":     true,
				},
			}},
		})

		wantSkip := agentapi.UnsupportedOSSkipMessage("Mac Only Harness", "linux", []string{"macOS"})

		onlyUnsupported, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Mac Only Harness"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(onlyUnsupported.Apps).To(BeEmpty())
		Expect(onlyUnsupported.Warnings).To(Equal([]string{wantSkip}))

		mixed, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{
			Names: []string{"Gemini CLI", "Mac Only Harness"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(mixed.Apps)).To(Equal([]string{"Gemini CLI"}))
		Expect(mixed.Warnings).To(Equal([]string{wantSkip}))

		_, err = agentapi.ResolveAppsByName(settings, []string{"Mac Only Harness"})
		Expect(err).To(HaveOccurred())
		Expect(agentapi.APIError(err).Category).To(Equal("unsupported_platform"))
		Expect(err.Error()).To(ContainSubstring("Mac Only Harness is not supported on linux (supported platforms: macOS)"))
	})
})
