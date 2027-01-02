package commands

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/winprereq"
)

var (
	setupHasTerminal    = hasInteractiveTerminal
	setupDetectPlatform = platform.DetectPlatform
	setupWindowsProbe   = winprereq.SystemProbe
)

func checkSetupTerminal(cmd *cobra.Command) error {
	if !viper.GetBool("dry-run") && setup.IsInteractiveMode() && !setupHasTerminal(cmd) {
		return fmt.Errorf("devex setup requires an interactive terminal; run it in a terminal or pass --non-interactive for automated setup")
	}
	return nil
}

func NewSetupCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Annotations: map[string]string{catalogAnnotation: catalogRequired},
		Use:         "setup",
		Short:       "Interactive guided setup for your development environment",
		Args:        cobra.NoArgs,
		Long: `The setup command provides an interactive, guided installation experience.

Choose from popular programming languages, databases, and applications to create
a customized development environment tailored to your needs.

The setup process includes:
  • Programming language selection (Node.js, Python, Go, Ruby, etc.)
  • Database installation (PostgreSQL, MySQL, MongoDB, etc.)
  • Optional AI coding agents and permission presets
  • Essential development tools and applications
  • Shell and theme customization
  • Automated plugin installation

On Confirmation, use Space or c on a conflict to choose a resolution.
Use the same keys to accept or decline Homebrew or a third-party repository.
Declining skips the applications that need it. Automated setup stops if a
required repository is missing unless you explicitly select it.
Starting installation saves changed choices with your stack and channels.
Automated setup stops on application conflicts and warns about shared files.

On macOS, the progress screen pauses during a Homebrew install so you can
answer an administrator password prompt. Press Ctrl+C to cancel.

Exit code 3 means applications are waiting for Docker on macOS or Windows,
or need another Windows terminal.
Use the printed commands in order to finish installing them.

Run 'devex setup' to begin the guided installation process.`,
		Example: `  # Start interactive setup
  devex setup

  # Run automated setup (non-interactive mode)
  DEVEX_NONINTERACTIVE=1 devex setup

  # Choose a shell for automated setup
  devex setup --non-interactive --shell=fish

  # Setup with verbose logging
  devex setup --verbose

  # Use a custom setup workflow
  devex setup --setup-config=~/documents/my-setup.yaml

  # Install the applications listed in a config file
  devex setup --non-interactive --config=./devex.yaml`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			dryRun := viper.GetBool("dry-run")
			// Refuse headless interactive setup before policy checks, config loads,
			// Windows prerequisites, or plugin setup can touch the system.
			if err := checkSetupTerminal(cmd); err != nil {
				return err
			}
			// A dry run previews the automated plan and never opens the wizard.
			interactive := setup.IsInteractiveMode() && !dryRun
			// Setup installs without a confirmed plan, so a policy that
			// requires approved plans refuses it before any change.
			if !dryRun {
				if err := refuseUnapprovedInstall(ctx, settings.HomeDir); err != nil {
					return err
				}
			}

			verbose := viper.GetBool("verbose")
			configPath := viper.GetString("setup-config")

			if verbose {
				log.Info("Starting DevEx setup in verbose mode")
			}

			// Detect current platform
			detectedPlatform := setupDetectPlatform()

			log.Info("Platform detected",
				"os", detectedPlatform.OS,
				"distribution", detectedPlatform.Distribution,
				"desktop", detectedPlatform.DesktopEnv,
			)

			// Load setup configuration (local or remote)
			var setupConfig *types.SetupConfig
			var err error
			if configPath != "" {
				log.Info("Loading setup configuration", "path", configPath)
				setupConfig, err = config.LoadSetupConfig(configPath)
				if err != nil {
					return fmt.Errorf("failed to load setup config: %w", err)
				}

				if verbose {
					log.Info("Loaded setup configuration",
						"name", setupConfig.Metadata.Name,
						"version", setupConfig.Metadata.Version,
						"steps", len(setupConfig.Steps),
					)
				}
			}

			// The explicit list reports its own skips through install.
			if interactive || !viper.IsSet("applications") {
				printPlatformWarnings(cmd, agentapi.SkippedPlatformWarnings(settings.GetAllApps()))
			}
			// Validate before choosing a path so no mode accepts an unknown name.
			if err := setup.ValidateDefaultExclusions(settings, detectedPlatform); err != nil {
				return err
			}
			if err := setup.ValidateAIAgentSelection(settings, detectedPlatform); err != nil {
				return err
			}
			// Every path but an interactive --setup-config flow follows the default
			// setup flow, so a broken user setup.yaml stops setup here.
			if setupConfig == nil || !interactive {
				if err := setup.ValidateSetupFlow(); err != nil {
					return err
				}
			}
			// Custom setup flows have no AI agents step, so reject selections
			// they would silently ignore before any change.
			if setupConfig != nil && setup.IsInteractiveMode() && len(viper.GetStringSlice("setup.ai_agents.apps")) > 0 {
				return fmt.Errorf("setup.ai_agents.apps/--ai-agents cannot be combined with a custom --setup-config flow; run 'devex install <agent>' and 'devex agent apply --init' instead")
			}
			if !interactive {
				if err := agentapi.RejectNullApplications(); err != nil {
					return err
				}
			}
			// Explicit application lists install through a path without the AI
			// agents step, so reject the combination before any change.
			if !interactive && viper.IsSet("applications") && len(viper.GetStringSlice("setup.ai_agents.apps")) > 0 {
				return fmt.Errorf("setup.ai_agents.apps/--ai-agents cannot be combined with an applications list; add the agents to applications and run 'devex agent apply --init --agents <ids>'")
			}

			prerequisites, err := winprereq.ParseSelection(viper.GetStringSlice("setup.windows.prerequisites"))
			if err != nil {
				return err
			}
			if detectedPlatform.OS == "windows" {
				out := cmd.OutOrStdout()
				preflight := setup.WindowsPreflight{
					Probe:       setupWindowsProbe(),
					Elevated:    sdk.NewPrivilegeResolver().Elevated,
					DryRun:      dryRun,
					Interactive: setup.IsInteractiveMode() && setupHasTerminal(cmd),
					Selected:    prerequisites,
					In:          cmd.InOrStdin(),
					Out:         out,
					CheckApp: func(ctx context.Context, name string) error {
						return checkWindowsPrerequisiteAppPolicy(ctx, settings, repo, name)
					},
					InstallApps: func(ctx context.Context, names []string) error {
						apps, selected, err := agentapi.SelectApplications(ctx, settings, windowsPrerequisitePlanRequest(names, repo))
						if err != nil {
							return err
						}
						return runPlainInstallObserved(ctx, out, apps, repo, selected, nil, nil, false)
					},
				}
				if err := preflight.Run(ctx); err != nil {
					return err
				}
			}

			// Check if running in non-interactive or dry-run mode
			if !interactive {
				log.Info("Running in non-interactive automated mode")
				if viper.IsSet("applications") {
					channel := strings.TrimSpace(viper.GetString("channel"))
					// A list that cannot be resolved fails here, before setup changes anything.
					settings.Verbose = verbose
					selection, err := agentapi.SelectApplicationsWithWarnings(ctx, settings, agentapi.PlanRequest{Channel: channel, Repo: repo, RefuseChannelSwitch: true})
					if err != nil {
						return err
					}
					hostApps, hostErr := setup.GitHostApps(repo, settings)
					if err := requireSetupPrerequisites(&selection, hostApps, repo, dryRun); err != nil {
						return err
					}
					if hostErr == nil {
						required := selection
						required.Apps = slices.Concat(selection.Apps, hostApps)
						defer reportDroppedApps(cmd.OutOrStdout(), repo, required)
					}
					return setup.RunAutomatedApplicationList(ctx, repo, settings, selection.Apps, func(ctx context.Context, hostApps []types.CrossPlatformApp) error {
						spanCtx, span := tracer.Start(ctx, "install_command")
						defer span.End()
						return executeSelection(spanCtx, span, cmd, selection, true, dryRun, repo, cmd.OutOrStdout(), nil, hostApps)
					})
				}
				return setup.RunAutomatedSetup(ctx, repo, settings)
			}

			// The default model initializes plugins at its plugin step and reuses them
			// for finalization. Custom flows need their bootstrap before constructing actions.
			log.Info("Starting interactive setup")
			var model tea.Model
			if setupConfig != nil {
				if err := setup.PreflightFlowGitPlugins(ctx, setupConfig); err != nil {
					return err
				}
				pluginBootstrap, err := bootstrap.NewPluginBootstrap(viper.GetBool("skip-plugin-download") || viper.GetBool("offline"))
				if err != nil {
					return fmt.Errorf("failed to initialize plugin bootstrap: %w", err)
				}
				if err := pluginBootstrap.Initialize(ctx); err != nil {
					log.Warn("Failed to initialize some plugins", "error", err)
				} else {
					installers.InitializeWithPluginBootstrap(pluginBootstrap)
				}
				// Use dynamic model with custom config
				model = setup.NewDynamicSetupModel(setupConfig, repo, settings, detectedPlatform, pluginBootstrap)
			} else {
				// Use default setup model (fallback to old behavior for now)
				model = setup.NewSetupModel(repo, settings, detectedPlatform)
			}

			if setupModel, ok := model.(interface{ SetContext(context.Context) }); ok {
				setupModel.SetContext(ctx)
			}
			if err := runSetupWizard(ctx, cmd, model); err != nil {
				return err
			}

			log.Info("Setup completed successfully")
			return nil
		},
	}

	cmd.Flags().BoolP("verbose", "v", false, "Enable verbose output")
	cmd.Flags().Bool("non-interactive", false, "Run in non-interactive mode (automated)")
	cmd.Flags().Bool("no-defaults", false, "Skip the default tools; install only what you select")
	cmd.Flags().StringSlice("skip-default", nil, "Skip a default tool by name (repeatable or comma-separated); config key: setup.skip_defaults")
	cmd.Flags().String("git-name", "", "Git name for automated setup, only when unset; config key: setup.git.name")
	cmd.Flags().String("git-email", "", "Git email for automated setup, only when unset; config key: setup.git.email")
	cmd.Flags().String("shell", "", "Shell for automated setup ("+strings.Join(setup.SupportedShells, ", ")+") from setup.shell. Defaults to the current shell or bash")
	cmd.Flags().StringSlice("ai-agents", nil, "Optional AI coding agents to install (repeatable or comma-separated); config key: setup.ai_agents.apps")
	cmd.Flags().String("ai-agents-preset", "", "Permission preset for selected AI coding agents (balanced or strict); config key: setup.ai_agents.preset")
	cmd.Flags().String("channel", "", "Install channel to use for applications (for example official, mise, brew); env: DEVEX_CHANNEL")
	cmd.Flags().String("setup-config", "", "Path or URL of a custom setup workflow file (YAML or JSON)")
	cmd.Flags().StringSlice("windows-prerequisites", nil, "On Windows, fix these prerequisites without asking: developer-mode, long-paths, powershell, windows-terminal or all; config key: setup.windows.prerequisites")

	_ = viper.BindPFlag("verbose", cmd.Flags().Lookup("verbose"))
	_ = viper.BindPFlag("non-interactive", cmd.Flags().Lookup("non-interactive"))
	_ = viper.BindPFlag("no-defaults", cmd.Flags().Lookup("no-defaults"))
	_ = viper.BindPFlag("setup.skip_defaults", cmd.Flags().Lookup("skip-default"))
	_ = viper.BindPFlag("setup.git.name", cmd.Flags().Lookup("git-name"))
	_ = viper.BindPFlag("setup.git.email", cmd.Flags().Lookup("git-email"))
	_ = viper.BindPFlag("setup.shell", cmd.Flags().Lookup("shell"))
	_ = viper.BindPFlag("setup.ai_agents.apps", cmd.Flags().Lookup("ai-agents"))
	_ = viper.BindPFlag("setup.ai_agents.preset", cmd.Flags().Lookup("ai-agents-preset"))
	_ = viper.BindPFlag("channel", cmd.Flags().Lookup("channel"))
	_ = viper.BindPFlag("setup-config", cmd.Flags().Lookup("setup-config"))
	_ = viper.BindPFlag("setup.windows.prerequisites", cmd.Flags().Lookup("windows-prerequisites"))

	return cmd
}

func windowsPrerequisitePlanRequest(names []string, repo types.Repository) agentapi.PlanRequest {
	return agentapi.PlanRequest{Names: names, Repo: repo, RefuseChannelSwitch: true}
}

func checkWindowsPrerequisiteAppPolicy(ctx context.Context, settings config.CrossPlatformSettings, repo types.Repository, name string) error {
	apps, selected, err := agentapi.SelectApplications(ctx, settings, windowsPrerequisitePlanRequest([]string{name}, repo))
	if err != nil {
		return err
	}
	_, err = agentapi.CheckOrgPolicy(ctx, agentapi.SelectionResult{Apps: apps, Settings: selected})
	return err
}

// runSetupWizard runs the interactive wizard and reports how it ended.
func runSetupWizard(ctx context.Context, cmd *cobra.Command, model tea.Model) error {
	// Signals cancel ctx. Bubble Tea's own handler would race with that, and
	// could end the wizard without an error or never finish shutting down.
	p := interaction.NewProgram(model, tea.WithContext(ctx), tea.WithoutSignalHandler(), tea.WithInput(cmd.InOrStdin()), tea.WithOutput(cmd.OutOrStdout()))
	finalModel, err := p.Run()
	// A custom workflow that failed or was interrupted may have changed files too.
	if workflow, ok := model.(interface{ RecordUndo() string }); ok {
		if report := workflow.RecordUndo(); report != "" {
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), report)
		}
	}
	if err != nil {
		return fmt.Errorf("setup failed: %w", err)
	}

	// The wizard's alternate screen is gone; repeat the completion
	// report on the normal terminal, where it stays readable.
	if m, ok := finalModel.(interface{ CompletionReport() string }); ok {
		if report := m.CompletionReport(); report != "" {
			_, _ = lipgloss.Fprintf(cmd.OutOrStdout(), "\n%s", report)
		}
	}

	// Check if setup was successful
	if m, ok := finalModel.(interface{ CompletionError() error }); ok {
		if err := m.CompletionError(); err != nil {
			return err
		}
	}
	return nil
}
