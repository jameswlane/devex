package templates_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Template app dependencies, script apps, and requirements (#697)", func() {
	It("plans a script app without requiring or validating a plugin", func() {
		resolver := testAppResolver{apps: map[string]*types.AppConfig{
			"my-script": {
				BaseConfig:     types.BaseConfig{Name: "My Script", Category: "Development Tools"},
				InstallMethod:  "script",
				InstallCommand: "mkdir -p ~/.local/bin && echo ok",
			},
		}}
		planner := templates.TemplatePlanner{
			Manager:         templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver:     resolver,
			PluginAvailable: func(context.Context, string) bool { return false },
			System:          map[string]string{"os": "linux"},
			LookPath:        noCommandsOnPath,
		}
		plan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: script-test
name: Script Test
version: 1.0.0
lifecycle:
  install:
    - id: my-script
      app:
        ref: my-script
`), templates.PlanOptions{
			Action:          templates.LifecycleInstall,
			ValidatePlugins: true,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(Equal([]string{"my-script"}))
		step := plannedStep(plan, "my-script")
		Expect(step.Request.Plugin).To(BeEmpty())
		Expect(templates.StepProvider(step)).To(BeEmpty())
	})

	Context("with apps that install without a plugin", func() {
		plan := func(action, step string) (*templates.ExecutionPlan, error) {
			planner := templates.TemplatePlanner{
				Manager: templates.NewTemplateManager(GinkgoT().TempDir()),
				AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
					"Ollama": {
						BaseConfig:    types.BaseConfig{Name: "Ollama"},
						InstallMethod: "curlpipe",
						Dependencies:  []string{"zstd"},
						PostInstall:   []types.InstallCommand{{Scope: "system", Shell: "echo ollama"}},
					},
					"Tool": {BaseConfig: types.BaseConfig{Name: "Tool"}, InstallMethod: "script", InstallCommand: "echo ok"},
					"zstd": {BaseConfig: types.BaseConfig{Name: "zstd"}, InstallMethod: "apt", Packages: []string{"zstd"}},
					"curl": {BaseConfig: types.BaseConfig{Name: "curl"}, InstallMethod: "apt", Packages: []string{"curl"}},
				}},
				PluginAvailable: func(_ context.Context, name string) bool { return name != "package-manager-curlpipe" },
				System:          map[string]string{"os": "linux"},
				LookPath:        noCommandsOnPath,
			}
			return planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: no-plugin
name: No Plugin
version: 1.0.0
lifecycle:
  `+action+`:
    - id: app
      app: `+step+`
`), templates.PlanOptions{Action: templates.LifecycleAction(action), ValidatePlugins: true})
		}

		It("plans a hook-driven app and its dependencies when the curlpipe plugin is unavailable", func() {
			for _, action := range []string{"install", "maintain"} {
				result, err := plan(action, "{ ref: Ollama }")
				Expect(err).NotTo(HaveOccurred())
				Expect(plannedStep(result, "app").Request.Plugin).To(BeEmpty())
				Expect(plannedStep(result, "app").DependsOn).To(ContainElement("requires-zstd"), action)
			}
		})

		It("refuses step args, which nothing would receive", func() {
			for _, ref := range []string{"Ollama", "Tool"} {
				_, err := plan("install", "{ ref: "+ref+", args: [--dry-run] }")
				Expect(err).To(MatchError(ContainSubstring("app " + ref + " installs without a plugin, so its step cannot set args")))
			}
		})
	})

	It("plans catalog dependencies for non-plugin install methods and ignores native packages", func() {
		resolver := testAppResolver{apps: map[string]*types.AppConfig{
			"Ollama": {
				BaseConfig:    types.BaseConfig{Name: "Ollama", Category: "Local Models"},
				InstallMethod: "curlpipe",
				Dependencies:  []string{"zstd", "libfake-native-dev"},
				PostInstall:   []types.InstallCommand{{Scope: "system", Shell: "echo ollama"}},
			},
			"zstd": {
				BaseConfig:    types.BaseConfig{Name: "zstd", Category: "Dependency"},
				InstallMethod: "apt",
				Packages:      []string{"zstd"},
			},
			"curl": {
				BaseConfig:    types.BaseConfig{Name: "curl", Category: "Dependency"},
				InstallMethod: "apt",
				Packages:      []string{"curl"},
			},
		}}
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: resolver,
			System:      map[string]string{"os": "linux"},
			LookPath:    noCommandsOnPath,
		}
		plan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: ollama-test
name: Ollama Test
version: 1.0.0
lifecycle:
  install:
    - id: ollama
      app:
        ref: Ollama
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(ConsistOf("requires-curl", "requires-zstd", "ollama"))
		Expect(stepIDs(plan)[len(plan.Steps)-1]).To(Equal("ollama"))
		Expect(plannedStep(plan, "ollama").DependsOn).To(ConsistOf("requires-curl", "requires-zstd"))
	})

	It("resolves dependency aliases to canonical catalog names when matching template steps", func() {
		ghApp := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "GitHub CLI", Category: "Development Tools"},
			InstallMethod: "apt",
			Packages:      []string{"gh"},
		}
		resolver := testAppResolver{apps: map[string]*types.AppConfig{
			"GitHub CLI": ghApp,
			"github-cli": ghApp,
			"gh":         ghApp,
			"my-tool": {
				BaseConfig:    types.BaseConfig{Name: "My Tool", Category: "Development Tools"},
				InstallMethod: "apt",
				Packages:      []string{"my-tool"},
				Dependencies:  []string{"gh"},
			},
		}}
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: resolver,
			System:      map[string]string{"os": "linux"},
			LookPath:    noCommandsOnPath,
		}
		plan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: alias-test
name: Alias Test
version: 1.0.0
lifecycle:
  install:
    - id: install-gh
      order: 10
      app:
        ref: github-cli
    - id: my-tool
      order: 20
      app:
        ref: my-tool
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(Equal([]string{"install-gh", "my-tool"}))
		Expect(plannedStep(plan, "my-tool").DependsOn).To(Equal([]string{"install-gh"}))
	})

	It("does not add dependencies for non-installing app steps (remove, uninstall, is-installed)", func() {
		resolver := testAppResolver{apps: map[string]*types.AppConfig{
			"Ollama": {
				BaseConfig:    types.BaseConfig{Name: "Ollama", Category: "Local Models"},
				InstallMethod: "curlpipe",
				Dependencies:  []string{"zstd"},
				PostInstall:   []types.InstallCommand{{Scope: "system", Shell: "echo ollama"}},
			},
			"zstd": {
				BaseConfig:    types.BaseConfig{Name: "zstd", Category: "Dependency"},
				InstallMethod: "apt",
				Packages:      []string{"zstd"},
			},
		}}
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: resolver,
			System:      map[string]string{"os": "linux"},
			LookPath:    noCommandsOnPath,
		}
		for _, cmd := range []string{"remove", "uninstall", "is-installed"} {
			plan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: non-install
name: Non-Install
version: 1.0.0
lifecycle:
  install:
    - id: check-ollama
      app:
        ref: Ollama
        command: `+cmd+`
`), templates.PlanOptions{Action: templates.LifecycleInstall})
			Expect(err).NotTo(HaveOccurred(), cmd)
			Expect(stepIDs(plan)).To(Equal([]string{"check-ollama"}), cmd)
			Expect(plannedStep(plan, "check-ollama").DependsOn).To(BeEmpty(), cmd)
		}
	})

	It("plans an app that installs no package without a plugin, and only its install (#847)", func() {
		planner := templates.TemplatePlanner{
			Manager: templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{"ssh-config": {
				BaseConfig:    types.BaseConfig{Name: "ssh-config", Category: "Utilities"},
				InstallMethod: types.InstallMethodConfig,
				PostInstall:   []types.InstallCommand{{Path: []string{"~/bin"}}},
			}}},
			System:   map[string]string{"os": "linux"},
			LookPath: noCommandsOnPath,
		}
		plan := func(command string) (*templates.ExecutionPlan, error) {
			return planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: files
name: Files
version: 1.0.0
lifecycle:
  install:
    - id: ssh
      app:
        ref: ssh-config
        command: `+command+`
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		}
		got, err := plan("install")
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(got)).To(Equal([]string{"ssh"}))
		Expect(plannedStep(got, "ssh").Request.Plugin).To(BeEmpty())
		_, err = plan("uninstall")
		Expect(err).To(MatchError(ContainSubstring("devex uninstall --app \"ssh-config\"")))
	})

	It("does not introduce dependency cycles for mutual catalog dependencies", func() {
		resolver := testAppResolver{apps: map[string]*types.AppConfig{
			"root": {
				BaseConfig:    types.BaseConfig{Name: "root", Category: "Development Tools"},
				InstallMethod: "apt",
				Packages:      []string{"root"},
				Dependencies:  []string{"alpha"},
			},
			"alpha": {
				BaseConfig:    types.BaseConfig{Name: "alpha", Category: "Development Tools"},
				InstallMethod: "apt",
				Packages:      []string{"alpha"},
				Dependencies:  []string{"beta"},
			},
			"beta": {
				BaseConfig:    types.BaseConfig{Name: "beta", Category: "Development Tools"},
				InstallMethod: "apt",
				Packages:      []string{"beta"},
				Dependencies:  []string{"alpha"},
			},
		}}
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: resolver,
			System:      map[string]string{"os": "linux"},
			LookPath:    noCommandsOnPath,
		}
		plan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: cycle-test
name: Cycle Test
version: 1.0.0
lifecycle:
  install:
    - id: root
      app:
        ref: root
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(Equal([]string{"requires-beta", "requires-alpha", "root"}))
	})

	It("adds, reuses, and skips sandbox prerequisites while recording command probes", func() {
		resolver := testAppResolver{apps: map[string]*types.AppConfig{
			"Claude Code": {
				BaseConfig:           types.BaseConfig{Name: "Claude Code", Category: "AI Coding Agents"},
				InstallMethod:        "curlpipe",
				InstallScope:         "user",
				SandboxPrerequisites: []string{"Bubblewrap", "socat"},
				ProviderConfig:       map[string]any{"url": "https://claude.ai/install.sh"},
			},
			"Bubblewrap": {
				BaseConfig:    types.BaseConfig{Name: "Bubblewrap", Category: "Dependency"},
				InstallMethod: "apt",
				Packages:      []string{"bubblewrap"},
			},
			"socat": {
				BaseConfig:    types.BaseConfig{Name: "socat", Category: "Dependency"},
				InstallMethod: "apt",
				Packages:      []string{"socat"},
			},
			"curl": {
				BaseConfig:    types.BaseConfig{Name: "curl", Category: "Dependency"},
				InstallMethod: "apt",
				Packages:      []string{"curl"},
			},
		}}
		binaries := func(name, _ string) []string {
			switch name {
			case "Bubblewrap":
				return []string{"bwrap", "bubblewrap"}
			case "socat":
				return []string{"socat"}
			case "curl":
				return []string{"curl"}
			default:
				return nil
			}
		}

		// When only socat and curl are on PATH, Bubblewrap is planned and probes are recorded.
		planner := templates.TemplatePlanner{
			Manager:     templates.NewTemplateManager(GinkgoT().TempDir()),
			AppResolver: resolver,
			AppBinaries: binaries,
			System:      map[string]string{"os": "linux"},
			LookPath: func(file string) (string, error) {
				if file == "socat" || file == "curl" {
					return "/usr/bin/" + file, nil
				}
				return "", exec.ErrNotFound
			},
		}
		plan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: sandbox-test
name: Sandbox Test
version: 1.0.0
lifecycle:
  install:
    - id: claude
      app:
        ref: Claude Code
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(Equal([]string{"requires-bubblewrap", "claude"}))
		Expect(plannedStep(plan, "claude").DependsOn).To(Equal([]string{"requires-bubblewrap"}))
		Expect(plan.CommandProbes).To(Equal(map[string]bool{
			"curl":       true,
			"bwrap":      false,
			"bubblewrap": false,
			"socat":      true,
		}))

		// When the template declares Bubblewrap itself, reuse it instead of adding requires-bubblewrap.
		reusedPlan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: sandbox-reuse
name: Sandbox Reuse
version: 1.0.0
lifecycle:
  install:
    - id: my-bwrap
      order: 10
      app:
        ref: Bubblewrap
    - id: claude
      order: 20
      app:
        ref: Claude Code
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(reusedPlan)).To(Equal([]string{"my-bwrap", "claude"}))
		Expect(plannedStep(reusedPlan, "claude").DependsOn).To(Equal([]string{"my-bwrap"}))

		// When the template's own Bubblewrap step is skipped by its condition, nothing is added.
		skippedDeclaredPlan, err := planner.Plan(context.Background(), writeSpecFile(GinkgoT().TempDir(), `schema_version: devex.template/v1
id: sandbox-declared-skipped
name: Sandbox Declared Skipped
version: 1.0.0
lifecycle:
  install:
    - id: my-bwrap
      order: 10
      if: platform("darwin")
      app:
        ref: Bubblewrap
    - id: claude
      order: 20
      app:
        ref: Claude Code
`), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(skippedDeclaredPlan)).To(Equal([]string{"claude"}))
	})

	It("carries sandbox_prerequisites through directory template application decoding", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		dir := GinkgoT().TempDir()
		templateDir := filepath.Join(dir, "agent-dir")
		Expect(os.MkdirAll(templateDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(templateDir, "manifest.yaml"), []byte(`id: agent-dir
name: Agent Dir
version: 1.0.0
description: Directory template with sandbox prerequisites
`), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(templateDir, "applications.yaml"), []byte(`applications:
  - name: custom-agent
    description: Agent
    category: ai
    install:
      - provider: apt
        platforms: [linux]
        sandbox_prerequisites: [Bubblewrap, socat]
        apt:
          packages: [custom-agent]
`), 0o600)).To(Succeed())

		manager := templates.NewTemplateManager(dir)
		spec, err := manager.LoadTemplateSpecFile(filepath.Join(templateDir, "manifest.yaml"))
		Expect(err).NotTo(HaveOccurred())
		steps := spec.Lifecycle[templates.LifecycleInstall]
		Expect(steps).To(HaveLen(1))
		Expect(steps[0].App).NotTo(BeNil())
		Expect(steps[0].App.App).NotTo(BeNil())
		Expect(steps[0].App.App.SandboxPrerequisites).To(Equal([]string{"Bubblewrap", "socat"}))
	})
})
