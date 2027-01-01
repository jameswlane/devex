package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/spf13/viper"
)

// LocalSetup carries only the choices needed after installation. Account
// sign-in, SSH and desktop configuration never run in a throwaway home.
type LocalSetup struct {
	Shell          string
	ConfigureShell bool
	OhMyZsh        bool
	Theme          string
	Plugins        []string
	Git            []types.GitConfig
	Name, Email    string
	Host           string
	Agents         []string
	Preset         string
}

func FreshPlan(ctx context.Context, settings config.CrossPlatformSettings) (agentapi.SelectionResult, LocalSetup, error) {
	result := agentapi.SelectionResult{Settings: settings}
	var local LocalSetup
	if err := ValidateSetupFlow(); err != nil {
		return result, local, err
	}
	if err := agentapi.RejectNullApplications(); err != nil {
		return result, local, err
	}
	m, err := createAutomatedSetupModel(nil, settings)
	if err != nil {
		return result, local, err
	}
	m.freshSystem = true
	m.git.automated = true
	m.ctx = ctx
	list := viper.IsSet("applications")
	if list {
		if len(viper.GetStringSlice("setup.ai_agents.apps")) > 0 {
			return result, local, fmt.Errorf("setup.ai_agents.apps/--ai-agents cannot be combined with an applications list; add the agents to applications and run 'devex agent apply --init --agents <ids>'")
		}
		result, err = agentapi.SelectApplicationsWithWarnings(ctx, settings, agentapi.PlanRequest{FreshSystem: true, Channel: strings.TrimSpace(viper.GetString("channel"))})
		if err != nil {
			return result, local, err
		}
		host, err := m.gitHostPrerequisiteApps()
		if err != nil {
			return result, local, err
		}
		for _, a := range host {
			if !slices.ContainsFunc(result.Apps, func(b types.CrossPlatformApp) bool { return strings.EqualFold(a.Name, b.Name) }) {
				result.Apps = append(result.Apps, a)
			}
		}
	} else {
		plan := m.installPlan()
		if err := m.selections.conflicts.err; err != nil {
			return result, local, err
		}
		if err := joinPlanChannelErrors(plan); err != nil {
			return result, local, err
		}
		result.Apps = planApps(plan)
		result.Warnings = m.selections.conflicts.warnings
	}
	local = m.localSetup(!list)
	return result, local, ctx.Err()
}

func (m *SetupModel) localSetup(configureShell bool) LocalSetup {
	local := LocalSetup{Shell: m.getSelectedShell(), ConfigureShell: configureShell, Host: m.vcsHostName(), Preset: m.selections.aiAgentPreset}
	if m.ohMyZshStep() != nil {
		local.OhMyZsh = true
		local.Theme = m.selections.ohMyZsh.theme
		local.Plugins = m.selections.ohMyZsh.plugins
	}
	for _, app := range m.getSelectedAIAgentApps() {
		local.Agents = append(local.Agents, app.Name)
	}
	// Never read an existing identity or pass it across the container boundary.
	m.git.gitFullName = strings.TrimSpace(viper.GetString("setup.git.name"))
	m.git.gitEmail = strings.TrimSpace(viper.GetString("setup.git.email"))
	m.fillGitDefaults()
	if m.git.gitFullName != "" {
		local.Name = "DevEx Example"
	}
	if m.git.gitEmail != "" {
		local.Email = "example@example.invalid"
	}
	for _, cfg := range m.settings.Dotfiles.Git {
		cfg.Name, cfg.Email = "", ""
		local.Git = append(local.Git, cfg)
	}
	return local
}

func (l LocalSetup) ApplyShell(ctx context.Context, p *bootstrap.PluginBootstrap) error {
	return runShellSetup(ctx, p, l.Shell)
}
func (l LocalSetup) ApplyOhMyZsh(ctx context.Context, p *bootstrap.PluginBootstrap) error {
	m := SetupModel{system: SystemInfo{shells: []string{l.Shell}}}
	m.selections.ohMyZsh = ohMyZshSelection{enabled: l.OhMyZsh, theme: l.Theme, plugins: l.Plugins}
	m.pluginBootstrap = p
	if err := m.preflightOhMyZsh(ctx); err != nil {
		return err
	}
	return m.applyOhMyZsh(ctx, p)
}
func (l LocalSetup) ApplyGit(ctx context.Context, p *bootstrap.PluginBootstrap) error {
	m := SetupModel{git: GitConfiguration{gitFullName: l.Name, gitEmail: l.Email, automated: true}}
	m.settings.Dotfiles.Git = l.Git
	return m.configureLocalGit(ctx, p)
}

func (l LocalSetup) ApplyAgents(ctx context.Context, p *bootstrap.PluginBootstrap, settings config.CrossPlatformSettings, installed map[string]bool) error {
	m := SetupModel{settings: settings}
	m.selections.aiAgentPreset = l.Preset
	m.selections.selectedAIAgents = map[string]bool{}
	for _, a := range settings.GetAllApps() {
		if slices.Contains(l.Agents, a.Name) && installed[a.Name] {
			m.system.aiAgentApps = append(m.system.aiAgentApps, a)
			m.selections.selectedAIAgents[a.Name] = true
			m.installation.outcomeRecorder().Record(a.Name, tui.OutcomeInstalled, nil)
		}
	}
	m.handleAIAgentsConfiguration(ctx, p)
	if warnings := m.installation.getAIAgentWarnings(); len(warnings) > 0 {
		return errors.New(strings.Join(warnings, ", "))
	}
	return nil
}
