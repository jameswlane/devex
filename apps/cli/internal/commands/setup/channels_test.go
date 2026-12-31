package setup

import (
	"context"
	"encoding/json"
	"strings"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func channelSetupSettings(homeDir string) config.CrossPlatformSettings {
	return config.CrossPlatformSettings{
		HomeDir: homeDir,
		ApplicationOverrides: []types.CrossPlatformApp{
			miseCatalogEntry(),
			{
				Name:        "Kimi Code",
				Description: "Moonshot AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					{
						Provider:  "curlpipe",
						Platforms: []string{"linux"},
						Official:  true,
						Scope:     "user",
						Config:    map[string]any{"url": "https://code.kimi.com/kimi-code/install.sh"},
					},
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Official:  true,
						DependsOn: []string{"mise"},
						Config: map[string]any{
							"packages": []string{"node@lts", "npm:@moonshot-ai/kimi-code@latest"},
							"options":  map[string]any{"uninstall_command": "npm:@moonshot-ai/kimi-code"},
						},
					},
					// Automated setup filters agents by the host it runs on; these
					// entries keep Kimi Code selectable on macOS and Windows runners.
					{
						Provider:  "mise",
						Platforms: []string{"macos", "windows"},
						Official:  true,
						Config:    map[string]any{"packages": []string{"node@24", "npm:@moonshot-ai/kimi-code@latest"}},
					},
				},
			},
			{
				Name:                "Ghostty",
				Description:         "GPU-accelerated terminal",
				Category:            "Optional Apps",
				Default:             false,
				DesktopEnvironments: []string{"gnome"},
				Install: []types.InstallOption{
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Official:  true,
						Config: map[string]any{
							"packages": []string{"ghostty"},
							"options":  map[string]any{"uninstall_command": "ghostty"},
						},
					},
					{
						Provider:  "snap",
						Platforms: []string{"linux"},
						Official:  false,
						Config: map[string]any{
							"packages": []string{"ghostty"},
							"options":  map[string]any{"flags": []string{"--classic"}, "uninstall_command": "ghostty"},
						},
					},
				},
			},
		},
	}
}

var _ = Describe("Setup TUI Install Channels", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
		plat     platform.DetectionResult
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		plat = platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "26.04", DesktopEnv: "gnome"}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(plat))
		GinkgoT().Setenv("SHELL", "/bin/bash")

		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		settings = channelSetupSettings(homeDir)
		repo = mocks.NewMockRepository()
	})

	It("shows channel and official marker on AI agents and switches channels with 'c'", func() {
		model := NewSetupModel(repo, settings, plat)
		model.step = StepAIAgents
		model.cursor = 0

		view := model.View().Content
		Expect(view).To(ContainSubstring("Kimi Code"))
		Expect(view).To(ContainSubstring("[curlpipe (official) | alt: mise (official)]"))
		Expect(view).To(ContainSubstring("'c' to switch channel"))

		// Select Kimi Code, verify default plan uses curlpipe without mise prerequisite.
		model.selections.selectedAIAgents["Kimi Code"] = true
		planDefault := model.installPlan()
		var kimiDefault *types.CrossPlatformApp
		hasMiseDefault := false
		for i := range planDefault {
			if planDefault[i].app.Name == "Kimi Code" {
				appCopy := planDefault[i].app
				kimiDefault = &appCopy
			}
			if planDefault[i].app.Name == "mise" {
				hasMiseDefault = true
			}
		}
		Expect(kimiDefault).NotTo(BeNil())
		Expect(kimiDefault.SelectedChannel()).To(Equal("curlpipe"))
		Expect(hasMiseDefault).To(BeFalse())

		// Press 'c' to switch highlighted Kimi Code to mise.
		updated, _ := model.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
		model = updated.(*SetupModel)

		Expect(model.selections.selectedChannels["Kimi Code"]).To(Equal("mise"))
		Expect(model.View().Content).To(ContainSubstring("[mise (official) | alt: curlpipe (official)]"))

		// Plan now uses mise channel and pulls in mise dependency automatically.
		planMise := model.installPlan()
		var kimiMise *types.CrossPlatformApp
		hasMiseSwitched := false
		for i := range planMise {
			if planMise[i].app.Name == "Kimi Code" {
				appCopy := planMise[i].app
				kimiMise = &appCopy
			}
			if planMise[i].app.Name == "mise" {
				hasMiseSwitched = true
			}
		}
		Expect(kimiMise).NotTo(BeNil())
		Expect(kimiMise.SelectedChannel()).To(Equal("mise"))
		Expect(kimiMise.SelectedOption().Provider).To(Equal("mise"))
		Expect(hasMiseSwitched).To(BeTrue())

		// Confirmation view reflects the selected channel.
		model.step = StepConfirmation
		confirmView := model.View().Content
		Expect(confirmView).To(ContainSubstring("Kimi Code"))
		Expect(confirmView).To(ContainSubstring("mise (official)"))
	})

	It("plans mise before a sandbox prerequisite that resolves to a mise channel (CR r10)", func() {
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
			Name:     "Sandboxed Agent",
			Category: CategoryAICodingAgents,
			Install: []types.InstallOption{{
				Provider:             "curlpipe",
				Platforms:            []string{"linux"},
				Official:             true,
				Scope:                "user",
				SandboxPrerequisites: []string{"Kimi Code"},
				Config:               map[string]any{"url": "https://example.invalid/install.sh"},
			}},
		})
		model := NewSetupModel(repo, settings, plat)
		model.selections.selectedAIAgents["Sandboxed Agent"] = true
		model.selections.selectedChannels = map[string]string{"Kimi Code": "mise"}

		plan := model.installPlan()
		names := make([]string, 0, len(plan))
		for _, item := range plan {
			names = append(names, item.app.Name)
		}
		Expect(names).To(ContainElements("mise", "Kimi Code", "Sandboxed Agent"))
		indexOf := func(name string) int {
			for i, n := range names {
				if n == name {
					return i
				}
			}
			return -1
		}
		Expect(indexOf("mise")).To(BeNumerically("<", indexOf("Kimi Code")))
	})

	It("shows channel and official marker on desktop apps and cycles channels with 'c'", func() {
		model := NewSetupModel(repo, settings, plat)
		model.step = StepDesktopApps
		model.cursor = 0

		view := model.View().Content
		Expect(view).To(ContainSubstring("Ghostty"))
		Expect(view).To(ContainSubstring("[apt (official) | alt: snap]"))
		Expect(view).To(ContainSubstring("'c' to switch channel"))

		model.selections.selectedDesktopApps["Ghostty"] = true
		updated, _ := model.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
		model = updated.(*SetupModel)

		Expect(model.selections.selectedChannels["Ghostty"]).To(Equal("snap"))
		Expect(model.View().Content).To(ContainSubstring("[snap | alt: apt (official)]"))

		plan := model.installPlan()
		var ghostty *types.CrossPlatformApp
		for i := range plan {
			if plan[i].app.Name == "Ghostty" {
				appCopy := plan[i].app
				ghostty = &appCopy
			}
		}
		Expect(ghostty).NotTo(BeNil())
		Expect(ghostty.SelectedChannel()).To(Equal("snap"))
		Expect(ghostty.SelectedOption().Provider).To(Equal("snap"))
	})

	It("refuses channel switches in interactive setup before installed-state skip checks and before installing (S2)", func() {
		aptGhostty, err := settings.ApplicationOverrides[2].WithChannel("apt")
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.AddApp(aptGhostty.Name)).To(Succeed())
		Expect(inventory.Record(context.Background(), repo, aptGhostty, inventory.RecordOptions{
			Query: func(context.Context, string, string) (bool, string, error) { return true, "1.0.0", nil },
		})).To(Succeed())

		oldCheck := installedAppsCheck
		DeferCleanup(func() { installedAppsCheck = oldCheck })
		installedAppsCheck = func(_ context.Context, apps []types.CrossPlatformApp) map[string]bool {
			res := map[string]bool{}
			for _, app := range apps {
				res[app.Name] = true
			}
			return res
		}

		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.selections.selectedDesktopApps["Ghostty"] = true
		model.selections.selectedChannels["Ghostty"] = "snap"
		model.step = StepConfirmation
		model.refreshInstalledApps()

		expectedMsg := `Ghostty is installed through channel "apt"; run 'devex uninstall --app "Ghostty"' first, then install it with --channel snap`

		// Error is shown in the plan and is NOT masked by "already installed, will skip".
		confirmView := model.View().Content
		Expect(confirmView).To(ContainSubstring(expectedMsg))
		Expect(confirmView).NotTo(ContainSubstring("already installed, will skip"))

		// Pressing Enter on Confirmation refuses to start installation.
		updated, cmd := model.handleEnter()
		Expect(updated.step).To(Equal(StepConfirmation))
		Expect(cmd).To(BeNil())

		// Direct installSelectedApps call records the refusal error without installing.
		model.installSelectedApps()
		Expect(model.HasErrors()).To(BeTrue())
		Expect(model.installation.getErrors()).To(ContainElement(ContainSubstring(expectedMsg)))
	})

	It("refuses channel switches in automated setup before installing anything (S2)", func() {
		curlKimi, err := settings.ApplicationOverrides[1].WithChannel("curlpipe")
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.AddApp(curlKimi.Name)).To(Succeed())
		Expect(inventory.Record(context.Background(), repo, curlKimi, inventory.RecordOptions{
			Query: func(context.Context, string, string) (bool, string, error) { return true, "1.0.0", nil },
		})).To(Succeed())

		oldInstall := installAutomatedApp
		oldCheck := installedAppsCheck
		DeferCleanup(func() {
			installAutomatedApp = oldInstall
			installedAppsCheck = oldCheck
		})
		installed := false
		installAutomatedApp = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			installed = true
			return nil
		}
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool {
			return map[string]bool{"Kimi Code": true}
		}

		viper.Set("no-defaults", true)
		viper.Set("setup.ai_agents.apps", []string{"Kimi Code"})
		viper.Set("channel", "mise")

		err = RunAutomatedSetup(context.Background(), repo, settings)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`Kimi Code is installed through channel "curlpipe"; run 'devex uninstall --app "Kimi Code"' first, then install it with --channel mise`))
		Expect(installed).To(BeFalse())
	})

	It("surfaces unknown --channel and invalid per-app channel errors with offered channels before installing (S7)", func() {
		viper.Set("no-defaults", true)
		viper.Set("setup.ai_agents.apps", []string{"Kimi Code"})
		viper.Set("channel", "bogus")

		err := RunAutomatedSetup(context.Background(), repo, settings)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`Kimi Code has no channel "bogus" on linux`))
		Expect(err.Error()).To(ContainSubstring(`curlpipe (official, default)`))
		Expect(err.Error()).To(ContainSubstring(`mise (official)`))

		// Invalid per-app channels: preference is also surfaced with offered channels.
		viper.Set("channel", "")
		viper.Set("channels", map[string]any{"kimi-code": "bogus"})
		err = RunAutomatedSetup(context.Background(), repo, settings)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`Kimi Code has no channel "bogus" on linux`))
		Expect(err.Error()).To(ContainSubstring(`available channels:`))

		// Interactive confirmation view also surfaces the selection error and blocks Enter.
		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Kimi Code"] = true
		model.step = StepConfirmation
		Expect(model.View().Content).To(ContainSubstring(`Kimi Code has no channel "bogus" on linux`))
		updated, cmd := model.handleEnter()
		Expect(updated.step).To(Equal(StepConfirmation))
		Expect(cmd).To(BeNil())
	})

	It("registers apps and records inventory receipts with the selected channel after automated installs (S8)", func() {
		oldBatch := preparePackageBatch
		oldInstall := installAutomatedApp
		DeferCleanup(func() {
			preparePackageBatch = oldBatch
			installAutomatedApp = oldInstall
		})
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		installAutomatedApp = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			return nil
		}

		miseKimi, err := settings.ApplicationOverrides[1].WithChannel("mise")
		Expect(err).NotTo(HaveOccurred())

		outcomes := tui.NewOutcomeRecorder()
		failures, err := installAutomatedApps(context.Background(), []types.CrossPlatformApp{miseKimi}, nil, outcomes, settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(failures).To(BeEmpty())

		tracked, err := repo.GetApp("Kimi Code")
		Expect(err).NotTo(HaveOccurred())
		Expect(tracked).NotTo(BeNil())

		def, err := repo.Get("installed-app-definition:kimi code")
		Expect(err).NotTo(HaveOccurred())
		var saved types.CrossPlatformApp
		Expect(json.Unmarshal([]byte(def), &saved)).To(Succeed())
		Expect(saved.SelectedChannel()).To(Equal("mise"))
		Expect(saved.SelectedOption().Provider).To(Equal("mise"))

		receipt, ok := inventory.ReadReceipt(repo, "Kimi Code")
		Expect(ok).To(BeTrue())
		Expect(receipt.Channel).To(Equal("mise"))
		Expect(receipt.Manager).To(Equal("mise"))
	})
})

var _ = Describe("Channel-aware prerequisite planning (#789, #920)", func() {
	var (
		repo *mocks.MockRepository
		plat platform.DetectionResult
	)

	planNames := func(plan []planItem) []string {
		names := make([]string, 0, len(plan))
		for _, item := range plan {
			names = append(names, item.app.Name)
		}
		return names
	}

	aptApp := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:     name,
			Category: "Dependency",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Official:  true,
				Config:    map[string]any{"packages": []string{name}},
			}},
		}
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		plat = platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(plat))
		origPresent := dependencyPresentCheck
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
		DeferCleanup(func() { dependencyPresentCheck = origPresent })
		repo = mocks.NewMockRepository()
	})

	It("plans mise for a language's default mise option and omits mise when apt is selected", func() {
		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{miseCatalogEntry()},
			ProgrammingLanguages: []types.CrossPlatformApp{{
				Name:     "Go",
				Category: "Programming Languages",
				Install: []types.InstallOption{
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Official:  true,
						Config:    map[string]any{"tools": []any{miseTool("go@latest")}},
					},
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []string{"golang-go"}},
					},
				},
			}},
		}

		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.languages = []string{"Go"}
		model.selections.selectedLangs = map[int]bool{0: true}

		Expect(planNames(model.installPlan())).To(Equal([]string{"mise", "Go"}))

		model.selections.selectedChannels = map[string]string{"Go": "apt"}
		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Go"}))
		Expect(plan[0].app.SelectedChannel()).To(Equal("apt"))
	})

	It("plans Docker before a database when channels config selects its docker option (#920)", func() {
		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{
				{
					Name:     "Docker",
					Category: "Development Tools",
					Verify:   types.Verify{Binary: "docker"},
					Install: []types.InstallOption{{
						Provider:  "apt",
						Platforms: []string{"ubuntu"},
						Official:  true,
						Config:    map[string]any{"packages": []string{"docker-ce"}},
					}},
				},
				{
					Name:     "PostgreSQL",
					Category: "Databases",
					Install: []types.InstallOption{
						{
							Provider:  "apt",
							Platforms: []string{"linux"},
							Official:  true,
							Config:    map[string]any{"packages": []string{"postgresql"}},
						},
						{
							Provider:  "docker",
							Platforms: []string{"linux"},
							Official:  true,
							Config:    map[string]any{"packages": []string{"postgres:16"}},
						},
					},
				},
			},
		}

		viper.Set("channels", map[string]any{"postgresql": "docker"})

		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.databases = []string{"PostgreSQL"}
		model.selections.selectedDBs = map[int]bool{0: true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Docker", "PostgreSQL"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[1].app.SelectedChannel()).To(Equal("docker"))
	})

	It("plans only the chosen channel's prerequisites for a prerequisite app", func() {
		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{
				aptApp("dep-a"),
				aptApp("dep-b"),
				{
					Name:     "Helper",
					Category: "Dependency",
					Install: []types.InstallOption{
						{
							ID:        "apt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							Official:  true,
							DependsOn: []string{"dep-a"},
							Config:    map[string]any{"packages": []string{"helper"}},
						},
						{
							ID:        "apt-alt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							DependsOn: []string{"dep-b"},
							Config:    map[string]any{"packages": []string{"helper-alt"}},
						},
					},
				},
			},
			ProgrammingLanguages: []types.CrossPlatformApp{{
				Name:     "Lang",
				Category: "Programming Languages",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Official:  true,
					DependsOn: []string{"Helper"},
					Config:    map[string]any{"packages": []string{"lang"}},
				}},
			}},
		}

		viper.Set("channels", map[string]any{"helper": "apt-alt"})

		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.languages = []string{"Lang"}
		model.selections.selectedLangs = map[int]bool{0: true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"dep-b", "Helper", "Lang"}))
		Expect(planNames(plan)).NotTo(ContainElement("dep-a"))
	})

	It("walks prerequisites of a planned default tool using its resolved run-level channel", func() {
		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{
				aptApp("dep-a"),
				aptApp("dep-b"),
				{
					Name:     "Helper",
					Category: "Development Tools",
					Default:  true,
					Install: []types.InstallOption{
						{
							ID:        "apt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							Official:  true,
							DependsOn: []string{"dep-a"},
							Config:    map[string]any{"packages": []string{"helper"}},
						},
						{
							ID:        "alt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							DependsOn: []string{"dep-b"},
							Config:    map[string]any{"packages": []string{"helper-alt"}},
						},
					},
				},
			},
			ProgrammingLanguages: []types.CrossPlatformApp{{
				Name:     "Lang",
				Category: "Programming Languages",
				Install: []types.InstallOption{{
					ID:        "alt",
					Provider:  "apt",
					Platforms: []string{"linux"},
					Official:  true,
					DependsOn: []string{"Helper"},
					Config:    map[string]any{"packages": []string{"lang"}},
				}},
			}},
		}

		viper.Set("channel", "alt")

		model := NewSetupModel(repo, settings, plat)
		model.system.languages = []string{"Lang"}
		model.selections.selectedLangs = map[int]bool{0: true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"dep-b", "Helper", "Lang"}))
		Expect(planNames(plan)).NotTo(ContainElement("dep-a"))
		Expect(plan[1].app.SelectedChannel()).To(Equal("alt"))
	})

	It("does not plan a language dependency that only the default option declares", func() {
		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{miseCatalogEntry()},
			ProgrammingLanguages: []types.CrossPlatformApp{
				{
					Name:     "Elixir",
					Category: "Programming Languages",
					Install: []types.InstallOption{
						{
							Provider:  "mise",
							Platforms: []string{"linux"},
							Official:  true,
							DependsOn: []string{"Erlang"},
							Config:    map[string]any{"tools": []any{miseTool("elixir@latest")}},
						},
						{
							Provider:  "apt",
							Platforms: []string{"linux"},
							Config:    map[string]any{"packages": []string{"elixir"}},
						},
					},
				},
				miseLanguage("Erlang", "erlang@latest"),
			},
		}

		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.languages = []string{"Elixir", "Erlang"}
		model.selections.selectedLangs = map[int]bool{0: true}
		model.selections.selectedChannels = map[string]string{"Elixir": "apt"}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Elixir"}))
		Expect(plan[0].app.SelectedChannel()).To(Equal("apt"))
	})

	It("plans only the resolved channel's prerequisites when a selected AI agent is also a sandbox prerequisite", func() {
		settings := config.CrossPlatformSettings{
			ApplicationOverrides: []types.CrossPlatformApp{
				aptApp("dep-a"),
				aptApp("dep-b"),
				{
					Name:     "Alpha Wrapper",
					Category: CategoryAICodingAgents,
					Install: []types.InstallOption{{
						ID:                   "alt",
						Provider:             "curlpipe",
						Platforms:            []string{"linux"},
						Official:             true,
						Scope:                "user",
						SandboxPrerequisites: []string{"Beta Helper"},
						Config:               map[string]any{"url": "https://example.invalid/wrapper.sh"},
					}},
				},
				{
					Name:     "Beta Helper",
					Category: CategoryAICodingAgents,
					Install: []types.InstallOption{
						{
							ID:        "default-opt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							Official:  true,
							DependsOn: []string{"dep-a"},
							Config:    map[string]any{"packages": []string{"beta-helper"}},
						},
						{
							ID:        "alt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							DependsOn: []string{"dep-b"},
							Config:    map[string]any{"packages": []string{"beta-helper-alt"}},
						},
					},
				},
			},
		}

		viper.Set("channel", "alt")

		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Alpha Wrapper"] = true
		model.selections.selectedAIAgents["Beta Helper"] = true

		plan := model.installPlan()
		names := planNames(plan)
		Expect(names).To(ContainElements("dep-b", "Beta Helper", "Alpha Wrapper"))
		Expect(names).NotTo(ContainElement("dep-a"))
		var helperItem *planItem
		for i := range plan {
			if plan[i].app.Name == "Beta Helper" {
				helperItem = &plan[i]
			}
		}
		Expect(helperItem).NotTo(BeNil())
		Expect(helperItem.app.SelectedChannel()).To(Equal("alt"))
	})

	// option is an apt install option named id that needs dependsOn.
	option := func(id string, dependsOn ...string) types.InstallOption {
		return types.InstallOption{ID: id, Provider: "apt", Platforms: []string{"linux"}, DependsOn: dependsOn,
			Config: map[string]any{"packages": []string{"pkg-" + id}}}
	}

	// planLine is the rendered plan's line for the app named name.
	planLine := func(model *SetupModel, name string) string {
		for _, line := range strings.Split(model.renderInstallPlan(), "\n") {
			if strings.Contains(line, "• "+name+" ") {
				return line
			}
		}
		return ""
	}

	// stackNoteAgents are two AI agents, Beta Helper being Alpha Wrapper's
	// sandbox prerequisite, with --channel set and a stack that names a
	// provider Beta Helper has no option for.
	stackNoteAgents := func() config.CrossPlatformSettings {
		viper.Set("channel", "alt")
		viper.Set("stack", map[string]any{"runtimes": "brew", "default": []any{"official"}})
		wrapper := option("alt")
		wrapper.Official = true
		wrapper.SandboxPrerequisites = []string{"Beta Helper"}
		main := option("main")
		main.Official = true
		return config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			{Name: "Alpha Wrapper", Category: CategoryAICodingAgents, Install: []types.InstallOption{wrapper}},
			{Name: "Beta Helper", Category: CategoryAICodingAgents, Role: "runtimes", Install: []types.InstallOption{main, option("alt")}},
		}}
	}

	It("shows no stack note for a selected AI agent that --channel placed as a sandbox prerequisite", func() {
		model := NewSetupModel(repo, stackNoteAgents(), plat)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Alpha Wrapper"] = true
		model.selections.selectedAIAgents["Beta Helper"] = true

		Expect(planLine(model, "Beta Helper")).To(ContainSubstring("[alt"))
		Expect(model.renderInstallPlan()).NotTo(ContainSubstring("falling back to stack.default"))
	})

	It("keeps the stack note for a sandbox prerequisite --channel does not apply to", func() {
		model := NewSetupModel(repo, stackNoteAgents(), plat)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Alpha Wrapper"] = true

		Expect(planLine(model, "Beta Helper")).To(ContainSubstring("Beta Helper has no brew option for the runtimes role here; falling back to stack.default"))
	})

	It("shows no stack note for a selected database that --channel placed as a prerequisite", func() {
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			{Name: "First", Category: "Databases", Install: []types.InstallOption{option("alt", "Second")}},
			{Name: "Second", Category: "Databases", Role: "runtimes", Install: []types.InstallOption{option("main"), option("alt")}},
		}}
		viper.Set("channel", "alt")
		viper.Set("stack", map[string]any{"runtimes": "brew", "default": []any{"official"}})
		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.databases = []string{"First", "Second"}
		model.selections.selectedDBs = map[int]bool{0: true, 1: true}

		Expect(planLine(model, "Second")).To(ContainSubstring("[alt"))
		Expect(model.renderInstallPlan()).NotTo(ContainSubstring("falling back to stack.default"))
	})

	It("installs a selected database through --channel when another selection also needs it", func() {
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			aptApp("dep-a"), aptApp("dep-b"),
			{Name: "First", Category: "Databases", Install: []types.InstallOption{option("alt", "Second")}},
			{Name: "Second", Category: "Databases", Install: []types.InstallOption{option("main", "dep-a"), option("alt", "dep-b")}},
		}}
		viper.Set("channel", "alt")
		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.databases = []string{"First", "Second"}
		model.selections.selectedDBs = map[int]bool{0: true, 1: true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"dep-b", "Second", "First"}))
		Expect(plan[1].app.SelectedChannel()).To(Equal("alt"))
	})

	It("keeps --channel off a language that only another language needs", func() {
		settings := config.CrossPlatformSettings{ProgrammingLanguages: []types.CrossPlatformApp{
			{Name: "Elixir", Category: "Programming Languages", Install: []types.InstallOption{option("alt", "Erlang")}},
			{Name: "Erlang", Category: "Programming Languages", Install: []types.InstallOption{option("main")}},
		}}
		viper.Set("channel", "alt")
		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.languages = []string{"Elixir", "Erlang"}
		model.selections.selectedLangs = map[int]bool{0: true}

		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(planNames(model.installPlan())).To(Equal([]string{"Erlang", "Elixir"}))

		model.selections.selectedLangs[1] = true
		Expect(model.validatePlanChannels()).To(MatchError(ContainSubstring("Erlang")))
	})

	It("checks whether a prerequisite is present through its chosen channel", func() {
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			{Name: "Helper", Category: "Dependency", Install: []types.InstallOption{option("main"), option("alt")}},
			{Name: "DB", Category: "Databases", Install: []types.InstallOption{option("main", "Helper")}},
		}}
		// Only the main channel's program is on this host.
		dependencyPresentCheck = func(_ types.Repository, app types.CrossPlatformApp, _ string) bool {
			return app.SelectedChannel() == "main"
		}
		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.databases = []string{"DB"}
		model.selections.selectedDBs = map[int]bool{0: true}
		Expect(planNames(model.installPlan())).To(Equal([]string{"DB"}))

		viper.Set("channels", map[string]any{"helper": "alt"})
		Expect(planNames(model.installPlan())).To(Equal([]string{"Helper", "DB"}))
	})

	It("keeps a missing prerequisite whose chosen channel is not a system package", func() {
		mise := types.InstallOption{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{miseTool("helper@latest")}}}
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			miseCatalogEntry(),
			{Name: "Helper", Category: "Dependency", Install: []types.InstallOption{option("main"), mise}},
			{Name: "DB", Category: "Databases", Install: []types.InstallOption{option("main", "Helper")}},
		}}
		viper.Set("channels", map[string]any{"helper": "mise"})
		model := NewSetupModel(repo, settings, plat)
		model.selections.skipDefaultApps = true
		model.system.databases = []string{"DB"}
		model.selections.selectedDBs = map[int]bool{0: true}

		Expect(planNames(model.installPlan())).To(Equal([]string{"mise", "Helper", "DB"}))
	})
})
