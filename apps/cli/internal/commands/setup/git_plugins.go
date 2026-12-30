package setup

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// gitPlugins lists the plugins the Git step runs for the current choices.
func (m *SetupModel) gitPlugins() []string {
	identity := !m.gitIdentityUnchanged() && strings.TrimSpace(m.git.gitFullName+m.git.gitEmail) != ""
	if m.git.automated && strings.TrimSpace(viper.GetString("setup.git.name")+viper.GetString("setup.git.email")) != "" {
		identity = true
	}
	var plugins []string
	if identity || len(m.settings.Dotfiles.Git) > 0 || m.git.sshMode != "" {
		plugins = append(plugins, gitplugin.Name)
	}
	return append(plugins, hostPlugins(m.vcsHostName())...)
}

func hostPlugins(host string) []string {
	if provider, ok := providers.VCSHost(host); ok {
		return []string{provider.Plugin}
	}
	return nil
}

// preflightGitPlugins stops setup before it changes anything when a Git plugin
// would act on root's configuration under sudo and can't be updated.
func (m *SetupModel) preflightGitPlugins(ctx context.Context) error {
	return ensureSudoGitPlugins(ctx, m.gitPlugins())
}

// PreflightFlowGitPlugins is the same check for a custom setup flow, whose
// actions run one after another.
func PreflightFlowGitPlugins(ctx context.Context, flow *types.SetupConfig) error {
	var names []string
	for _, step := range flow.Steps {
		if step.Action == nil {
			continue
		}
		if configure, _ := step.Action.Params["configure_git"].(bool); configure && step.Action.Type == types.ActionTypeConfigure {
			names = append(append(names, gitplugin.Name), hostPlugins(configuredStack().Roles["vcs-host"])...)
		}
		if name, ok := step.Action.Params["plugin_name"].(string); ok && step.Action.Type == types.ActionTypePlugin {
			names = append(names, name)
		}
	}
	return ensureSudoGitPlugins(ctx, names)
}

// ensureSudoGitPlugins installs or updates the named plugins to the releases
// that act as the user behind sudo. It does nothing without such a user, or in
// a dry run.
func ensureSudoGitPlugins(ctx context.Context, names []string) error {
	if viper.GetBool("dry-run") {
		return nil
	}
	for _, name := range names {
		version := gitplugin.SudoVersion(name)
		if version == "" {
			continue
		}
		plugins, err := bootstrap.NewPluginBootstrap(viper.GetBool("skip-plugin-download") || viper.GetBool("offline"))
		if err != nil {
			return fmt.Errorf("prepare the plugins for Git setup under sudo: %w", err)
		}
		if _, err := plugins.EnsurePluginVersionWithContext(ctx, name, version); err != nil {
			return fmt.Errorf("git setup under sudo: %w", err)
		}
	}
	return nil
}
