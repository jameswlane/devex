package commands

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/google/uuid"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/tryrun"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

func tryInside(cmd *cobra.Command, args []string) error {
	if args[0] != tryrun.Input || !tryContainer() || cmd.Flags().Changed("dry-run") || dryRunRequested() {
		return errors.New("this command runs only inside a devex try container")
	}
	data, err := os.ReadFile(tryrun.Input)
	if err != nil {
		return err
	}
	var spec tryrun.Spec
	if json.Unmarshal(data, &spec) != nil || uuid.Validate(spec.RunID) != nil || spec.RunID != args[1] {
		return errors.New("invalid devex try plan or run ID")
	}
	ctx := cmd.Context()
	viper.Set("non-interactive", true)
	viper.Set("install-concurrency", 1)
	bootstrap.SetConfiguredPluginSettings(spec.Plugins)
	if spec.Setup.Shell != "" {
		ctx = shellrc.WithShell(ctx, spec.Setup.Shell)
	}
	apps, omitted := spec.Ready()
	settings := config.CrossPlatformSettings{HomeDir: trybox.Home, ApplicationOverrides: apps, Plugins: spec.Plugins, ResolvedSecurity: spec.Security}
	journal := tryrun.Journal{Spec: spec, Write: tryrun.Append, Check: tryInstalled}
	if err := journal.Begin(ctx, apps, omitted); err != nil {
		return err
	}
	db, err := datastore.NewSQLiteContext(ctx, ":memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	plugins, err := bootstrap.NewPluginBootstrap(false)
	if err != nil {
		return err
	}
	plugins.SetPluginSettings(spec.Plugins)
	if err := plugins.InitializeOnDemand(ctx); err != nil {
		return err
	}
	byName := map[string]types.CrossPlatformApp{}
	for _, app := range apps {
		byName[app.Name] = app
	}
	observe := func(name, status string, cause error) { journal.Observe(ctx, byName[name], status, cause) }
	installErr := runPlainInstallObserved(ctx, tryrun.Announce(cmd.OutOrStdout()), apps, repository.NewRepository(db), settings, func() *bootstrap.PluginBootstrap { return plugins }, observe, false)
	// Unavailable terminals leave the corresponding host steps untried.
	if errors.Is(installErr, tui.ErrPendingInstalls) {
		installErr = nil
	}
	setupErr := journal.Configure(ctx, plugins, settings)
	return errors.Join(installErr, setupErr, journal.Finish(ctx, apps))
}

func tryInstalled(ctx context.Context, a types.CrossPlatformApp) bool {
	if installed, known := installers.InstalledOnHost(ctx, a); known {
		return installed
	}
	if providers.Policy(a.SelectedOption().Provider).ProbeTracked {
		ok, err := nativeApplicationInstalled(ctx, a)
		return err == nil && ok
	}
	return tui.InstalledApps(ctx, []types.CrossPlatformApp{a})[a.Name]
}
