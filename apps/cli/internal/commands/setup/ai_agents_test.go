package setup

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/agentdoctor"
	"github.com/jameswlane/devex/apps/cli/internal/agentsandbox"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/scheduler"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func aiAgentCatalogSettings(homeDir string) config.CrossPlatformSettings {
	miseOpt := func(platforms []string, specs ...string) types.InstallOption {
		tools := make([]any, 0, len(specs))
		for _, spec := range specs {
			tool := map[string]any{}
			if backend, rest, ok := strings.Cut(spec, ":"); ok {
				tool["backend"], spec = backend, rest
			}
			if i := strings.LastIndex(spec, "@"); i > 0 {
				tool["version"], spec = spec[i+1:], spec[:i]
			}
			if name, opts, ok := strings.Cut(strings.TrimSuffix(spec, "]"), "["); ok {
				key, value, _ := strings.Cut(opts, "=")
				tool["backend_options"], spec = map[string]any{key: value}, name
			}
			tool["tool"] = spec
			tools = append(tools, tool)
		}
		return types.InstallOption{Provider: "mise", Platforms: platforms, Config: map[string]any{"tools": tools}}
	}
	curlOpt := func(platforms []string, url, binary string) types.InstallOption {
		return types.InstallOption{
			Provider:  "curlpipe",
			Platforms: platforms,
			Scope:     "user",
			Verify:    types.Verify{Binary: binary},
			Config:    map[string]any{"url": url},
		}
	}
	brewOpt := func(pkg string, cask bool) types.InstallOption {
		cfg := map[string]any{"packages": []string{pkg}}
		if cask {
			cfg["cask"] = true
		}
		return types.InstallOption{Provider: "brew", Platforms: []string{"macos"}, Config: cfg}
	}
	wingetOpt := func(pkg string) types.InstallOption {
		return types.InstallOption{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{pkg}}}
	}
	all := []string{"linux", "macos", "windows"}
	unix := []string{"linux", "macos"}

	return config.CrossPlatformSettings{
		HomeDir: homeDir,
		ApplicationOverrides: []types.CrossPlatformApp{
			miseCatalogEntry(),
			{
				Name:        "Bubblewrap",
				Description: "Unprivileged sandboxing tool",
				Category:    "Dependency",
				Default:     false,
				Install:     []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bubblewrap"}}}},
			},
			{
				Name:        "socat",
				Description: "Multipurpose relay",
				Category:    "Dependency",
				Default:     false,
				Install:     []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"socat"}}}},
			},
			{
				Name:        "Claude Code",
				Description: "Anthropic's agentic coding CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					{
						Provider:             "curlpipe",
						Platforms:            []string{"linux"},
						Scope:                "user",
						Verify:               types.Verify{Binary: "claude"},
						SandboxPrerequisites: []string{"Bubblewrap", "socat"},
						Config:               map[string]any{"url": "https://claude.ai/install.sh"},
					},
					brewOpt("claude-code", true),
					wingetOpt("Anthropic.ClaudeCode"),
				},
			},
			{
				Name:        "Codex CLI",
				Description: "OpenAI's local coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					{
						Provider:             "mise",
						Platforms:            []string{"linux"},
						DependsOn:            []string{"mise"},
						SandboxPrerequisites: []string{"Bubblewrap"},
						Config:               map[string]any{"packages": []string{"codex@latest"}},
					},
					brewOpt("codex", true),
					miseOpt([]string{"windows"}, "node@lts", "npm:@openai/codex@latest"),
				},
			},
			{
				Name:        "Gemini CLI",
				Description: "Google's open-source terminal AI coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "node@lts", "npm:@google/gemini-cli@latest")},
			},
			{
				Name:        "Aider",
				Description: "AI pair programming in your terminal",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "uv@latest", "pipx:aider-chat[python=3.12]@latest")},
			},
			{
				Name:        "fast-agent",
				Description: "MCP-native AI coding agent and workflow CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "uv@latest", "pipx:fast-agent-mcp[python=3.12]@latest")},
			},
			{
				Name:        "Minion Code",
				Description: "AI coding assistant built on the Minion agent framework",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "uv@latest", "pipx:minion-code[python=3.12]@latest")},
			},
			{
				Name:        "Mistral Vibe",
				Description: "Mistral AI's open-source terminal coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "uv@latest", "pipx:mistral-vibe[python=3.14]@latest")},
			},
			{
				Name:        "Amp",
				Description: "Amp's frontier agentic coding CLI for the terminal",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					curlOpt(unix, "https://ampcode.com/install.sh", "amp"),
					miseOpt([]string{"windows"}, "node@24", "npm:@ampcode/cli@latest"),
				},
			},
			{
				Name:        "Autohand Code",
				Description: "Open-source terminal-native AI coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Verify:      types.Verify{Binary: "autohand"},
				Install: []types.InstallOption{
					miseOpt(unix, "node@24", "npm:autohand-cli@latest"),
					wingetOpt("Autohand.AutohandCodeCLI"),
				},
			},
			{
				Name:        "Cortex Code",
				Description: "Snowflake's terminal AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{curlOpt(unix, "https://ai.snowflake.com/static/cc-scripts/install.sh", "cortex")},
			},
			{
				Name:        "crow-cli",
				Description: "Minimal ACP-native AI coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "uv@latest", "pipx:crow-cli[python=3.13]@latest")},
			},
			{
				Name:        "Cursor CLI",
				Description: "Cursor's standalone terminal AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{curlOpt(unix, "https://cursor.com/install", "cursor-agent")},
			},
			{
				Name:        "Devin",
				Description: "Cognition's terminal AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Verify:      types.Verify{Binary: "devin"},
				Install:     []types.InstallOption{miseOpt(all, "node@24", "npm:devin@latest")},
			},
			{
				Name:        "fx",
				Description: "Vercel Labs' tiny native Zig coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{curlOpt(unix, "https://fx.sh/setup.sh", "fx")},
			},
			{
				Name:        "Harn",
				Description: "Programming language and runtime for AI coding agents",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{curlOpt(unix, "https://harnlang.com/install.sh", "harn")},
			},
			{
				Name:        "Junie",
				Description: "JetBrains' LLM-agnostic terminal AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					curlOpt(unix, "https://junie.jetbrains.com/install.sh", "junie"),
					miseOpt([]string{"windows"}, "node@24", "npm:@jetbrains/junie@latest"),
				},
			},
			{
				Name:        "Kilo",
				Description: "Open-source terminal AI coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					curlOpt([]string{"linux"}, "https://kilo.ai/cli/install", "kilo"),
					brewOpt("Kilo-Org/tap/kilo", false),
					miseOpt([]string{"windows"}, "node@24", "npm:@kilocode/cli@latest"),
				},
			},
			{
				Name:        "Kimchi",
				Description: "Multi-model terminal AI coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Verify:      types.Verify{Binary: "kimchi"},
				Install: []types.InstallOption{
					miseOpt([]string{"linux"}, "github:getkimchi/kimchi@latest"),
					brewOpt("getkimchi/tap/kimchi", false),
				},
			},
			{
				Name:        "Kiro CLI",
				Description: "Amazon's terminal AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{curlOpt(unix, "https://cli.kiro.dev/install", "kiro-cli")},
			},
			{
				Name:        "Muse Code",
				Description: "Meta's terminal AI coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{curlOpt(unix, "https://dev.meta.ai/install.sh", "muse")},
			},
			{
				Name:        "Poolside",
				Description: "Poolside's terminal and ACP AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install:     []types.InstallOption{miseOpt(all, "github:poolsideai/pool@latest")},
			},
			{
				Name:        "Stakpak",
				Description: "Open-source DevOps AI coding agent CLI",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					miseOpt([]string{"linux", "windows"}, "github:stakpak/agent@latest"),
					brewOpt("stakpak/stakpak/stakpak", false),
				},
			},
			{
				Name:        "VT Code",
				Description: "Open-source Rust terminal coding agent",
				Category:    CategoryAICodingAgents,
				Default:     false,
				Install: []types.InstallOption{
					curlOpt([]string{"linux"}, "https://raw.githubusercontent.com/vinhnx/vtcode/main/scripts/install.sh", "vtcode"),
					brewOpt("vinhnx/tap/vtcode", false),
				},
			},
		},
	}
}

var _ = Describe("AI Coding Agents Setup Flow", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		GinkgoT().Setenv("SHELL", "/bin/bash")

		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		settings = aiAgentCatalogSettings(homeDir)
		repo = mocks.NewMockRepository()
	})

	Describe("Step navigation and multi-select UI", func() {
		It("navigates forward and backward across Linux bash, Linux zsh, and Windows paths", func() {
			// Linux bash with nothing selected -> skips preset step.
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux", Distribution: "ubuntu"})
			model.step = StepDatabases
			Expect(model.selections.selectedAIAgents).To(BeEmpty())

			model, _ = model.nextStep()
			Expect(model.step).To(Equal(StepAIAgents))

			view := model.View().Content
			Expect(view).To(ContainSubstring("Agent CLIs"))
			Expect(view).NotTo(ContainSubstring("AI editors"))
			Expect(view).NotTo(ContainSubstring("Local models"))
			Expect(view).To(ContainSubstring("Claude Code"))

			// Enter with nothing selected skips preset and advances to Shell.
			model, _ = model.handleEnter()
			Expect(model.step).To(Equal(StepShell))

			// Going back from Shell returns to AI Agents.
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepAIAgents))

			// Going back from AI Agents returns to Databases.
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepDatabases))

			// Select a harness agent (Claude Code) and advance -> reaches Preset step.
			model, _ = model.nextStep()
			Expect(model.step).To(Equal(StepAIAgents))
			model.selections.selectedAIAgents["Claude Code"] = true
			model, _ = model.handleEnter()
			Expect(model.step).To(Equal(StepAIAgentPreset))
			Expect(model.View().Content).To(ContainSubstring("Leave permission modes unchanged"))
			Expect(model.View().Content).To(ContainSubstring("balanced"))
			Expect(model.View().Content).To(ContainSubstring("strict"))

			// Advance to Shell, select zsh, verify zsh -> OhMyZsh -> Theme and full reverse back to Preset -> AIAgents.
			model, _ = model.handleEnter()
			Expect(model.step).To(Equal(StepShell))
			model.selections.selectedShell = 0 // zsh
			model, _ = model.nextStep()
			Expect(model.step).To(Equal(StepOhMyZsh))
			model, _ = model.nextStep()
			Expect(model.step).To(Equal(StepTheme))
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepOhMyZsh))
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepShell))
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepAIAgentPreset))
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepAIAgents))

			// Windows path skips Shell and goes directly to Theme (and back from Theme).
			winModel := NewSetupModel(repo, settings, platform.DetectionResult{OS: "windows"})
			winModel.step = StepDatabases
			winModel, _ = winModel.nextStep()
			Expect(winModel.step).To(Equal(StepAIAgents))
			winModel, _ = winModel.handleEnter()
			Expect(winModel.step).To(Equal(StepTheme))
			winModel, _ = winModel.prevStep()
			Expect(winModel.step).To(Equal(StepAIAgents))

			winModel.selections.selectedAIAgents["Claude Code"] = true
			winModel, _ = winModel.handleEnter()
			Expect(winModel.step).To(Equal(StepAIAgentPreset))
			winModel, _ = winModel.handleEnter()
			Expect(winModel.step).To(Equal(StepTheme))
			winModel, _ = winModel.prevStep()
			Expect(winModel.step).To(Equal(StepAIAgentPreset))
		})

		It("offers the preset step only when a selected app maps to a harness ID", func() {
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.step = StepAIAgents
			// Select non-harness agents only -> preset step is skipped.
			for _, name := range []string{
				"Aider", "Amp", "Autohand Code", "Cortex Code", "crow-cli", "Cursor CLI",
				"Devin", "fast-agent", "fx", "Harn", "Junie", "Kilo", "Kimchi",
				"Kiro CLI", "Minion Code", "Mistral Vibe", "Muse Code", "Poolside",
				"Stakpak", "VT Code",
			} {
				model.step = StepAIAgents
				model.selections.selectedAIAgents = map[string]bool{name: true}
				model, _ = model.handleEnter()
				Expect(model.step).To(Equal(StepShell), name)
			}

			// Select Claude Code (harness agent) -> preset step is shown.
			model, _ = model.prevStep()
			Expect(model.step).To(Equal(StepAIAgents))
			model.selections.selectedAIAgents["Claude Code"] = true
			model, _ = model.handleEnter()
			Expect(model.step).To(Equal(StepAIAgentPreset))

			// Space toggles preset options.
			model, _ = model.handleDown()
			model, _ = model.handleSpace()
			Expect(model.selections.aiAgentPreset).To(Equal(config.AgentPresetBalanced))
			model, _ = model.handleDown()
			model, _ = model.handleSpace()
			Expect(model.selections.aiAgentPreset).To(Equal(config.AgentPresetStrict))
		})

		It("shows additional group headings only when apps exist in those categories", func() {
			settings.ApplicationOverrides = append(settings.ApplicationOverrides,
				types.CrossPlatformApp{Name: "Herdr", Category: CategoryAIAgentHarnesses, Install: []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Scope: "user", Verify: types.Verify{Binary: "herdr"}, Config: map[string]any{"url": "https://herdr.dev/install.sh"}}}},
				types.CrossPlatformApp{Name: "Cursor", Category: CategoryAIEditors, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"cursor"}}}}},
				types.CrossPlatformApp{Name: "Ollama", Category: CategoryLocalModels, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"ollama"}}}}},
			)
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.step = StepAIAgents
			model.cursor = 0
			// The list scrolls once the catalog has more agents than fit, so
			// collect every window while moving down through all of them.
			var views strings.Builder
			for i := 0; i < 200; i++ {
				views.WriteString(model.View().Content)
				previous := model.cursor
				model, _ = model.handleDown()
				if model.cursor == previous {
					break
				}
			}
			view := views.String()
			model.cursor = 0
			Expect(view).To(ContainSubstring("Agent CLIs"))
			Expect(view).To(ContainSubstring("Agent harnesses"))
			Expect(view).To(ContainSubstring("AI editors"))
			Expect(view).To(ContainSubstring("Local models"))
			Expect(view).To(ContainSubstring("Herdr"))
			Expect(view).To(ContainSubstring("Cursor"))
			Expect(view).To(ContainSubstring("Ollama"))

			// Toggling via keyboard space selects the first entry (Aider, alphabetical in Agent CLIs).
			updated, _ := model.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
			model = updated.(*SetupModel)
			Expect(model.selections.selectedAIAgents).To(HaveKeyWithValue("Aider", true))
		})
	})

	Describe("Install plan and sandbox prerequisites", func() {
		It("adds selected agents and expands Linux sandbox prerequisites before them", func() {
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true
			model.selections.selectedAIAgents["Codex CLI"] = true
			model.selections.aiAgentPreset = config.AgentPresetBalanced

			apps := model.buildAppList()
			names := make([]string, 0, len(apps))
			for _, app := range apps {
				names = append(names, app.Name)
			}
			Expect(names).To(ContainElements("mise", "Bubblewrap", "socat", "Claude Code", "Codex CLI"))
			Expect(indexOf(names, "Bubblewrap")).To(BeNumerically("<", indexOf(names, "Claude Code")))
			Expect(indexOf(names, "socat")).To(BeNumerically("<", indexOf(names, "Claude Code")))
			Expect(indexOf(names, "Bubblewrap")).To(BeNumerically("<", indexOf(names, "Codex CLI")))

			// Deduplication: Bubblewrap appears once even though both Claude Code and Codex CLI require it.
			bwrapCount := 0
			for _, n := range names {
				if n == "Bubblewrap" {
					bwrapCount++
				}
			}
			Expect(bwrapCount).To(Equal(1))

			planView := model.renderInstallPlan()
			Expect(planView).To(ContainSubstring("Bubblewrap"))
			Expect(planView).To(ContainSubstring("socat"))
			Expect(planView).To(ContainSubstring("Claude Code"))
			Expect(planView).To(ContainSubstring("agents.yaml"))
			Expect(planView).To(ContainSubstring("preset: balanced"))
		})

		It("leaves agents and agents.yaml out of the plan when nothing is selected", func() {
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			apps := model.buildAppList()
			for _, app := range apps {
				Expect(app.Category).NotTo(Equal(CategoryAICodingAgents))
				Expect(app.Name).NotTo(Equal("Bubblewrap"))
				Expect(app.Name).NotTo(Equal("socat"))
			}
			Expect(model.renderInstallPlan()).NotTo(ContainSubstring("agents.yaml"))
		})
	})

	Describe("agents.yaml writing, apply, warnings, and doctor summary", func() {
		var (
			origApply  func(context.Context, *bootstrap.PluginBootstrap, config.AgentsConfig) error
			origProbe  func() agentdoctor.Probe
			applyCalls []config.AgentsConfig
			applyErr   error
		)

		BeforeEach(func() {
			applyCalls = nil
			applyErr = nil
			origApply = applyAIAgentsConfig
			origProbe = newAgentDoctorProbe
			applyAIAgentsConfig = func(_ context.Context, _ *bootstrap.PluginBootstrap, cfg config.AgentsConfig) error {
				applyCalls = append(applyCalls, cfg)
				return applyErr
			}
			DeferCleanup(func() {
				applyAIAgentsConfig = origApply
				newAgentDoctorProbe = origProbe
			})
		})

		fakeProbeWithSecret := func(secret string) agentdoctor.Probe {
			binDir := filepath.Join(homeDir, "fake-bin")
			Expect(os.MkdirAll(binDir, 0o755)).To(Succeed())
			for _, bin := range []string{"claude", "gemini"} {
				p := filepath.Join(binDir, bin)
				Expect(os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
			}
			return agentdoctor.Probe{
				GOOS: "linux",
				Now:  func() time.Time { return time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC) },
				Getenv: func(key string) string {
					switch key {
					case "HOME":
						return homeDir
					case "PATH":
						return binDir
					case "ANTHROPIC_API_KEY":
						return secret
					default:
						return ""
					}
				},
				Stat: os.Stat,
				ReadFile: func(path string) ([]byte, error) {
					return nil, os.ErrNotExist
				},
				Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
					if len(args) > 0 && args[0] == "--version" {
						// Deliberately echo secret in version output to prove redaction works.
						return []byte("1.2.3 token=" + secret + "\n"), nil
					}
					return nil, nil
				},
				EvalSymlinks: func(path string) (string, error) { return path, nil },
				UserHomeDir:  func() (string, error) { return homeDir, nil },
				SandboxProbe: agentsandbox.Probe{GOOS: "linux"},
			}
		}

		It("writes minimal agents.yaml when absent, applies it, and renders redacted doctor + login summary", func() {
			const secretVal = "sk-ant-super-secret-value-1234567890"
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret(secretVal) }

			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true
			model.selections.selectedAIAgents["Gemini CLI"] = true
			model.selections.aiAgentPreset = config.AgentPresetStrict
			model.installation.outcomeRecorder().Record("Claude Code", tui.OutcomeInstalled, nil)
			model.installation.outcomeRecorder().Record("Gemini CLI", tui.OutcomeInstalled, nil)

			recordSelectedAgentsInstalled(model)
			model.handleAIAgentsConfiguration(context.Background(), nil)

			agentsPath := filepath.Join(settings.GetUserConfigDir(), "agents.yaml")
			data, err := os.ReadFile(agentsPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("- claude"))
			Expect(string(data)).To(ContainSubstring("- gemini"))
			Expect(string(data)).To(ContainSubstring("preset: strict"))

			Expect(applyCalls).To(HaveLen(1))
			Expect(applyCalls[0].Enabled).To(Equal([]string{"claude", "gemini"}))
			Expect(applyCalls[0].Preset).To(Equal("strict"))
			Expect(model.HasErrors()).To(BeFalse())

			// Verify both TUI completion view and automated completion stdout include doctor + login lines and NO secret.
			model.step = StepComplete
			tuiView := model.View().Content
			Expect(tuiView).To(ContainSubstring("Agent Doctor"))
			Expect(tuiView).To(ContainSubstring("claude"))
			Expect(tuiView).To(ContainSubstring("devex agent login claude"))
			Expect(tuiView).To(ContainSubstring("Gemini CLI"))
			Expect(tuiView).To(ContainSubstring("/auth"))
			Expect(tuiView).NotTo(ContainSubstring(secretVal))

			stdout := captureStdout(func() {
				printAutomatedSetupCompletion(model)
			})
			Expect(stdout).To(ContainSubstring("Agent Doctor"))
			Expect(stdout).To(ContainSubstring("devex agent login claude"))
			Expect(stdout).To(ContainSubstring("Gemini CLI"))
			Expect(stdout).NotTo(ContainSubstring(secretVal))
		})

		It("omits preset from written agents.yaml when left unchanged", func() {
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret("") }

			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true
			model.selections.aiAgentPreset = ""

			recordSelectedAgentsInstalled(model)
			model.handleAIAgentsConfiguration(context.Background(), nil)

			agentsPath := filepath.Join(settings.GetUserConfigDir(), "agents.yaml")
			data, err := os.ReadFile(agentsPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("- claude"))
			Expect(string(data)).NotTo(ContainSubstring("preset:"))
		})

		It("keeps an existing agents.yaml untouched and notes it in the summary", func() {
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret("") }

			agentsPath := filepath.Join(settings.GetUserConfigDir(), "agents.yaml")
			Expect(os.MkdirAll(filepath.Dir(agentsPath), 0o750)).To(Succeed())
			original := "agents:\n  enabled:\n    - claude\n  instructions: Keep my custom instructions\n"
			Expect(os.WriteFile(agentsPath, []byte(original), 0o600)).To(Succeed())

			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true
			model.selections.selectedAIAgents["Codex CLI"] = true
			model.selections.aiAgentPreset = config.AgentPresetStrict

			recordSelectedAgentsInstalled(model)
			model.handleAIAgentsConfiguration(context.Background(), nil)

			after, err := os.ReadFile(agentsPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(after)).To(Equal(original))
			Expect(model.installation.getChanges()).To(ContainElement(keptAgentsConfigNote))
			Expect(applyCalls).To(BeEmpty())
		})

		It("neither writes nor applies agents.yaml when another tier already configures agents", func() {
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret("") }

			tierSettings := settings
			tierSettings.Agents = config.AgentsConfig{Enabled: []string{"codex"}}
			model := NewSetupModel(repo, tierSettings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true

			Expect(model.renderAIAgentsPreview()).To(ContainSubstring("Keep existing agents configuration unchanged"))
			recordSelectedAgentsInstalled(model)
			model.handleAIAgentsConfiguration(context.Background(), nil)

			_, statErr := os.Stat(filepath.Join(tierSettings.GetUserConfigDir(), "agents.yaml"))
			Expect(os.IsNotExist(statErr)).To(BeTrue())
			Expect(applyCalls).To(BeEmpty())
			Expect(model.installation.getChanges()).To(ContainElement(keptAgentsConfigNote))
		})

		It("configures only agents whose install succeeded", func() {
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret("") }
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true
			model.selections.selectedAIAgents["Codex CLI"] = true
			model.installation.outcomeRecorder().Record("Claude Code", tui.OutcomeNotRun, nil)

			model.handleAIAgentsConfiguration(context.Background(), nil)

			_, statErr := os.Stat(filepath.Join(settings.GetUserConfigDir(), "agents.yaml"))
			Expect(os.IsNotExist(statErr)).To(BeTrue())
			Expect(applyCalls).To(BeEmpty())
		})

		It("reports tool-agents apply failures as warnings without failing setup", func() {
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret("") }
			applyErr = errors.New("tool-agents plugin unavailable")

			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})
			model.selections.selectedAIAgents["Claude Code"] = true

			recordSelectedAgentsInstalled(model)
			model.handleAIAgentsConfiguration(context.Background(), nil)

			Expect(model.HasErrors()).To(BeFalse())
			Expect(model.CompletionError()).NotTo(HaveOccurred())
			// setup prints this on the normal terminal after the wizard's alternate screen closes.
			var finalModel tea.Model = model
			summarizer, ok := finalModel.(interface{ CompletionReport() string })
			Expect(ok).To(BeTrue())
			Expect(summarizer.CompletionReport()).To(ContainSubstring("tool-agents plugin unavailable"))
			model.step = StepComplete
			Expect(model.View().Content).To(ContainSubstring("AI coding agent warnings"))
			Expect(model.View().Content).To(ContainSubstring("tool-agents plugin unavailable"))
		})

		It("writes nothing and applies nothing when no agents are selected", func() {
			newAgentDoctorProbe = func() agentdoctor.Probe { return fakeProbeWithSecret("") }
			model := NewSetupModel(repo, settings, platform.DetectionResult{OS: "linux"})

			recordSelectedAgentsInstalled(model)
			model.handleAIAgentsConfiguration(context.Background(), nil)

			agentsPath := filepath.Join(settings.GetUserConfigDir(), "agents.yaml")
			_, err := os.Stat(agentsPath)
			Expect(os.IsNotExist(err)).To(BeTrue())
			Expect(applyCalls).To(BeEmpty())
			Expect(model.renderAIAgentsSummary()).To(BeEmpty())
		})

		It("writes nothing and applies nothing during dry-run automated setup", func() {
			if runtime.GOOS != "linux" {
				Skip("fixtures model Linux automated setup")
			}
			origCheck := installedAppsCheck
			installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }
			DeferCleanup(func() { installedAppsCheck = origCheck })

			viper.Set("dry-run", true)
			viper.Set("setup.ai_agents.apps", []string{"Claude Code"})
			viper.Set("setup.ai_agents.preset", "balanced")

			stdout := captureStdout(func() {
				Expect(RunAutomatedSetup(context.Background(), repo, settings)).To(Succeed())
			})
			Expect(stdout).To(ContainSubstring("Claude Code"))
			Expect(stdout).To(ContainSubstring("Bubblewrap"))
			Expect(stdout).To(ContainSubstring("socat"))
			Expect(stdout).To(ContainSubstring("agents.yaml"))
			Expect(stdout).To(ContainSubstring("preset: balanced"))

			agentsPath := filepath.Join(settings.GetUserConfigDir(), "agents.yaml")
			_, err := os.Stat(agentsPath)
			Expect(os.IsNotExist(err)).To(BeTrue())
			Expect(applyCalls).To(BeEmpty())
		})
	})

	Describe("Non-interactive configuration parsing", func() {
		It("matches configured agent names case-insensitively and populates the automated plan", func() {
			if runtime.GOOS != "linux" {
				Skip("fixtures model Linux automated setup")
			}
			viper.Set("setup.ai_agents.apps", []string{
				"claude code", "AIDER", "amp", "autohand code", "cortex code", "crow-cli",
				"cursor cli", "devin", "fast-agent", "FX", "harn", "junie", "kilo",
				"kimchi", "kiro cli", "MINION CODE", "mistral vibe", "muse code",
				"poolside", "stakpak", "vt code",
			})
			viper.Set("setup.ai_agents.preset", "balanced")

			model, err := createAutomatedSetupModel(repo, settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(model.selections.selectedAIAgents).To(Equal(map[string]bool{
				"Claude Code":   true,
				"Aider":         true,
				"Amp":           true,
				"Autohand Code": true,
				"Cortex Code":   true,
				"crow-cli":      true,
				"Cursor CLI":    true,
				"Devin":         true,
				"fast-agent":    true,
				"fx":            true,
				"Harn":          true,
				"Junie":         true,
				"Kilo":          true,
				"Kimchi":        true,
				"Kiro CLI":      true,
				"Minion Code":   true,
				"Mistral Vibe":  true,
				"Muse Code":     true,
				"Poolside":      true,
				"Stakpak":       true,
				"VT Code":       true,
			}))
			Expect(model.selections.aiAgentPreset).To(Equal("balanced"))

			apps := model.buildAppList()
			names := make([]string, 0, len(apps))
			for _, app := range apps {
				names = append(names, app.Name)
			}
			Expect(names).To(ContainElements(
				"Bubblewrap", "socat", "Claude Code", "Aider", "Amp", "Autohand Code",
				"Cortex Code", "crow-cli", "Cursor CLI", "Devin", "fast-agent", "fx",
				"Harn", "Junie", "Kilo", "Kimchi", "Kiro CLI", "Minion Code",
				"Mistral Vibe", "Muse Code", "Poolside", "Stakpak", "VT Code",
			))
		})

		It("skips AI agents by default when no config is set", func() {
			model, err := createAutomatedSetupModel(repo, settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(model.selections.selectedAIAgents).To(BeEmpty())
			for _, app := range model.buildAppList() {
				Expect(app.Category).NotTo(Equal(CategoryAICodingAgents))
			}
		})

		It("rejects unknown agent names with a clear list of valid names", func() {
			if runtime.GOOS != "linux" {
				Skip("fixtures model Linux automated setup")
			}
			viper.Set("setup.ai_agents.apps", []string{"NotAnAgent"})
			_, err := createAutomatedSetupModel(repo, settings)
			Expect(err).To(MatchError(And(
				ContainSubstring(`unknown AI coding agent "NotAnAgent"`),
				ContainSubstring("Claude Code"),
				ContainSubstring("Codex CLI"),
			)))
		})

		It("rejects invalid and forbidden presets", func() {
			viper.Set("setup.ai_agents.preset", "yolo")
			_, err := createAutomatedSetupModel(repo, settings)
			Expect(err).To(MatchError(ContainSubstring(config.ErrAgentsSkipPermissions)))

			viper.Set("setup.ai_agents.preset", "unknown-preset")
			_, err = createAutomatedSetupModel(repo, settings)
			Expect(err).To(MatchError(ContainSubstring("unsupported preset")))
		})
	})

	Describe("Shipped catalog AI coding agents", func() {
		var shippedSettings config.CrossPlatformSettings

		BeforeEach(func() {
			GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
			GinkgoT().Setenv("DEVEX_ENV", "dev")
			base := config.CrossPlatformSettings{HomeDir: homeDir}
			Expect(config.WriteDefaultConfig(base.GetConfigDir())).To(Succeed())
			loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
			shippedSettings = loaded
		})

		It("exposes all newly added AI coding agents in StepAIAgents and automated setup", func() {
			if runtime.GOOS != "linux" {
				Skip("shipped Linux catalog setup test")
			}
			newAgents := []string{
				"Auggie CLI",
				"Bob",
				"Cline",
				"Codebuddy Code",
				"DeepAgents",
				"DimCode",
				"Dirac",
				"Factory Droid",
				"Grok Build",
				"MiniMax Code",
				"Nova",
				"Pi",
				"Qoder CLI",
				"Qwen Code",
				"siGit Code",
			}

			detected := platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}
			available := getAvailableAIAgentApps(shippedSettings, detected)
			availableNames := make([]string, 0, len(available))
			for _, app := range available {
				availableNames = append(availableNames, app.Name)
			}
			for _, name := range newAgents {
				Expect(availableNames).To(ContainElement(name))
			}

			model := NewSetupModel(repo, shippedSettings, detected)
			model.step = StepAIAgents
			view := model.View().Content
			Expect(view).To(ContainSubstring("Agent CLIs"))
			Expect(view).To(ContainSubstring("Auggie CLI"))

			// Selecting non-harness agents skips StepAIAgentPreset and advances directly to StepShell.
			for _, name := range newAgents {
				model.selections.selectedAIAgents[name] = true
			}
			model, _ = model.handleEnter()
			Expect(model.step).To(Equal(StepShell))

			viper.Set("setup.ai_agents.apps", newAgents)
			autoModel, err := createAutomatedSetupModel(repo, shippedSettings)
			Expect(err).NotTo(HaveOccurred())
			for _, name := range newAgents {
				Expect(autoModel.selections.selectedAIAgents).To(HaveKeyWithValue(name, true))
			}

			apps := autoModel.buildAppList()
			names := make([]string, 0, len(apps))
			for _, app := range apps {
				names = append(names, app.Name)
			}
			for _, name := range newAgents {
				Expect(names).To(ContainElement(name))
			}
		})

		Context("missing native prerequisites from shipped catalog (#710)", func() {
			planForAgent := func(detected platform.DetectionResult, agentName string) (*SetupModel, []planItem, []string) {
				DeferCleanup(testhelper.PinFirstPartyProviders())
				DeferCleanup(types.PinCatalogOSForTesting(detected.OS))
				DeferCleanup(types.PinCatalogPlatformForTesting(detected))
				original := dependencyPresentCheck
				DeferCleanup(func() { dependencyPresentCheck = original })
				dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }

				model := NewSetupModel(repo, shippedSettings, detected)
				model.selections.skipDefaultApps = true
				model.selections.selectedLangs = map[int]bool{}
				model.selections.selectedDBs = map[int]bool{}
				model.selections.selectedAIAgents = map[string]bool{agentName: true}

				plan := model.installPlan()
				names := make([]string, 0, len(plan))
				for _, item := range plan {
					names = append(names, item.app.Name)
				}
				return model, plan, names
			}

			DescribeTable("plans curl, zstd, and Ollama on Linux distributions without zstd",
				func(detected platform.DetectionResult, provider string) {
					model, plan, names := planForAgent(detected, "Ollama")
					Expect(names).To(Equal([]string{"curl", "zstd", "Ollama"}))
					Expect(model.platformOption(plan[0].app).Provider).To(Equal(provider))
					Expect(model.platformOption(plan[1].app).Provider).To(Equal(provider))
					Expect(model.platformOption(plan[2].app).Provider).To(Equal("curlpipe"))

					dependsOn := map[string][]string{}
					for _, task := range scheduler.Applications(planApps(plan), nil) {
						dependsOn[task.ID] = task.DependsOn
					}
					Expect(dependsOn["Ollama"]).To(ContainElement("zstd"))
				},
				Entry("Ubuntu (apt)",
					platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"},
					"apt"),
				Entry("Fedora (dnf)",
					platform.DetectionResult{OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64"},
					"dnf"),
				Entry("Arch (pacman)",
					platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"},
					"pacman"),
				Entry("openSUSE (zypper)",
					platform.DetectionResult{OS: "linux", Distribution: "opensuse-tumbleweed", DistributionLike: []string{"opensuse", "suse"}, Architecture: "amd64"},
					"zypper"),
			)

			It("plans Node.js before Gemini CLI on Linux", func() {
				ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"}
				_, _, names := planForAgent(ubuntu, "Gemini CLI")
				Expect(names).To(Equal([]string{"curl", "mise", "Node.js", "Gemini CLI"}))
			})

			It("plans git through dnf for Claude Squad on Fedora", func() {
				fedora := platform.DetectionResult{OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64"}
				model, plan, names := planForAgent(fedora, "Claude Squad")
				gitIdx := indexOf(names, "git")
				Expect(gitIdx).To(BeNumerically(">=", 0))
				Expect(gitIdx).To(BeNumerically("<", indexOf(names, "Claude Squad")))
				Expect(model.platformOption(plan[gitIdx].app).Provider).To(Equal("dnf"))
			})

			ubuntuPlatform := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"}
			macosPlatform := platform.DetectionResult{OS: "darwin", Distribution: "macos", Architecture: "arm64"}

			DescribeTable("plans the missing agent and its sandbox prerequisites when an ACP connector is selected (#1268)",
				func(detected platform.DetectionResult, connector, agent string, expected []string) {
					_, plan, names := planForAgent(detected, connector)
					Expect(names).To(Equal(expected))

					dependsOn := map[string][]string{}
					for _, task := range scheduler.Applications(planApps(plan), nil) {
						dependsOn[task.ID] = task.DependsOn
					}
					Expect(dependsOn[connector]).To(ContainElement(agent))
				},
				Entry("Codex ACP on Ubuntu", ubuntuPlatform, "Codex ACP", "Codex CLI",
					[]string{"curl", "mise", "Bubblewrap", "Codex CLI", "Codex ACP"}),
				Entry("Codex ACP on macOS", macosPlatform, "Codex ACP", "Codex CLI",
					[]string{"mise", "Codex CLI", "Codex ACP"}),
				Entry("Claude Agent ACP on Ubuntu", ubuntuPlatform, "Claude Agent ACP", "Claude Code",
					[]string{"curl", "mise", "Bubblewrap", "socat", "Claude Code", "Claude Agent ACP"}),
				Entry("Claude Agent ACP on macOS", macosPlatform, "Claude Agent ACP", "Claude Code",
					[]string{"mise", "Claude Code", "Claude Agent ACP"}),
				Entry("amp-acp on Ubuntu", ubuntuPlatform, "amp-acp", "Amp",
					[]string{"curl", "mise", "Amp", "amp-acp"}),
				Entry("amp-acp on macOS", macosPlatform, "amp-acp", "Amp",
					[]string{"mise", "Amp", "amp-acp"}),
				Entry("pi-acp on Ubuntu", ubuntuPlatform, "pi-acp", "Pi",
					[]string{"curl", "mise", "Pi", "pi-acp"}),
				Entry("pi-acp on macOS", macosPlatform, "pi-acp", "Pi",
					[]string{"mise", "Pi", "pi-acp"}),
				Entry("MiniMax Code ACP on Ubuntu", ubuntuPlatform, "MiniMax Code ACP", "MiniMax Code",
					[]string{"curl", "mise", "MiniMax Code", "MiniMax Code ACP"}),
				Entry("MiniMax Code ACP on macOS", macosPlatform, "MiniMax Code ACP", "MiniMax Code",
					[]string{"mise", "MiniMax Code", "MiniMax Code ACP"}),
			)

			It("plans Codex CLI once before Codex ACP with its chosen channel when both are selected (#1268)", func() {
				model, _, _ := planForAgent(ubuntuPlatform, "Codex ACP")
				model.selections.selectedAIAgents["Codex CLI"] = true
				model.selections.selectedChannels["Codex CLI"] = "mise"

				plan := model.installPlan()
				names := make([]string, 0, len(plan))
				for _, item := range plan {
					names = append(names, item.app.Name)
				}
				Expect(names).To(Equal([]string{"curl", "mise", "Bubblewrap", "Codex CLI", "Codex ACP"}))

				codex := plan[indexOf(names, "Codex CLI")]
				Expect(codex.group).To(Equal(planDependency))
				Expect(codex.reason).To(Equal("AI agents: Codex ACP"))
				Expect(codex.app.SelectedChannel()).To(Equal("mise"))
			})

			It("plans neither Codex CLI nor Bubblewrap for Codex ACP when Codex CLI is already present (#1268)", func() {
				model, _, _ := planForAgent(ubuntuPlatform, "Codex ACP")
				dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
				model.dependencyPresent = nil // forget the answers cached by the first plan

				names := make([]string, 0, 3)
				for _, item := range model.installPlan() {
					names = append(names, item.app.Name)
				}
				Expect(names).To(Equal([]string{"curl", "mise", "Codex ACP"}))
			})

			It("finds an agent on PATH whichever channel is configured for it (#1268)", func() {
				model, _, _ := planForAgent(ubuntuPlatform, "Codex ACP")
				dependencyPresentCheck = agentapi.DependencyPresent
				model.dependencyPresent = nil // forget the answers cached by the first plan
				viper.Set("channels", map[string]string{"codex-cli": "npm"})
				bin := GinkgoT().TempDir()
				GinkgoT().Setenv("PATH", bin)
				hasCodex := func() bool {
					return slices.ContainsFunc(model.installPlan(), func(item planItem) bool { return item.app.Name == "Codex CLI" })
				}
				Expect(hasCodex()).To(BeTrue())

				binary := "codex"
				if runtime.GOOS == "windows" {
					binary += ".exe" // LookPath needs an executable extension there
				}
				Expect(os.WriteFile(filepath.Join(bin, binary), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
				model.dependencyPresent = nil
				Expect(hasCodex()).To(BeFalse())
			})

			DescribeTable("plans sandbox prerequisites for Claude Code only on distributions with a catalog installer (#700)",
				func(detected platform.DetectionResult, provider string) {
					model, plan, names := planForAgent(detected, "Claude Code")
					claudeIdx := indexOf(names, "Claude Code")
					Expect(claudeIdx).To(BeNumerically(">=", 0))

					if provider == "" {
						Expect(names).NotTo(ContainElement("Bubblewrap"))
						Expect(names).NotTo(ContainElement("socat"))
						return
					}

					for _, prereq := range []string{"Bubblewrap", "socat"} {
						idx := indexOf(names, prereq)
						Expect(idx).To(BeNumerically(">=", 0), prereq)
						Expect(idx).To(BeNumerically("<", claudeIdx), prereq)
						Expect(model.platformOption(plan[idx].app).Provider).To(Equal(provider), prereq)
					}
				},
				Entry("Ubuntu (apt)",
					platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"},
					"apt"),
				Entry("Fedora 44 (dnf)",
					platform.DetectionResult{OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64"},
					"dnf"),
				Entry("Arch (pacman)",
					platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"},
					"pacman"),
				Entry("openSUSE Tumbleweed (zypper)",
					platform.DetectionResult{OS: "linux", Distribution: "opensuse-tumbleweed", DistributionLike: []string{"opensuse", "suse"}, Architecture: "amd64"},
					"zypper"),
				Entry("Alpine (no catalog installer)",
					platform.DetectionResult{OS: "linux", Distribution: "alpine", Architecture: "amd64"},
					""),
			)
		})
	})
})

func indexOf(items []string, needle string) int {
	for i, item := range items {
		if item == needle {
			return i
		}
	}
	return -1
}

func captureStdout(fn func()) string {
	orig := os.Stdout
	r, w, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()

	fn()
	Expect(w.Close()).To(Succeed())
	out := <-done
	_ = r.Close()
	return strings.TrimSpace(out)
}

// recordSelectedAgentsInstalled records a successful install for every selected agent.
func recordSelectedAgentsInstalled(model *SetupModel) {
	for _, app := range model.getSelectedAIAgentApps() {
		model.installation.outcomeRecorder().Record(app.Name, tui.OutcomeInstalled, nil)
	}
}
