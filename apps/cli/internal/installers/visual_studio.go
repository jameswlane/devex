package installers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// CheckVisualStudio prevents an older plugin from accepting the package ID
// while silently ignoring the workloads. A preview must use the installed
// schema without installing or upgrading a plugin.
func CheckVisualStudio(ctx context.Context, source any, req sdk.Request, preview bool) error {
	schemas, ok := source.(pluginSchemaSource)
	if !ok {
		return errors.New("package-manager-winget does not understand visual_studio; run 'devex plugin update package-manager-winget'")
	}
	if preview || viper.GetBool("dry-run") {
		source = struct{ pluginSchemaSource }{schemas}
		req.Options.DryRun = true
	}
	_, _, failed, err := ValidateProviderRequest(ctx, source, wingetPluginName, req)
	if err != nil {
		return err
	}
	if result, ok := failed[0]; ok {
		return errors.New(result.Error)
	}
	return nil
}

// WingetDescriber describes one request against the same copy whose schema was checked.
type WingetDescriber interface {
	pluginSchemaSource
	DescribePlugin(context.Context, string, sdk.Request) (sdk.Description, error)
}

func DescribeVisualStudio(ctx context.Context, plugins WingetDescriber, req sdk.Request) (sdk.Description, error) {
	if err := CheckVisualStudio(ctx, plugins, req, true); err != nil {
		return sdk.Description{}, err
	}
	req.Options.Offline = req.Options.Offline || viper.GetBool("offline")
	return plugins.DescribePlugin(ctx, wingetPluginName, req)
}

// Terminal previews may have only a local manager, before bootstrap is initialized.
type terminalPlugins struct {
	localPluginDescriber
	store *pluginschema.Store
}

func (p terminalPlugins) Schemas() *pluginschema.Store { return p.store }
func (p terminalPlugins) RunInstalledPlugin(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return p.Run(ctx, name, req, opts)
}

func CheckTerminalVisualStudio(ctx context.Context, manager *sdk.ExecutableManager, req sdk.Request, preview bool) error {
	if pluginBootstrap != nil && pluginBootstrap.GetManager() == manager {
		return CheckVisualStudio(ctx, pluginBootstrap, req, preview)
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	p := terminalPlugins{localPluginDescriber: localPluginDescriber{manager}}
	p.store = pluginschema.NewStore(home, &p)
	return CheckVisualStudio(ctx, &p, req, true)
}

var (
	ErrInstallCancelled    = errors.New("installer cancelled")
	ErrAdministratorRights = errors.New("administrator rights needed")
	pendingRestarts        sync.Map
)

// Keep the provider's message and error chain, including native exit codes.
type studioError struct {
	error
	reason error
}

func (e studioError) Unwrap() error        { return e.error }
func (e studioError) Is(target error) bool { return target == e.reason }

type studioResult struct {
	Restart bool   `json:"restart_required"`
	Reason  string `json:"reason"`
}

func readStudioResult(result sdk.Result) studioResult {
	var data studioResult
	if json.Unmarshal(result.Data, &data) != nil {
		return studioResult{}
	}
	return data
}

// StudioChange interprets the winget result only for a visual_studio item.
func StudioChange(resp sdk.Response, name string, err error) (bool, error) {
	result, found := resp.ResultFor(name)
	data := readStudioResult(result)
	if err == nil && result.Status == sdk.StatusFailed {
		err = errors.New(result.Error)
	}
	if err == nil {
		return data.Restart, nil
	}
	if found && result.Status != sdk.StatusFailed {
		return data.Restart, err // another item of the request failed
	}
	if errors.Is(err, ErrInstallCancelled) || errors.Is(err, ErrAdministratorRights) {
		return false, err
	}
	var auth *sdk.AuthorizationError
	switch {
	case data.Reason == "cancelled":
		return false, studioError{err, ErrInstallCancelled}
	case data.Reason == "administrator_rights", errors.As(err, &auth):
		return false, studioError{err, ErrAdministratorRights}
	}
	return false, err
}

// notesRestarts names the plugins whose results can ask for a restart of
// Windows, besides winget for Visual Studio.
func notesRestarts(plugin string) bool {
	return plugin == providers.PluginPrefix+types.InstallMethodVendor || plugin == providers.PluginPrefix+types.InstallMethodWindowsFeature
}

// AsksForRestart reports whether a change by this provider finishes only after
// Windows restarts.
func AsksForRestart(provider string, resp sdk.Response) bool {
	return notesRestarts(providers.PluginPrefix+provider) && slices.ContainsFunc(resp.Results, func(result sdk.Result) bool {
		return result.Status != sdk.StatusFailed && readStudioResult(result).Restart
	})
}

// noteChanges keeps what the results of a change say about a restart.
func noteChanges(plugin string, req sdk.Request, resp sdk.Response, err error) error {
	if notesRestarts(plugin) && !req.Options.DryRun && (req.Command == sdk.CommandInstall || req.Command == sdk.CommandEnsureInstalled || req.Command == sdk.CommandUpgrade) {
		for _, result := range resp.Results {
			key := checksumKey(wingetPluginName, result.Item)
			if result.Status != sdk.StatusFailed && readStudioResult(result).Restart {
				pendingRestarts.Store(key, true)
			} else {
				pendingRestarts.Delete(key)
			}
		}
		return err
	}
	return noteStudioChanges(plugin, req, resp, err)
}

func noteStudioChanges(plugin string, req sdk.Request, resp sdk.Response, err error) error {
	if plugin != wingetPluginName || req.Options.DryRun || (req.Command != sdk.CommandInstall && req.Command != sdk.CommandEnsureInstalled && req.Command != sdk.CommandUninstall) {
		return err
	}
	for _, raw := range req.Items {
		var item struct {
			ID     string         `json:"id"`
			Studio map[string]any `json:"visual_studio"`
		}
		if json.Unmarshal(raw, &item) != nil || item.Studio == nil {
			continue
		}
		restart, changeErr := StudioChange(resp, item.ID, err)
		err = changeErr
		if req.Command != sdk.CommandUninstall {
			key := checksumKey(plugin, item.ID)
			if restart {
				pendingRestarts.Store(key, true)
			} else {
				pendingRestarts.Delete(key)
			}
		}
	}
	return err
}

// NoteStudioCheck uses the app name because checks send a package ID on the wire.
func NoteStudioCheck(name string, resp sdk.Response) {
	key := checksumKey(wingetPluginName, name)
	pendingRestarts.Delete(key)
	for _, result := range resp.Results {
		if result.Status == sdk.StatusInstalled && readStudioResult(result).Restart {
			pendingRestarts.Store(key, true)
		}
	}
}

// TakeRestartRequired consumes the result once, after registration.
func TakeRestartRequired(name string) bool {
	_, ok := pendingRestarts.LoadAndDelete(checksumKey(wingetPluginName, name))
	return ok
}
