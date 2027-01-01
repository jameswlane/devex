package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var inventoryVersion = "dev"

// NewInventoryCmd creates the inventory command.
func NewInventoryCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var (
		format          string
		includeHostname bool
		check           bool
		unmanaged       bool
	)
	cmd := &cobra.Command{
		Use:   "inventory",
		Short: "Export the software DevEx manages, with installed versions",
		Long: `Export the applications DevEx manages on this machine, as recorded by DevEx,
with the manager, packages and versions the native package manager reports
(dpkg for apt and deb, snap, flatpak), and reconcile the two.

DevEx records the version, manager and machine of each application when it
installs it. Drift lists applications DevEx tracks that are no longer
installed, whose installed version changed since DevEx installed them, whose
records come from another machine, or that have no recorded definition.
It also reports changed configuration, edited or missing copies and startup
lines, and configuration DevEx could not compare. With
--include-unmanaged, catalog applications installed natively but not tracked
by DevEx are listed and reported as unmanaged. The machine is identified by a
salted hash of /etc/machine-id; the hostname is included only with
--include-hostname. The JSON and YAML schema is ` + inventory.SchemaVersion + `.

Nothing is changed. Use --check in automation to exit nonzero on drift.`,
		Example: `  devex inventory --format json > inventory.json
  devex inventory --check
  devex inventory --include-unmanaged`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Annotations:  map[string]string{catalogAnnotation: catalogRequired},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if format != "table" && format != "json" && format != "yaml" {
				return fmt.Errorf("unsupported format %q; use table, json or yaml", format)
			}
			if repo == nil {
				return fmt.Errorf("the DevEx datastore is unavailable")
			}
			resolve := func(name string) (types.CrossPlatformApp, bool) {
				for _, app := range settings.GetAllApps() {
					if strings.EqualFold(app.Name, name) {
						return app, true
					}
				}
				return types.CrossPlatformApp{}, false
			}
			options := inventory.Options{DevexVersion: inventoryVersion, IncludeHostname: includeHostname, Resolve: resolve}
			if unmanaged {
				options.Catalog = settings.GetAllApps
			}
			result, err := inventory.Build(cmd.Context(), repo, options)
			if err != nil {
				return err
			}
			if err := addConfigDrift(cmd.Context(), repo, settings, &result); err != nil {
				err = fmt.Errorf("compare configuration: %w", err)
				if check {
					return err
				}
				fmt.Fprintf(cmd.ErrOrStderr(), "Warning: %v\n", err)
			}
			out := cmd.OutOrStdout()
			switch format {
			case "json":
				encoder := json.NewEncoder(out)
				encoder.SetIndent("", "  ")
				if err := encoder.Encode(result); err != nil {
					return err
				}
			case "yaml":
				data, err := yaml.Marshal(result)
				if err != nil {
					return err
				}
				if _, err := out.Write(data); err != nil {
					return err
				}
			default:
				if len(result.Items) == 0 {
					fmt.Fprintln(out, "DevEx does not manage any applications on this machine yet.")
				} else {
					w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
					fmt.Fprintln(w, "APPLICATION\tMANAGER\tVERSION\tSTATE\tMANAGED BY")
					for _, item := range result.Items {
						version := item.Version
						if version == "" {
							version = "-"
						}
						fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", item.Name, item.Manager, version, item.State, item.ManagedBy)
					}
					if err := w.Flush(); err != nil {
						return err
					}
				}
				for _, drift := range result.Drift {
					fmt.Fprintf(out, "Drift: %s %s: %s\n", drift.App, drift.Kind, drift.Detail)
				}
			}
			if check && len(result.Drift) > 0 {
				return fmt.Errorf("%d drift finding(s)", len(result.Drift))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")
	cmd.Flags().BoolVar(&includeHostname, "include-hostname", false, "Include the hostname in the export")
	cmd.Flags().BoolVar(&check, "check", false, "Exit nonzero when there is drift")
	cmd.Flags().BoolVar(&unmanaged, "include-unmanaged", false, "Also list catalog applications installed natively but not tracked by DevEx")
	return cmd
}

// addConfigDrift fails when the applications list can't be read, because
// without it every difference would be measured against the wrong definition.
func addConfigDrift(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, result *inventory.Inventory) error {
	_, merged, _, err := agentapi.ConfiguredApplications(ctx, settings)
	if err != nil {
		return err
	}
	apps := make([]types.AppConfig, len(result.Items))
	for i, item := range result.Items {
		apps[i].Name = item.Name
	}
	findings := agentapi.ConfigDrift(ctx, merged, repo, apps)
	for _, item := range result.Items {
		undefined := slices.ContainsFunc(result.Drift, func(d inventory.Drift) bool { return d.App == item.Name && d.Kind == "no_definition" })
		for _, d := range findings[item.Name] {
			if undefined && d.Kind == agentapi.ConfigUnknown {
				continue // the missing definition is why it can't be compared
			}
			result.Drift = append(result.Drift, inventory.Drift{App: item.Name, Kind: d.Kind, Detail: d.Detail})
		}
	}
	return nil
}
