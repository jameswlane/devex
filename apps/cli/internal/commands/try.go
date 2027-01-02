package commands

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/tryrun"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

type localEngine struct{ *trybox.Engine }

func (e localEngine) Start(ctx context.Context, opts trybox.Options) (tryrun.Box, error) {
	return e.Engine.Start(ctx, opts)
}

var tryImage = trybox.ImageFor
var tryEngine = func(ctx context.Context) (tryrun.Engine, error) {
	e, err := trybox.FindEngine(ctx)
	if err != nil {
		return nil, err
	}
	return localEngine{e}, nil
}

func newTryCmd(home string) *cobra.Command {
	var allow []string
	var keep bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use: "try [apps...]", Short: "Try your setup in a throwaway Linux container",
		Long: `Try what automated setup would install on a fresh system, or name just
the applications to install. Requires local Docker or Podman on Linux.
DevEx reports what worked, what failed and what it couldn't try.
Exit code 3 means nothing failed but some steps couldn't be tried or checked.
Use --dry-run to see the image and files first, even without an engine.`,
		Example: `  devex try
  devex try ripgrep Ollama
  devex try --config ./devex.yaml
  devex try --dry-run`,
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeTry,
		RunE: func(cmd *cobra.Command, names []string) error {
			if err := tryPlatform(types.CatalogOS()); err != nil {
				cmd.SilenceErrors = true
				fmt.Fprintln(cmd.ErrOrStderr(), err)
				return err
			}
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			ctx, cancel := context.WithTimeoutCause(cmd.Context(), timeout, fmt.Errorf("the trial stopped after %s. Use --timeout to allow more time", timeout))
			defer cancel()
			cmd.SetContext(ctx)
			choice, err := tryImage(platform.DetectPlatform())
			if err != nil {
				return err
			}
			if err := loadCommandConfig(cmd); err != nil {
				return err
			}
			// The configuration can set both.
			if viper.GetBool("offline") && !dryRunRequested() {
				return errors.New("devex try needs the internet to install in the container. --offline only works with --dry-run")
			}
			engine, findErr := tryEngine(ctx)
			if findErr != nil && !dryRunRequested() {
				return findErr
			}
			if home == "" {
				home, err = devexHomeDir()
				if err != nil {
					return err
				}
			}
			plan, err := tryPlan(ctx, home, names, allow, choice.Image)
			if err != nil {
				return err
			}
			engineName := ""
			if engine != nil {
				engineName = engine.Name()
			}
			plan.Preview(cmd.OutOrStdout(), choice, engineName, dryRunRequested())
			if dryRunRequested() {
				return ctx.Err()
			}
			code, err := plan.Execute(ctx, tryrun.Run{Engine: engine, Choice: choice, Dir: filepath.Join(sdk.PathsForHome(home).State, "try"), Keep: keep, Out: cmd.OutOrStdout(), InstallCommand: realCommand(names, viper.GetString("config"))})
			if err != nil {
				return err
			}
			switch code {
			case 3:
				cmd.SilenceErrors = true
				return tui.ErrPendingInstalls
			case 1:
				cmd.SilenceErrors = true
				return errors.New("the trial installation failed")
			}
			return nil
		},
	}
	cmd.Flags().StringArrayVar(&allow, "allow-file", nil, "Also copy this one regular file if the plan uses it (repeatable)")
	cmd.Flags().BoolVar(&keep, "keep", false, "Keep the container and show how to open and remove it")
	cmd.Flags().DurationVar(&timeout, "timeout", time.Hour, "Stop the run after this long")
	cmd.AddCommand(&cobra.Command{Use: "run-plan <path> <run-id>", Hidden: true, Args: cobra.ExactArgs(2), RunE: tryInside})
	return cmd
}

func tryPlatform(goos string) error {
	system, machine := "Windows", "Windows"
	switch goos {
	case "linux":
		return nil
	case "darwin":
		system, machine = "macOS", "a Mac"
	case "windows":
	default:
		return errors.New("devex try requires Linux")
	}
	return fmt.Errorf("devex try can't run on %s. It uses a Linux container, which can't show how this configuration works on %s.\nNothing was installed or changed.\nTo see what would change on this computer: devex setup --dry-run", system, machine)
}

func tryPlan(ctx context.Context, home string, names, allow []string, image trybox.Image) (tryrun.Plan, error) {
	dirs := sdk.PathsForHome(home)
	if _, err := config.PreviewShippedConfig(dirs.Defaults()); err != nil {
		return tryrun.Plan{}, err
	}
	schemas := pluginschema.NewReadOnlyStore(home, &localPlugins{keepNothing: true})
	security.SetSchemaLoader(schemas)
	settings, err := config.LoadCrossPlatformSettingsContext(ctx, home)
	if err != nil {
		return tryrun.Plan{}, err
	}
	settings.HomeDir = home
	settings.Catalog = &catalog.Result{}
	if err := config.PreviewCatalog(ctx, settings); err != nil {
		return tryrun.Plan{}, err
	}
	bootstrap.SetConfiguredPluginSettings(settings.Plugins)
	settings.PluginSchemas = pluginschema.NewChecker(schemas)
	if err := config.RequirePluginConfig(ctx, settings.PluginSchemas, settings); err != nil {
		return tryrun.Plan{}, err
	}
	policy, err := security.LoadOrgPolicy(home)
	if err != nil {
		return tryrun.Plan{}, err
	}
	if err := policy.CheckApproval(ctx); err != nil {
		return tryrun.Plan{}, err
	}
	var selection agentapi.SelectionResult
	var local setup.LocalSetup
	if len(names) == 0 {
		selection, local, err = setup.FreshPlan(ctx, settings)
	} else {
		selection, err = agentapi.SelectApplicationsWithWarnings(ctx, settings, agentapi.PlanRequest{Names: names, FreshSystem: true, Channel: strings.TrimSpace(viper.GetString("channel"))})
	}
	if err != nil {
		return tryrun.Plan{}, err
	}
	return tryrun.Build(ctx, image, selection, local, schemas, allow)
}

func realCommand(names []string, path string) string {
	// The wizard of an interactive setup ignores the applications list.
	command := "devex setup --non-interactive"
	if len(names) > 0 {
		command = "devex install"
		for _, name := range names {
			command += " " + tui.InstallArg(name)
		}
	}
	if path != "" {
		command += " --config " + tui.InstallArg(path)
	}
	return command
}

func completeTry(_ *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	apps, _ := config.BundledApplications()
	var names []string
	for _, a := range apps {
		if strings.HasPrefix(strings.ToLower(a.Name), strings.ToLower(prefix)) && !slices.Contains(args, a.Name) {
			names = append(names, a.Name)
		}
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}
