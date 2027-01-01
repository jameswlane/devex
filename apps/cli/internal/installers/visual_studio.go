package installers

import (
	"context"
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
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
