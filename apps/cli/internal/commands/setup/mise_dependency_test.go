package setup

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/scheduler"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// miseCatalogEntry mirrors config/applications/development/mise.yaml.
func miseCatalogEntry() types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name:     "mise",
		Category: "Development Tools",
		Verify:   types.Verify{Binary: "mise"},
		Install: []types.InstallOption{{
			ID:           "curlpipe",
			Provider:     types.InstallMethodPlugin,
			Platforms:    []string{"linux", "macos"},
			Official:     true,
			SelfUpdating: true,
			DependsOn:    []string{"curl"},
			Config:       map[string]any{"packages": []string{"package-manager-mise", "ensure-installed"}},
		}},
	}
}

// curlCatalogEntry mirrors config/applications/development/curl.yaml on Debian/Ubuntu.
func curlCatalogEntry() types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name:     "curl",
		Category: "Dependency",
		Verify:   types.Verify{Binary: "curl"},
		Install: []types.InstallOption{{
			Provider:  "apt",
			Platforms: []string{"debian", "ubuntu"},
			Official:  true,
			Config:    map[string]any{"packages": []string{"curl"}},
		}},
	}
}

// miseLanguage is a programming language entry installed through mise.
// miseTool splits a "tool@version" spec into the mise plugin's tool fields.
func miseTool(spec string) map[string]any {
	name, version, _ := strings.Cut(spec, "@")
	tool := map[string]any{"tool": name}
	if version != "" {
		tool["version"] = version
	}
	return tool
}

func miseLanguage(name, tool string, dependencies ...string) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name:      name,
		Category:  "Programming Languages",
		DependsOn: dependencies,
		Install:   []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{miseTool(tool)}}}},
	}
}

var _ = Describe("Prerequisites declared in YAML dependencies (#757)", func() {
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var model *SetupModel

	newModel := func(languages []types.CrossPlatformApp, apps ...types.CrossPlatformApp) *SetupModel {
		names := make([]string, 0, len(languages))
		for _, language := range languages {
			names = append(names, language.Name)
		}
		m := &SetupModel{
			step: StepConfirmation,
			system: SystemInfo{
				shells:           []string{"bash"},
				languages:        names,
				detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"},
			},
			selections: UISelections{selectedLangs: map[int]bool{}, selectedAIAgents: map[string]bool{}},
			repo:       mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{
				ApplicationOverrides: apps,
				ProgrammingLanguages: languages,
			},
		}
		for _, app := range apps {
			if _, idx := aiAgentGroupHeading(app.Category); idx >= 0 {
				m.system.aiAgentApps = append(m.system.aiAgentApps, app)
			}
		}
		return m
	}

	planNames := func(plan []planItem) []string {
		names := make([]string, 0, len(plan))
		for _, item := range plan {
			names = append(names, item.app.Name)
		}
		return names
	}

	It("plans the mise catalog entry before a language that lists it, as a plugin step", func() {
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry())
		model.selections.selectedLangs[0] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Go"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("languages: Go"))
		Expect(plan[0].pluginStep).To(Equal(&pluginStep{plugin: "package-manager-mise", command: "ensure-installed", args: []string{}}))
		Expect(plan[1].pluginStep).To(BeNil())
	})

	It("names every language that needs mise, including through a language dependency", func() {
		model = newModel([]types.CrossPlatformApp{
			miseLanguage("Elixir", "elixir@latest", "Erlang"),
			miseLanguage("Erlang", "erlang@latest", "mise"),
			miseLanguage("Go", "go@latest", "mise"),
		}, miseCatalogEntry())
		model.selections.selectedLangs[0] = true
		model.selections.selectedLangs[2] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Erlang", "Elixir", "Go"}))
		Expect(plan[0].reason).To(Equal("languages: Elixir, Go"))
	})

	It("reads language dependencies from the catalog before any configuration is written", func() {
		golang := miseLanguage("Go", "go@latest", "mise")
		model = newModel(nil, miseCatalogEntry(), golang)
		model.system.languages = []string{"Go"}
		model.selections.selectedLangs[0] = true

		plan := model.installPlan()
		Expect(planNames(plan)[0]).To(Equal("mise"))
		Expect(plan[0].reason).To(Equal("languages: Go"))
	})

	It("keeps a mise that earlier setup installed with mise.run on the same channel", func() {
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry())
		model.selections.selectedLangs[0] = true
		record := func(opt types.InstallOption) {
			old := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{opt}}
			Expect(inventory.Record(context.Background(), model.repo, old, inventory.RecordOptions{
				Query: func(context.Context, string, string) (bool, string, error) { return true, "2026.11.1", nil },
			})).To(Succeed())
		}

		// The app getMiseApp() used to build.
		record(types.InstallOption{
			Provider:  "curlpipe",
			Platforms: []string{"linux"},
			Scope:     "user",
			Verify:    types.Verify{Binary: "mise"},
			Config:    map[string]any{"url": "https://mise.run"},
		})
		plan := model.installPlan()
		Expect(plan[0].app.Name).To(Equal("mise"))
		Expect(plan[0].channelErr).NotTo(HaveOccurred())

		// Any other recorded channel is still a refused switch.
		record(types.InstallOption{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"mise"}}})
		Expect(model.installPlan()[0].channelErr).To(MatchError(ContainSubstring(`installed through channel "apt"`)))
	})

	It("makes the scheduler start mise's dependents only after mise", func() {
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents, DependsOn: []string{"Node.js"},
			Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "24"}, map[string]any{"tool": "agent", "backend": "npm", "version": "latest"}}}}}}
		model = newModel([]types.CrossPlatformApp{
			miseLanguage("Elixir", "elixir@latest", "Erlang"),
			miseLanguage("Erlang", "erlang@latest", "mise"),
			miseLanguage("Node.js", "node@lts", "mise"),
		}, miseCatalogEntry(), agent)
		model.selections.selectedLangs[0] = true
		model.selections.selectedAIAgents["Agent"] = true

		dependsOn := map[string][]string{}
		for _, task := range scheduler.Applications(planApps(model.installPlan()), nil) {
			dependsOn[task.ID] = task.DependsOn
		}
		Expect(dependsOn).To(HaveKey("mise"))
		Expect(dependsOn["mise"]).To(BeEmpty())
		for _, dependent := range []string{"Erlang", "Elixir", "Agent"} {
			Expect(dependsOn[dependent]).To(ContainElement("mise"), dependent)
		}
	})

	It("finds catalog languages that a partial local configuration doesn't define", func() {
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents, DependsOn: []string{"Node.js"},
			Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "24"}, map[string]any{"tool": "agent", "backend": "npm", "version": "latest"}}}}}}
		node := miseLanguage("Node.js", "node@lts", "mise")
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry(), agent, node)
		model.selections.selectedAIAgents["Agent"] = true

		Expect(strings.Join(planNames(model.installPlan()), ",")).To(Equal("mise,Agent"))
	})

	It("never plans mise for a language config that installs another way", func() {
		apt := types.CrossPlatformApp{Name: "Go", Category: "Programming Languages", Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"golang"}}}}}
		model = newModel([]types.CrossPlatformApp{apt}, miseCatalogEntry())
		model.selections.selectedLangs[0] = true

		Expect(planNames(model.installPlan())).NotTo(ContainElement("mise"))
	})

	It("plans nothing for a dependency the catalog doesn't define", func() {
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")})
		model.selections.selectedLangs[0] = true

		Expect(planNames(model.installPlan())).To(Equal([]string{"Go"}))
	})

	It("plans mise once when a language and an AI agent both need it", func() {
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents, DependsOn: []string{"mise"},
			Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "24"}, map[string]any{"tool": "agent", "backend": "npm", "version": "latest"}}}}}}
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry(), agent)
		model.selections.selectedLangs[0] = true
		model.selections.selectedAIAgents["Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Go", "Agent"}))
		Expect(plan[0].reason).To(Equal("languages: Go"))
	})

	It("pulls in mise through an AI agent's language dependency without planning the language", func() {
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents, DependsOn: []string{"Node.js"},
			Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "24"}, map[string]any{"tool": "agent", "backend": "npm", "version": "latest"}}}}}}
		model = newModel([]types.CrossPlatformApp{miseLanguage("Node.js", "node@lts", "mise")}, miseCatalogEntry(), agent)
		model.selections.selectedAIAgents["Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Agent"}))
		Expect(plan[0].reason).To(Equal("AI agents: Agent"))
	})

	It("plans Node.js for an AI agent whose npm option needs it, though Node.js isn't selected (#868)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents,
			Install: []types.InstallOption{{Provider: "npm", Platforms: []string{"linux"}, Config: map[string]any{"package": "agent"}}}}
		agent.Install[0].DependsOn = types.ProviderRequirements("npm")
		model = newModel([]types.CrossPlatformApp{miseLanguage("Node.js", "node@lts", "mise"), miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry(), agent)
		model.selections.selectedAIAgents["Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Node.js", "Agent"}))
		Expect(plan[1].group).To(Equal(planDependency))
		Expect(plan[1].reason).To(Equal("AI agents: Agent"))
	})

	It("plans Node.js once when it is selected and an AI agent's npm option needs it (#868)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents,
			Install: []types.InstallOption{{Provider: "npm", Platforms: []string{"linux"}, Config: map[string]any{"package": "agent"}}}}
		agent.Install[0].DependsOn = types.ProviderRequirements("npm")
		model = newModel([]types.CrossPlatformApp{miseLanguage("Node.js", "node@lts", "mise")}, miseCatalogEntry(), agent)
		model.selections.selectedLangs[0] = true
		model.selections.selectedAIAgents["Agent"] = true

		Expect(planNames(model.installPlan())).To(Equal([]string{"mise", "Node.js", "Agent"}))
	})

	It("plans mise for a mise language that lists no dependency, from the provider's requirement (#862)", func() {
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest")}, miseCatalogEntry())
		model.selections.selectedLangs[0] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Go"}))
		Expect(plan[0].reason).To(Equal("languages: Go"))

		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{
			Name: "mise", Plugin: "package-manager-mise", Platforms: []string{"linux", "macos", "windows"}, Roles: []string{"runtimes"},
		}))
		Expect(planNames(model.installPlan())).To(Equal([]string{"Go"}))
	})

	DescribeTable("plans Docker for a container database however Docker installs on the platform (#790, #862)",
		func(goos string, detected platform.DetectionResult, docker types.InstallOption) {
			DeferCleanup(types.PinCatalogOSForTesting(goos))
			DeferCleanup(types.PinCatalogPlatformForTesting(detected))
			postgres := types.CrossPlatformApp{Name: "PostgreSQL", Category: "Databases", Install: []types.InstallOption{{
				Provider: "docker", Config: map[string]any{"packages": []string{"postgres:16"}},
			}}}
			dockerApp := types.CrossPlatformApp{Name: "Docker", Category: "Development Tools", Install: []types.InstallOption{docker}}
			model = newModel(nil, dockerApp, postgres)
			model.system.detectedPlatform = detected
			model.system.databases = []string{"PostgreSQL"}
			model.selections.selectedDBs = map[int]bool{0: true}

			plan := model.installPlan()
			Expect(planNames(plan)).To(Equal([]string{"Docker", "PostgreSQL"}))
			Expect(plan[0].group).To(Equal(planDependency))
			Expect(plan[0].reason).To(Equal("databases: PostgreSQL"))
		},
		Entry("Docker Engine through the Docker plugin on Ubuntu", "linux",
			platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}},
			types.InstallOption{Provider: types.InstallMethodPlugin, Platforms: []string{"ubuntu"}, Config: map[string]any{"packages": []string{"package-manager-docker", "ensure-installed"}}}),
		Entry("Docker Desktop through brew on macOS", "darwin",
			platform.DetectionResult{OS: "darwin", Distribution: "macos"},
			types.InstallOption{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"docker"}, "cask": true}}),
		Entry("Docker Desktop through winget on Windows", "windows",
			platform.DetectionResult{OS: "windows", Distribution: "windows"},
			types.InstallOption{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"Docker.DockerDesktop"}}}),
	)

	It("plans a missing system-package dependency before an agent, and omits one already present (#710)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })

		zstd := types.CrossPlatformApp{Name: "zstd", Category: "Dependency", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"zstd"}}}}}
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents, DependsOn: []string{"zstd"},
			Install: []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Scope: "user", Config: map[string]any{"url": "https://example.invalid/install.sh"}}}}

		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
		model = newModel(nil, zstd, agent)
		model.selections.selectedAIAgents["Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"zstd", "Agent"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("AI agents: Agent"))

		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
		model = newModel(nil, zstd, agent)
		model.selections.selectedAIAgents["Agent"] = true

		Expect(planNames(model.installPlan())).To(Equal([]string{"Agent"}))
	})

	DescribeTable("plans a missing AI agent dependency before a connector, and omits one already present (#1268)",
		func(goos string, detected platform.DetectionResult, agentOpt, connectorOpt types.InstallOption) {
			DeferCleanup(testhelper.PinFirstPartyProviders())
			DeferCleanup(types.PinCatalogOSForTesting(goos))
			DeferCleanup(types.PinCatalogPlatformForTesting(detected))
			original := dependencyPresentCheck
			DeferCleanup(func() { dependencyPresentCheck = original })

			agent := types.CrossPlatformApp{
				Name:     "Synth Agent",
				Category: CategoryAICodingAgents,
				Install:  []types.InstallOption{agentOpt},
			}
			connector := types.CrossPlatformApp{
				Name:      "Synth ACP",
				Category:  CategoryAIAgentConnectors,
				DependsOn: []string{"Synth Agent"},
				Install:   []types.InstallOption{connectorOpt},
			}

			dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
			model = newModel(nil, agent, connector)
			model.system.detectedPlatform = detected
			model.selections.selectedAIAgents["Synth ACP"] = true

			plan := model.installPlan()
			Expect(planNames(plan)).To(Equal([]string{"Synth Agent", "Synth ACP"}))
			Expect(plan[0].group).To(Equal(planDependency))
			Expect(plan[0].reason).To(Equal("AI agents: Synth ACP"))

			dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
			model = newModel(nil, agent, connector)
			model.system.detectedPlatform = detected
			model.selections.selectedAIAgents["Synth ACP"] = true

			Expect(planNames(model.installPlan())).To(Equal([]string{"Synth ACP"}))
		},
		Entry("Linux (Ubuntu)", "linux",
			platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"},
			types.InstallOption{Provider: "curlpipe", Platforms: []string{"linux"}, Scope: "user", Config: map[string]any{"url": "https://example.invalid/install.sh"}},
			types.InstallOption{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{miseTool("synth-acp@latest")}}}),
		Entry("macOS", "darwin",
			platform.DetectionResult{OS: "darwin", Distribution: "macos", Architecture: "arm64"},
			types.InstallOption{Provider: "curlpipe", Platforms: []string{"macos"}, Scope: "user", Config: map[string]any{"url": "https://example.invalid/install.sh"}},
			types.InstallOption{Provider: "mise", Platforms: []string{"macos"}, Config: map[string]any{"tools": []any{miseTool("synth-acp@latest")}}}),
		Entry("Windows", "windows",
			platform.DetectionResult{OS: "windows", Distribution: "windows", Architecture: "amd64"},
			types.InstallOption{Provider: "mise", Platforms: []string{"windows"}, Config: map[string]any{"tools": []any{miseTool("synth-agent@latest")}}},
			types.InstallOption{Provider: "mise", Platforms: []string{"windows"}, Config: map[string]any{"tools": []any{miseTool("synth-acp@latest")}}}),
	)

	It("keeps a planned native dependency in the plan after it becomes present (#710)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })

		present := false
		checks := 0
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool {
			checks++
			return present
		}

		zstd := types.CrossPlatformApp{Name: "zstd", Category: "Dependency", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"zstd"}}}}}
		agent := types.CrossPlatformApp{Name: "Agent", Category: CategoryAICodingAgents, DependsOn: []string{"zstd"},
			Install: []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Scope: "user", Config: map[string]any{"url": "https://example.invalid/install.sh"}}}}
		model = newModel(nil, zstd, agent)
		model.selections.selectedAIAgents["Agent"] = true

		Expect(planNames(model.installPlan())).To(Equal([]string{"zstd", "Agent"}))
		Expect(checks).To(Equal(1))

		// Simulate installation making the dependency present before post-install
		// calls like renderChangeInventory recompute installPlan.
		present = true
		Expect(planNames(model.installPlan())).To(Equal([]string{"zstd", "Agent"}))
		Expect(checks).To(Equal(1))
	})

	It("plans a missing system-package dependency before a default tool, and omits one already present (#1270)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })

		zstd := types.CrossPlatformApp{Name: "zstd", Category: "Dependency", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"zstd"}}}}}
		tool := types.CrossPlatformApp{Name: "ArchiveTool", Category: "Development Tools", Default: true, DependsOn: []string{"zstd"},
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"archivetool"}}}}}

		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
		model = newModel(nil, zstd, tool)

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"zstd", "ArchiveTool"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("default tools: ArchiveTool"))
		Expect(plan[1].group).To(Equal(planDefault))

		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
		model = newModel(nil, zstd, tool)

		Expect(planNames(model.installPlan())).To(Equal([]string{"ArchiveTool"}))
	})

	It("plans a missing system-package dependency before a selected desktop app, and omits one already present (#1270)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })

		flatpak := types.CrossPlatformApp{Name: "flatpak", Category: "Dependency", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"flatpak"}}}}}
		browser := types.CrossPlatformApp{Name: "Zen Browser", Category: "Browsers", DependsOn: []string{"flatpak"},
			Install: []types.InstallOption{{Provider: "flatpak", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"app.zen_browser.zen"}}}}}

		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
		model = newModel(nil, flatpak, browser)
		model.system.hasDesktop = true
		model.system.desktopAppDetails = []types.CrossPlatformApp{browser}
		model.selections.selectedDesktopApps = map[string]bool{"Zen Browser": true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"flatpak", "Zen Browser"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("desktop apps: Zen Browser"))
		Expect(plan[1].group).To(Equal(planSelected))

		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
		model = newModel(nil, flatpak, browser)
		model.system.hasDesktop = true
		model.system.desktopAppDetails = []types.CrossPlatformApp{browser}
		model.selections.selectedDesktopApps = map[string]bool{"Zen Browser": true}

		Expect(planNames(model.installPlan())).To(Equal([]string{"Zen Browser"}))
	})

	It("avoids duplicates when a dependency is another kept default or also picked as a desktop app (#1270)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		dependentDefault := types.CrossPlatformApp{Name: "AlphaTool", Category: "Development Tools", Default: true, DependsOn: []string{"ZetaDep"},
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"alphatool"}}}}}
		depDefault := types.CrossPlatformApp{Name: "ZetaDep", Category: "Development Tools", Default: true,
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"zetadep"}}}}}
		model = newModel(nil, dependentDefault, depDefault)

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"ZetaDep", "AlphaTool"}))
		Expect(plan[0].group).To(Equal(planDefault))
		Expect(plan[1].group).To(Equal(planDefault))

		alphaBrowser := types.CrossPlatformApp{Name: "Alpha Browser", Category: "Browsers", DependsOn: []string{"Zeta Helper"},
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"alpha-browser"}}}}}
		zetaHelper := types.CrossPlatformApp{Name: "Zeta Helper", Category: "Browsers",
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"zeta-helper"}}}}}
		model = newModel(nil, alphaBrowser, zetaHelper)
		model.system.hasDesktop = true
		model.system.desktopAppDetails = []types.CrossPlatformApp{alphaBrowser, zetaHelper}
		model.selections.selectedDesktopApps = map[string]bool{"Alpha Browser": true, "Zeta Helper": true}
		Expect(model.getSelectedDesktopApps()).To(Equal([]string{"Alpha Browser", "Zeta Helper"}))

		plan = model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Zeta Helper", "Alpha Browser"}))
	})

	It("plans an excluded default as a prerequisite when a kept default needs it and it is missing (#1270)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		baseTool := types.CrossPlatformApp{Name: "BaseTool", Category: "Development Tools", Default: true,
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"basetool"}}}}}
		wrapperTool := types.CrossPlatformApp{Name: "WrapperTool", Category: "Development Tools", Default: true, DependsOn: []string{"BaseTool"},
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"wrappertool"}}}}}
		model = newModel(nil, wrapperTool, baseTool)
		model.selections.excludedDefaults = map[string]bool{"BaseTool": true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"BaseTool", "WrapperTool"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("default tools: WrapperTool"))
		Expect(plan[1].group).To(Equal(planDefault))
	})

	It("plans a missing system-package prerequisite named by package identifier before an agent (#1269)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })

		ghCLI := types.CrossPlatformApp{
			Name:     "GitHub CLI",
			Category: "Development Tools",
			Install:  []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"gh"}}}},
		}
		agent := types.CrossPlatformApp{
			Name:      "Agent",
			Category:  CategoryAICodingAgents,
			DependsOn: []string{"gh"},
			Install:   []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Scope: "user", Config: map[string]any{"url": "https://example.invalid/install.sh"}}},
		}

		var checked []string
		dependencyPresentCheck = func(_ types.Repository, _ types.CrossPlatformApp, declared string) bool {
			checked = append(checked, declared)
			return false
		}
		model = newModel(nil, ghCLI, agent)
		model.selections.selectedAIAgents["Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"GitHub CLI", "Agent"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("AI agents: Agent"))
		Expect(checked).To(Equal([]string{"gh"}))

		checked = nil
		dependencyPresentCheck = func(_ types.Repository, _ types.CrossPlatformApp, declared string) bool {
			checked = append(checked, declared)
			return true
		}
		model = newModel(nil, ghCLI, agent)
		model.selections.selectedAIAgents["Agent"] = true

		Expect(planNames(model.installPlan())).To(Equal([]string{"Agent"}))
		Expect(checked).To(Equal([]string{"gh"}))
	})

	It("plans a prerequisite once when an agent lists both its catalog name and package identifier (#1269)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		ghCLI := types.CrossPlatformApp{
			Name:     "GitHub CLI",
			Category: "Development Tools",
			Install:  []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"gh"}}}},
		}
		agent := types.CrossPlatformApp{
			Name:      "Agent",
			Category:  CategoryAICodingAgents,
			DependsOn: []string{"GitHub CLI", "gh"},
			Install:   []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Scope: "user", Config: map[string]any{"url": "https://example.invalid/install.sh"}}},
		}
		model = newModel(nil, ghCLI, agent)
		model.selections.selectedAIAgents["Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"GitHub CLI", "Agent"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("AI agents: Agent"))
	})

	It("does not plan a selection as its own prerequisite when depends_on names its own package identifier (#1269)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		db := types.CrossPlatformApp{
			Name:      "Database",
			Category:  "Databases",
			DependsOn: []string{"db-pkg"},
			Install:   []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"db-pkg"}}}},
		}
		model = newModel(nil, db)
		model.system.databases = []string{"Database"}
		model.selections.selectedDBs = map[int]bool{0: true}

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Database"}))
		Expect(plan[0].group).To(Equal(planSelected))
		Expect(plan[0].reason).To(BeEmpty())
	})

	It("selects a prerequisite language named by its package identifier first (#1269)", func() {
		erlang := types.CrossPlatformApp{
			Name:     "Erlang",
			Category: "Programming Languages",
			Install:  []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"erlang-base"}}}},
		}
		elixir := types.CrossPlatformApp{
			Name:      "Elixir",
			Category:  "Programming Languages",
			DependsOn: []string{"erlang-base"},
			Install:   []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"elixir"}}}},
		}
		model = newModel([]types.CrossPlatformApp{elixir, erlang})
		model.selections.selectedLangs[0] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Erlang", "Elixir"}))
		Expect(plan[0].group).To(Equal(planSelected))
		Expect(plan[1].group).To(Equal(planSelected))
	})

	It("plans a vcs-host manifest requirement named by package identifier without reporting it unavailable (#1269)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{
			Name:      "forge",
			Plugin:    "tool-forge",
			Platforms: []string{"linux"},
			Roles:     []string{"vcs-host"},
			Requires:  []string{"gh"},
		}))
		ghCLI := types.CrossPlatformApp{
			Name:     "GitHub CLI",
			Category: "Development Tools",
			Install:  []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"gh"}}}},
		}
		model = newModel(nil, ghCLI)
		model.selections.stack.Roles = map[string]string{"vcs-host": "forge"}

		plan := model.installPlan()
		Expect(joinPlanChannelErrors(plan)).To(Succeed())
		Expect(planNames(plan)).To(Equal([]string{"GitHub CLI"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("vcs-host: forge"))
	})

	It("plans curl before mise on Ubuntu and makes mise wait for it (#1191)", func() {
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64",
		}))
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry(), curlCatalogEntry())
		model.selections.selectedLangs[0] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"curl", "mise", "Go"}))
		Expect(plan[0].group).To(Equal(planDependency))
		Expect(plan[0].reason).To(Equal("languages: mise"))
		Expect(plan[1].group).To(Equal(planDependency))
		Expect(plan[1].reason).To(Equal("languages: Go"))

		dependsOn := map[string][]string{}
		for _, task := range scheduler.Applications(planApps(plan), nil) {
			dependsOn[task.ID] = task.DependsOn
		}
		Expect(dependsOn["curl"]).To(BeEmpty())
		Expect(dependsOn["mise"]).To(ContainElement("curl"))
		Expect(dependsOn["Go"]).To(ContainElement("mise"))
	})

	It("does not plan curl for mise on macOS (#1191)", func() {
		macos := platform.DetectionResult{OS: "darwin", Distribution: "macos", Architecture: "arm64"}
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		DeferCleanup(types.PinCatalogPlatformForTesting(macos))
		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry(), curlCatalogEntry())
		model.system.detectedPlatform = macos
		model.selections.selectedLangs[0] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"mise", "Go"}))
	})

	It("shows the plugin's own description of the mise step on the Confirmation screen", func() {
		original := describePluginStep
		DeferCleanup(func() { describePluginStep = original })
		var described []pluginStep
		describePluginStep = func(_ context.Context, _ *bootstrap.PluginBootstrap, step pluginStep) (sdk.Description, error) {
			described = append(described, step)
			return sdk.Description{Actions: []sdk.PlannedAction{{Kind: sdk.ActionShell, Target: "sh <verified mise installer>", Scope: sdk.ScopeUser, Detail: "installs mise to ~/.local/bin/mise"}}}, nil
		}
		originalCheck := installedAppsCheck
		DeferCleanup(func() { installedAppsCheck = originalCheck })
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }

		model = newModel([]types.CrossPlatformApp{miseLanguage("Go", "go@latest", "mise")}, miseCatalogEntry())
		model.selections.selectedLangs[0] = true
		model.refreshInstalledApps()

		Expect(described).To(HaveLen(1))
		view := model.View().Content
		Expect(view).To(ContainSubstring("for languages: Go"))
		Expect(view).To(ContainSubstring("plugin: package-manager-mise ensure-installed"))
		Expect(view).To(ContainSubstring("installs mise to ~/.local/bin/mise (user)"))
	})

	Context("resolving dependency names against the full catalog (#1175)", func() {
		makeFixture := func(ownerDefault bool) (types.CrossPlatformApp, types.CrossPlatformApp, types.CrossPlatformApp) {
			owner := types.CrossPlatformApp{
				Name:    "Owner",
				Default: ownerDefault,
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"shared-pkg"}},
				}},
			}
			consumer := types.CrossPlatformApp{
				Name:      "Consumer",
				Default:   true,
				DependsOn: []string{"shared-pkg"},
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"consumer-pkg"}},
				}},
			}
			lookalike := types.CrossPlatformApp{
				Name:      "Lookalike",
				Default:   true,
				DependsOn: []string{"Consumer"},
				Install: []types.InstallOption{
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []string{"lookalike-pkg"}},
					},
					{
						Provider:  "snap",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []string{"shared-pkg"}},
					},
				},
			}
			return owner, consumer, lookalike
		}

		It("does not bind an unplanned package dependency to a lookalike app in the plan", func() {
			// Owner is already on the host, so setup leaves it out of the plan.
			original := dependencyPresentCheck
			DeferCleanup(func() { dependencyPresentCheck = original })
			dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }

			owner, consumer, lookalike := makeFixture(false)
			model = newModel(nil, owner, consumer, lookalike)

			plan := model.installPlan()
			apps := planApps(plan)
			Expect(planNames(plan)).To(Equal([]string{"Consumer", "Lookalike"}))
			Expect(types.InRunDependencies(apps)).To(Equal(map[string][]string{
				"Lookalike": {"Consumer"},
			}))

			tasks := scheduler.Applications(apps, func(context.Context, int, types.CrossPlatformApp) error { return nil })
			Expect(scheduler.Run(context.Background(), tasks, 2)).To(Succeed())
		})

		It("orders Consumer after Owner when Owner is in the plan", func() {
			owner, consumer, lookalike := makeFixture(true)
			model = newModel(nil, consumer, lookalike, owner)

			plan := model.installPlan()
			Expect(planNames(plan)).To(Equal([]string{"Owner", "Consumer", "Lookalike"}))
			Expect(types.InRunDependencies(planApps(plan))).To(Equal(map[string][]string{
				"Consumer":  {"Owner"},
				"Lookalike": {"Consumer"},
			}))
		})

		It("resolves against unselected programming languages that are only in ProgrammingLanguages", func() {
			owner, consumer, lookalike := makeFixture(false)
			owner.Category = "Programming Languages"
			model = newModel([]types.CrossPlatformApp{owner}, consumer, lookalike)

			plan := model.installPlan()
			Expect(planNames(plan)).To(Equal([]string{"Consumer", "Lookalike"}))
			Expect(types.InRunDependencies(planApps(plan))).To(Equal(map[string][]string{
				"Lookalike": {"Consumer"},
			}))
		})
	})

	It("plans a missing non-language mise tool dependency declared in depends_on (#1400)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		typescript := types.CrossPlatformApp{
			Name:     "TypeScript",
			Category: "Development Tools",
			Install: []types.InstallOption{{
				Provider:  "mise",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"tools": []any{
						map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
						map[string]any{"tool": "typescript", "backend": "npm", "version": "latest"},
					},
				},
			}},
		}
		customAgent := types.CrossPlatformApp{
			Name:      "Custom Agent",
			Category:  CategoryAICodingAgents,
			DependsOn: []string{"TypeScript"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"custom-agent"}},
			}},
		}
		model = newModel(nil, curlCatalogEntry(), miseCatalogEntry(), typescript, customAgent)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Custom Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"curl", "mise", "TypeScript", "Custom Agent"}))
	})

	It("keeps a prerequisite waiting for what its unselected language needs (#1400)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		option := func(pkg string) []types.InstallOption {
			return []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{pkg}}}}
		}
		helper := types.CrossPlatformApp{Name: "Helper", Category: "Development Tools", DependsOn: []string{"Rust"}, Install: option("helper")}
		agent := types.CrossPlatformApp{Name: "Custom Agent", Category: CategoryAICodingAgents, DependsOn: []string{"Helper"}, Install: option("custom-agent")}
		model = newModel([]types.CrossPlatformApp{miseLanguage("Rust", "rust")}, curlCatalogEntry(), miseCatalogEntry(), helper, agent)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Custom Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"curl", "mise", "Helper", "Custom Agent"}))
		Expect(plan[2].app.DependsOn).To(ContainElement("mise"))
	})

	It("plans an app one declared name finds missing after another found it (#1272)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(_ types.Repository, _ types.CrossPlatformApp, declared string) bool { return declared == "sqlite3" }

		option := func(pkgs ...string) []types.InstallOption {
			return []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": pkgs}}}
		}
		libraries := types.CrossPlatformApp{Name: "SQLite Libraries", Category: "Databases", Install: option("sqlite3", "libsqlite3-0")}
		agent := types.CrossPlatformApp{Name: "Custom Agent", Category: CategoryAICodingAgents, DependsOn: []string{"sqlite3", "libsqlite3-0"}, Install: option("custom-agent")}
		model = newModel(nil, libraries, agent)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Custom Agent"] = true

		Expect(planNames(model.installPlan())).To(Equal([]string{"SQLite Libraries", "Custom Agent"}))
	})

	It("skips a missing graphical dependency on a headless Linux host (#1272)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		original := dependencyPresentCheck
		DeferCleanup(func() { dependencyPresentCheck = original })
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

		guiDep := types.CrossPlatformApp{
			Name:                "GUI Helper",
			Category:            "Dependency",
			DesktopEnvironments: []string{"graphical"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"gui-helper"}},
			}},
		}
		agent := types.CrossPlatformApp{
			Name:      "Terminal Agent",
			Category:  CategoryAICodingAgents,
			DependsOn: []string{"GUI Helper"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"terminal-agent"}},
			}},
		}
		model = newModel(nil, guiDep, agent)
		model.selections.skipDefaultApps = true
		model.selections.selectedAIAgents["Terminal Agent"] = true

		plan := model.installPlan()
		Expect(planNames(plan)).To(Equal([]string{"Terminal Agent"}))
	})
})
