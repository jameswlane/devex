package commands

import (
	"context"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// localPlugins reads the config schemas of plugins that are already
// installed. It prefers a running plugin system and otherwise starts a
// read-only one, which downloads nothing and creates no plugin state, so a
// command can check plugin-owned configuration before it starts the plugin
// runtime. Nothing is started until the first section needs checking.
type localPlugins struct {
	provider pluginBootstrapProvider
	once     sync.Once
	source   pluginschema.PluginSource
	// keepNothing also stops the schema cache from being written.
	keepNothing bool
}

func (l *localPlugins) resolve() pluginschema.PluginSource {
	l.once.Do(func() {
		if l.provider != nil {
			if running := l.provider(); running != nil {
				l.source = running
				return
			}
		}
		readOnly, err := bootstrap.NewPluginBootstrap(true)
		if err != nil {
			log.Debug("Plugin schemas unavailable", "error", err)
			return
		}
		if l.keepNothing {
			readOnly.KeepNoSchemas()
		}
		l.source = readOnly
	})
	return l.source
}

func (l *localPlugins) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	source := l.resolve()
	if source == nil {
		return nil
	}
	return source.InstalledPlugins(ctx)
}

func (l *localPlugins) RunInstalledPlugin(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	source := l.resolve()
	if source == nil {
		return sdk.Response{}, pluginschema.ErrUnavailable
	}
	return source.RunInstalledPlugin(ctx, name, req, opts)
}

func (l *localPlugins) DescribePluginWithOptions(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Description, error) {
	describer, ok := l.resolve().(pluginschema.PluginDescriber)
	if !ok {
		return sdk.Description{}, pluginschema.ErrUnavailable
	}
	return describer.DescribePluginWithOptions(ctx, name, req, opts)
}

// pluginChecker returns the checker that validates and redacts the
// configuration sections plugins own. A section whose plugin cannot be asked
// is reported as unvalidated rather than skipped, because a section the CLI
// cannot check is not a section it may drop.
func pluginChecker(homeDir string, getPluginBootstrap pluginBootstrapProvider) *pluginschema.Checker {
	return pluginschema.NewChecker(pluginschema.NewStore(homeDir, &localPlugins{provider: getPluginBootstrap}))
}

// pluginSchemaChecker adapts pluginChecker to the validator's interface.
func pluginSchemaChecker(homeDir string, getPluginBootstrap pluginBootstrapProvider) config.PluginSchemaChecker {
	return pluginChecker(homeDir, getPluginBootstrap)
}

// redactedPluginSettings returns the `plugins:` section for display, with
// every value a plugin marked x-devex-secret replaced. A block whose schema
// cannot be read is redacted whole, because the CLI cannot tell which of its
// values are secret.
func redactedPluginSettings(ctx context.Context, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) map[string]any {
	if len(settings.Plugins) == 0 {
		return nil
	}
	checker := pluginChecker(settings.HomeDir, getPluginBootstrap)
	shown := make(map[string]any, len(settings.Plugins))
	for plugin, block := range settings.Plugins {
		shown[plugin] = checker.SecretsOf(ctx, plugin, block)
	}
	return shown
}
