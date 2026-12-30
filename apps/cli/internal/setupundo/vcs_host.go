package setupundo

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

// Only an installed first-party host plugin can undo its own changes.
func restoreHost(ctx context.Context, u *vcshost.Undo) error {
	if u == nil || !u.Valid() {
		return errors.New("invalid vcs-host undo record")
	}
	plugins, err := bootstrap.NewPluginBootstrap(true)
	if err != nil {
		return err
	}
	plugin := "tool-" + string(u.Service)
	if version := gitplugin.SudoVersion(plugin); version != "" {
		if _, err := plugins.EnsurePluginVersionWithContext(ctx, plugin, version); err != nil {
			return gitplugin.Unavailable(plugin, err, version)
		}
	}
	req := sdk.NewRequest("undo")
	req.Options.Unattended = true
	item, _ := sdk.MarshalItem(vcshost.Item{ID: "undo", Undo: u})
	req.Items = []json.RawMessage{item}
	resp, err := plugins.RunInstalledPlugin(ctx, plugin, req, sdk.PluginRunOptions{IO: sdk.OperationIO{Stdout: io.Discard, Stderr: io.Discard}})
	if err != nil {
		return err
	}
	if err := resp.Err(); err != nil {
		return err
	}
	if len(resp.Results) != 1 || resp.Results[0].Status != sdk.StatusInstalled {
		return errors.New("vcs-host undo did not complete")
	}
	return nil
}
