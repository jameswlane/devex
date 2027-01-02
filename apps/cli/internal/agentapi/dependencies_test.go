package agentapi_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Catalog dependency expansion (#721)", func() {
	var (
		settings config.CrossPlatformSettings
		bin      string
	)

	appNames := func(apps []types.CrossPlatformApp) []string {
		names := make([]string, 0, len(apps))
		for _, app := range apps {
			names = append(names, app.Name)
		}
		return names
	}
	apt := func(name, pkg string, deps ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:      name,
			Category:  "Dependency",
			DependsOn: deps,
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config: map[string]any{
					"packages": []string{pkg},
					"options":  map[string]any{"uninstall_command": pkg},
				},
			}},
		}
	}
	onPath := func(binary string, exit ...string) {
		if runtime.GOOS == "windows" {
			binary += ".cmd"
		}
		Expect(os.WriteFile(filepath.Join(bin, binary), []byte("#!/bin/sh\n"+strings.Join(exit, "")), 0o755)).To(Succeed())
	}
	It("includes dependencies found on PATH on a fresh system", func(ctx SpecContext) {
		onPath("tmux")
		request := agentapi.PlanRequest{Names: []string{"amux"}}
		apps, _, err := agentapi.SelectApplications(ctx, settings, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).NotTo(ContainElement("tmux"))
		request.FreshSystem = true
		apps, _, err = agentapi.SelectApplications(ctx, settings, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"tmux", "Rust", "amux"}))
	})
	It("includes Homebrew on a fresh system although this computer has it", func(ctx SpecContext) {
		onPath("brew")
		DeferCleanup(homebrew.SetForTesting(bin, ""))
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt(homebrew.App, "homebrew"), apt("Brewed", "brewed", homebrew.App))

		request := agentapi.PlanRequest{Names: []string{"Brewed"}}
		apps, _, err := agentapi.SelectApplications(ctx, settings, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"Brewed"}))

		request.FreshSystem = true
		apps, _, err = agentapi.SelectApplications(ctx, settings, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{homebrew.App, "Brewed"}))

		DeferCleanup(homebrew.SetForTesting(bin, "not here"))
		apps, _, err = agentapi.SelectApplications(ctx, settings, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"Brewed"}))

		request.Names = []string{homebrew.App}
		_, _, err = agentapi.SelectApplications(ctx, settings, request)
		Expect(err).To(MatchError(ContainSubstring("can't install Homebrew here: not here")))
	})
	selectNames := func(repo types.Repository, names ...string) []string {
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: names, Repo: repo})
		Expect(err).NotTo(HaveOccurred())
		return appNames(apps)
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		bin = GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", bin)

		settings = config.CrossPlatformSettings{
			HomeDir: home,
			ApplicationOverrides: []types.CrossPlatformApp{
				apt("tmux", "tmux"),
				apt("Git", "git"),
				apt("GitHub CLI", "gh", "curl"),
				apt("curl", "curl"),
				apt("Rust", "rustc"),
				{Name: "MacHelper", Category: "Dependency", Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"mac-helper"}, "options": map[string]any{"uninstall_command": "mac-helper"}}}}},
				{Name: "Node.js", Category: "Programming Languages", DependsOn: []string{"mise"}, Install: []types.InstallOption{{
					Provider: "mise", Platforms: []string{"linux"},
					Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "lts"}}},
				}}},
				apt("mise", "mise"),
				apt("Claude Squad", "claude-squad", "tmux", "Git", "gh", "MacHelper"),
				apt("amux", "amux", "tmux", "Rust"),
				{Name: "Gemini CLI", Category: "AI Coding Agents", DependsOn: []string{"mise"}, Install: []types.InstallOption{{
					Provider: "mise", Platforms: []string{"linux"},
					Config: map[string]any{"tools": []any{
						map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
						map[string]any{"tool": "@google/gemini-cli", "backend": "npm", "version": "latest"},
					}},
				}}},
				{Name: "Node Tool", Category: "AI Coding Agents", DependsOn: []string{"Node.js"}, Install: []types.InstallOption{{
					Provider: "apt", Platforms: []string{"linux"},
					Config: map[string]any{"packages": []string{"node-tool"}, "options": map[string]any{"uninstall_command": "node-tool"}},
				}}},
			},
		}
	})

	It("installs missing dependencies, transitively and by name or install command, before the app that needs them", func() {
		Expect(selectNames(nil, "Claude Squad")).To(Equal([]string{"tmux", "Git", "curl", "GitHub CLI", "Claude Squad"}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Claude Squad"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"tmux", "Git", "curl", "GitHub CLI", "Claude Squad"}))

		snapshot, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Claude Squad"}}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.RootNames()).To(Equal(plan.DependencyOrder))
	})

	It("adds a shared dependency once and moves a requested dependency before its dependent", func() {
		Expect(selectNames(nil, "Claude Squad", "amux")).To(Equal([]string{"tmux", "Git", "curl", "GitHub CLI", "Claude Squad", "Rust", "amux"}))
		// Rollback batches run the list in order, so tmux must come first.
		Expect(selectNames(nil, "amux", "tmux")).To(Equal([]string{"tmux", "Rust", "amux"}))
		Expect(selectNames(nil, "Git", "tmux")).To(Equal([]string{"Git", "tmux"}))
	})

	It("leaves out dependencies whose command is on PATH, so their hooks never run again", func() {
		onPath("git")
		onPath("gh")
		Expect(selectNames(nil, "Claude Squad")).To(Equal([]string{"tmux", "Claude Squad"}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Claude Squad"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"tmux", "Claude Squad"}))
		// The plan still lists what the app declares.
		Expect(plan.Apps[1].Dependencies).To(Equal([]string{"tmux", "Git", "gh", "MacHelper"}))
	})

	It("leaves out a mise that winget installed when PATH is out of date, unless its last install did not finish (#972)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		local := GinkgoT().TempDir()
		GinkgoT().Setenv("LOCALAPPDATA", local)
		windows := func(name string, opt types.InstallOption, deps ...string) types.CrossPlatformApp {
			opt.Platforms = []string{"windows"}
			return types.CrossPlatformApp{Name: name, Category: "Dependency", DependsOn: deps, Verify: types.Verify{Binary: name}, Install: []types.InstallOption{opt}}
		}
		settings.ApplicationOverrides = []types.CrossPlatformApp{
			windows("mise", types.InstallOption{Provider: "curlpipe", Config: map[string]any{"url": "https://mise.run/powershell"}}),
			windows("node", types.InstallOption{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "lts"}}}}, "mise"),
		}
		repo := mocks.NewMockRepository()
		Expect(selectNames(repo, "node")).To(Equal([]string{"mise", "node"}))

		dir := filepath.Join(local, "Microsoft", "WinGet", "Packages", "jdx.mise_Microsoft.Winget.Source_8wekyb3d8bbwe", "mise", "bin")
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "mise.exe"), nil, 0o644)).To(Succeed())
		Expect(selectNames(repo, "node")).To(Equal([]string{"node"}))

		Expect(tui.RecordLifecycle(repo, "mise", false)).To(Succeed())
		Expect(selectNames(repo, "node")).To(Equal([]string{"mise", "node"}))
	})

	It("leaves out dependencies DevEx already tracks, unless their last install did not finish", func() {
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("tmux")).To(Succeed())
		Expect(repo.AddApp("Rust")).To(Succeed())
		Expect(selectNames(repo, "amux")).To(Equal([]string{"amux"}))

		onPath("tmux")
		Expect(tui.RecordLifecycle(repo, "tmux", false)).To(Succeed())
		Expect(selectNames(repo, "amux")).To(Equal([]string{"tmux", "amux"}))
	})

	It("names a needed app skipped for an unknown platform once", func() {
		dependency, prerequisite := apt("TypoDep", "dep"), apt("TypoHelper", "helper")
		dependency.Install[0].Platforms = []string{"ubunut"}
		prerequisite.Install[0].Platforms = []string{"febora"}
		agent := apt("Agent", "agent", "TypoDep")
		agent.Install[0].SandboxPrerequisites = []string{"TypoHelper"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, dependency, prerequisite, agent)
		for _, names := range [][]string{{"Agent"}, {"Agent", "TypoDep", "TypoHelper"}} {
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: names})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{"Agent"}))
			Expect(slices.DeleteFunc(plan.Warnings, func(w string) bool { return !strings.HasPrefix(w, "Skipped") })).To(ConsistOf(
				And(HavePrefix("Skipped TypoDep:"), ContainSubstring("ubunut")),
				And(HavePrefix("Skipped TypoHelper:"), ContainSubstring("febora")),
			))
		}
	})

	It("keeps a sandbox prerequisite after its own dependencies", func() {
		helper := apt("Helper", "helper", "Runtime")
		agent := apt("Agent", "agent", "Helper")
		agent.Install[0].SandboxPrerequisites = []string{"Helper"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Runtime", "runtime"), helper, agent)
		Expect(selectNames(nil, "Agent")).To(Equal([]string{"Runtime", "Helper", "Agent"}))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Runtime", "Helper", "Agent"}))
	})

	It("orders apps after both their dependencies and their sandbox prerequisites", func() {
		helper := apt("Helper", "helper", "Runtime")
		runtimeApp := apt("Runtime", "runtime")
		runtimeApp.Install[0].SandboxPrerequisites = []string{"Booster"}
		agent := apt("Agent", "agent")
		agent.Install[0].SandboxPrerequisites = []string{"Helper"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Booster", "booster"), runtimeApp, helper, agent)
		Expect(selectNames(nil, "Agent", "Runtime")).To(Equal([]string{"Booster", "Runtime", "Helper", "Agent"}))
	})

	It("adds the sandbox prerequisites of a dependency a sandbox prerequisite pulls in", func() {
		helper := apt("Helper", "helper", "Runtime")
		runtimeApp := apt("Runtime", "runtime")
		runtimeApp.Install[0].SandboxPrerequisites = []string{"Booster"}
		agent := apt("Agent", "agent")
		agent.Install[0].SandboxPrerequisites = []string{"Helper"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Booster", "booster"), runtimeApp, helper, agent)
		Expect(selectNames(nil, "Agent")).To(Equal([]string{"Booster", "Runtime", "Helper", "Agent"}))
	})

	It("does not add the dependencies of a graphical sandbox prerequisite skipped on a headless host", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		gui := apt("GUI Helper", "gui-helper", "Runtime")
		gui.DesktopEnvironments = []string{"graphical"}
		agent := apt("Terminal Agent", "terminal-agent")
		agent.Install[0].SandboxPrerequisites = []string{"GUI Helper"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Runtime", "runtime"), gui, agent)
		result, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(result.Apps)).To(Equal([]string{"Terminal Agent"}))
		Expect(result.Warnings).To(Equal([]string{agentapi.HeadlessSkipMessage("GUI Helper")}))
	})

	It("does not add the dependencies or sandbox prerequisites of a graphical dependency skipped on a headless host (#713)", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		gui := apt("GUI Helper", "gui-helper", "Runtime")
		gui.DesktopEnvironments = []string{"graphical"}
		gui.Install[0].SandboxPrerequisites = []string{"Box"}
		agent := apt("Terminal Agent", "terminal-agent", "GUI Helper")
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Runtime", "runtime"), apt("Box", "box"), gui, agent)

		result, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(result.Apps)).To(Equal([]string{"Terminal Agent"}))
		Expect(result.Warnings).To(Equal([]string{agentapi.HeadlessSkipMessage("GUI Helper")}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Terminal Agent"}))
		Expect(plan.Warnings).To(ContainElement(agentapi.HeadlessSkipMessage("GUI Helper")))
	})

	It("still installs a dependency shared by a skipped graphical dependency and the terminal app (#713)", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		gui := apt("GUI Helper", "gui-helper", "Shared")
		gui.DesktopEnvironments = []string{"graphical"}
		agent := apt("Terminal Agent", "terminal-agent", "GUI Helper", "Shared")
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Shared", "shared"), gui, agent)

		result, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(result.Apps)).To(Equal([]string{"Shared", "Terminal Agent"}))
		Expect(result.Warnings).To(Equal([]string{agentapi.HeadlessSkipMessage("GUI Helper")}))
	})

	It("does not fail selection when a skipped graphical dependency has an unresolvable channel preference (#713)", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		viper.Set("channels", map[string]string{"GUI Helper": "flatpak"})
		gui := apt("GUI Helper", "gui-helper")
		gui.DesktopEnvironments = []string{"graphical"}
		agent := apt("Terminal Agent", "terminal-agent", "GUI Helper")
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, gui, agent)

		result, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(result.Apps)).To(Equal([]string{"Terminal Agent"}))
		Expect(result.Warnings).To(Equal([]string{agentapi.HeadlessSkipMessage("GUI Helper")}))
	})

	It("plans a graphical dependency and its dependency when a graphical desktop is present (#713)", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(true))
		gui := apt("GUI Helper", "gui-helper", "Runtime")
		gui.DesktopEnvironments = []string{"graphical"}
		agent := apt("Terminal Agent", "terminal-agent", "GUI Helper")
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Runtime", "runtime"), gui, agent)

		result, err := agentapi.SelectApplicationsWithWarnings(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Terminal Agent"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(result.Apps)).To(Equal([]string{"Runtime", "GUI Helper", "Terminal Agent"}))
		Expect(result.Warnings).To(BeEmpty())
	})

	It("does not take the runtime of a multi-tool mise command for the app itself", func() {
		settings.ApplicationOverrides = append(settings.ApplicationOverrides,
			types.CrossPlatformApp{Name: "Wrapped Agent", Category: "AI Coding Agents", Install: []types.InstallOption{{
				Provider: "mise", Platforms: []string{"linux"},
				Config: map[string]any{"tools": []any{
					map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
					map[string]any{"tool": "wrapped-agent", "backend": "npm", "version": "latest"},
				}},
			}}},
			apt("Wrapper", "wrapper", "Wrapped Agent"),
		)
		onPath("node")
		// mise comes from the mise provider's requirement, not from node.
		Expect(selectNames(nil, "Wrapper")).To(Equal([]string{"mise", "Wrapped Agent", "Wrapper"}))
	})

	It("installs mise, not Node.js, before an agent whose own mise call installs Node", func() {
		Expect(selectNames(nil, "Gemini CLI")).To(Equal([]string{"mise", "Gemini CLI"}))
		onPath("mise")
		Expect(selectNames(nil, "Gemini CLI")).To(Equal([]string{"Gemini CLI"}))
		// An app that names Node.js still gets it.
		Expect(selectNames(nil, "Node Tool")).To(Equal([]string{"Node.js", "Node Tool"}))
	})

	It("does not add dependencies for requested-only selections such as update", func() {
		apps, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{Names: []string{"amux"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(appNames(apps)).To(Equal([]string{"amux"}))
	})

	It("schedules against the app selection resolved, not another app in the run that shares its command (#810)", func() {
		root := apt("Root", "root", "Middle")
		root.Install = append(root.Install, types.InstallOption{
			ID: "alt", Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"shared"}},
		})
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, apt("Owner", "shared"), apt("Middle", "middle", "shared"), root)
		onPath("shared")

		snapshot, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Root"}}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.RootNames()).To(Equal([]string{"Middle", "Root"}))
		// Owner is on the host, so Middle waits for nothing; waiting for Root,
		// which depends on Middle, would be a cycle.
		Expect(types.InRunDependencies(snapshot.Roots)).To(Equal(map[string][]string{"Root": {"Middle"}}))
	})

	Context("when a dependency names a non-default channel's command (#810)", func() {
		BeforeEach(func() {
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				types.CrossPlatformApp{
					Name:     "GitHub CLI Alt",
					Category: "Dependency",
					Install: []types.InstallOption{
						{
							Provider:  "apt",
							Platforms: []string{"linux"},
							Config:    map[string]any{"packages": []string{"gh-default"}},
						},
						{
							ID:        "alt",
							Provider:  "apt",
							Platforms: []string{"linux"},
							Config:    map[string]any{"packages": []string{"gh-alt"}},
						},
					},
				},
				apt("Alt Consumer", "alt-consumer", "gh-alt"),
			)
		})

		It("expands the dependency and orders it before its dependent in PlanInstall (#810)", func() {
			Expect(selectNames(nil, "Alt Consumer")).To(Equal([]string{"GitHub CLI Alt", "Alt Consumer"}))
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Alt Consumer"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{"GitHub CLI Alt", "Alt Consumer"}))
		})

		It("leaves the dependency out when the declared command is already on PATH (#810)", func() {
			onPath("gh-alt")
			Expect(selectNames(nil, "Alt Consumer")).To(Equal([]string{"Alt Consumer"}))
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Alt Consumer"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{"Alt Consumer"}))
		})
	})

	Context("Docker readiness in DependencyPresent (#777)", func() {
		var dockerApp, postgresApp types.CrossPlatformApp

		BeforeEach(func() {
			dockerApp = types.CrossPlatformApp{
				Name:     "Docker",
				Category: "Development Tools",
				Verify:   types.Verify{Binary: "docker"},
				Install: []types.InstallOption{
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []string{"docker-ce"}},
					},
					{
						Provider:  "brew",
						Platforms: []string{"macos"},
						Config:    map[string]any{"packages": []string{"docker"}, "cask": true},
					},
				},
			}
			postgresApp = types.CrossPlatformApp{
				Name:      "PostgreSQL",
				Category:  "Databases",
				DependsOn: []string{"Docker"},
				Install: []types.InstallOption{{
					Provider:  "docker",
					Platforms: []string{"linux", "macos"},
					Config:    map[string]any{"packages": []string{"postgres:16"}},
				}},
			}
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, dockerApp, postgresApp)
		})

		It("omits Docker when DockerReady reports satisfied on Linux", func() {
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return true, true
			}))
			Expect(agentapi.DependencyPresent(nil, dockerApp, "docker")).To(BeTrue())
			Expect(selectNames(nil, "PostgreSQL")).To(Equal([]string{"PostgreSQL"}))
		})

		It("plans Docker when DockerReady reports not satisfied even if docker binary is on PATH", func() {
			onPath("docker")
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return false, true
			}))
			Expect(agentapi.DependencyPresent(nil, dockerApp, "docker")).To(BeFalse())
			Expect(selectNames(nil, "PostgreSQL")).To(Equal([]string{"Docker", "PostgreSQL"}))
		})

		It("plans Docker when DockerReady is unknown even if docker binary is on PATH", func() {
			onPath("docker")
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return false, false
			}))
			Expect(agentapi.DependencyPresent(nil, dockerApp, "docker")).To(BeFalse())
			Expect(selectNames(nil, "PostgreSQL")).To(Equal([]string{"Docker", "PostgreSQL"}))
		})

		It("plans Docker when DevEx tracks Docker but the daemon is stopped", func() {
			onPath("docker")
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("Docker")).To(Succeed())
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				return false, true
			}))
			Expect(agentapi.DependencyPresent(repo, dockerApp, "docker")).To(BeFalse())
			Expect(selectNames(repo, "PostgreSQL")).To(Equal([]string{"Docker", "PostgreSQL"}))
		})

		It("keeps the plain binary check on macOS without consulting DockerReady", func() {
			DeferCleanup(types.PinCatalogOSForTesting("darwin"))
			called := false
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) {
				called = true
				return false, true
			}))
			onPath("docker")
			Expect(agentapi.DependencyPresent(nil, dockerApp, "docker")).To(BeTrue())
			Expect(called).To(BeFalse())
		})

		It("keeps ResolveExecution digest deterministic between dry-run and apply for an unchanged host", func() {
			onPath("docker", "exit 1\n") // the daemon is stopped
			DeferCleanup(installers.SetPluginBootstrapForTesting(nil))
			viper.Set("dry-run", true)
			drySnap, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"PostgreSQL"}}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())
			viper.Set("dry-run", false)
			applySnap, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"PostgreSQL"}}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
			Expect(err).NotTo(HaveOccurred())
			Expect(applySnap.Digest).To(Equal(drySnap.Digest))
			Expect(applySnap.RootNames()).To(Equal([]string{"Docker", "PostgreSQL"}))
		})
	})

	Context("tracked dependency presence on the host (#1272)", func() {
		DescribeTable("checks a tracked winget dependency (#1556)", func(persistent bool) {
			DeferCleanup(types.PinCatalogOSForTesting("windows"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
			installers.ResetUnansweredPluginsForTesting()
			DeferCleanup(installers.ResetUnansweredPluginsForTesting)
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("Editor")).To(Succeed())
			settings.ApplicationOverrides = []types.CrossPlatformApp{
				{Name: "Editor", Category: "Tools", Verify: types.Verify{Binary: "missing-editor"}, Install: []types.InstallOption{{Provider: "winget", Config: types.ProviderConfig([]string{"Example.Editor"}, nil)}}},
				{Name: "Extension", Category: "Tools", DependsOn: []string{"Editor"}, Install: []types.InstallOption{{Provider: "winget", Config: types.ProviderConfig([]string{"Example.Extension"}, nil)}}},
			}
			calls := 0
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
				calls++
				if calls == 1 || persistent {
					return sdk.Response{}, errors.New("exit status 0x8A150001")
				}
				return sdk.Response{Results: []sdk.Result{{Item: "Editor", Status: sdk.StatusInstalled}}}, nil
			}))
			warnings, err := os.CreateTemp(GinkgoT().TempDir(), "warnings")
			Expect(err).NotTo(HaveOccurred())
			original := os.Stderr
			os.Stderr = warnings
			DeferCleanup(func() { os.Stderr = original; warnings.Close() })
			got := selectNames(repo, "Extension")
			if !persistent {
				Expect(got).To(Equal([]string{"Extension"}))
				Expect(calls).To(BeNumerically(">=", 2))
				return
			}
			Expect(got).To(Equal([]string{"Editor", "Extension"}))
			Expect(calls).To(Equal(3))
			_ = selectNames(repo, "Extension")
			_, err = warnings.Seek(0, io.SeekStart)
			Expect(err).NotTo(HaveOccurred())
			data, err := io.ReadAll(warnings)
			Expect(err).NotTo(HaveOccurred())
			Expect(strings.Count(string(data), "couldn't check Editor")).To(Equal(1))
		}, Entry("recovers on retry", false), Entry("names a persistent failure once", true))

		It("plans a tracked dependency again when the provider reports it is gone", func() {
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("zstd")).To(Succeed())
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				apt("zstd", "zstd"),
				apt("Ollama", "ollama", "zstd"),
			)
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
				Expect(provider).To(Equal("apt"))
				Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
				return sdk.Response{Results: []sdk.Result{{Item: "zstd", Status: sdk.StatusNotInstalled}}}, nil
			}))

			Expect(selectNames(repo, "Ollama")).To(Equal([]string{"zstd", "Ollama"}))
		})

		It("leaves out a tracked library with no command on PATH when the provider reports it installed", func() {
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("SQLite Libraries")).To(Succeed())
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				apt("SQLite Libraries", "libsqlite3-dev"),
				apt("DB Tool", "db-tool", "SQLite Libraries"),
			)
			queried := false
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
				queried = true
				Expect(provider).To(Equal("apt"))
				Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
				return sdk.Response{Results: []sdk.Result{{Item: "SQLite Libraries", Status: sdk.StatusInstalled}}}, nil
			}))

			Expect(selectNames(repo, "DB Tool")).To(Equal([]string{"DB Tool"}))
			Expect(queried).To(BeTrue())
		})

		It("leaves out a tracked dependency with no declared binary when the provider cannot answer", func() {
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("SQLite Libraries")).To(Succeed())
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				apt("SQLite Libraries", "libsqlite3-dev"),
				apt("DB Tool", "db-tool", "SQLite Libraries"),
			)
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
				return sdk.Response{}, nil
			}))

			Expect(selectNames(repo, "DB Tool")).To(Equal([]string{"DB Tool"}))
		})

		It("plans a tracked dependency again when the provider cannot answer and its declared binary is missing", func() {
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("Codex CLI")).To(Succeed())
			codex := apt("Codex CLI", "codex")
			codex.Verify = types.Verify{Binary: "codex"}
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				codex,
				apt("Codex ACP", "codex-acp", "Codex CLI"),
			)
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
				return sdk.Response{}, nil
			}))

			Expect(selectNames(repo, "Codex ACP")).To(Equal([]string{"Codex CLI", "Codex ACP"}))
		})

		It("doesn't trust the record when its channel is gone and the declared binary is missing", func() {
			repo := mocks.NewMockRepository()
			codex := apt("Codex CLI", "codex")
			codex.Verify = types.Verify{Binary: "codex"}
			library := apt("SQLite Libraries", "libsqlite3-dev")
			for _, app := range []types.CrossPlatformApp{codex, library} {
				Expect(repo.AddApp(app.Name)).To(Succeed())
				Expect(repo.Set(inventory.ReceiptKey(app.Name), `{"manager":"gone","channel":"gone"}`)).To(Succeed())
			}

			Expect(agentapi.DependencyPresent(repo, codex, "Codex CLI")).To(BeFalse())
			Expect(agentapi.DependencyPresent(repo, library, "SQLite Libraries")).To(BeTrue())
		})

		It("queries the provider of the recorded non-default channel for a tracked dependency", func() {
			repo := mocks.NewMockRepository()
			Expect(repo.AddApp("Multi Tool")).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Multi Tool"), `{"manager":"mise","channel":"mise"}`)).To(Succeed())
			multi := types.CrossPlatformApp{
				Name:     "Multi Tool",
				Category: "Dependency",
				Install: []types.InstallOption{
					{
						Provider:  "apt",
						Platforms: []string{"linux"},
						Config:    map[string]any{"packages": []string{"multi-tool"}},
					},
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Config:    map[string]any{"tools": []any{map[string]any{"tool": "multi-tool", "version": "latest"}}},
					},
				},
			}
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				multi,
				apt("Consumer", "consumer", "Multi Tool"),
			)
			var askedProvider string
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
				askedProvider = provider
				return sdk.Response{Results: []sdk.Result{{Item: "Multi Tool", Status: sdk.StatusNotInstalled}}}, nil
			}))

			Expect(selectNames(repo, "Consumer")).To(Equal([]string{"mise", "Multi Tool", "Consumer"}))
			Expect(askedProvider).To(Equal("mise"))
		})
	})
})
