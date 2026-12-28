package commands

import (
	"context"
	"fmt"
	"sync"

	"github.com/spf13/viper"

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

// updatingChecker checks catalog provider sections for commands that go on to
// run the providers. A catalog that ships with a newer DevEx can use a field
// the installed plugin is too old to know, so a plugin that rejects a section
// is updated once and asked again before the section is reported.
type updatingChecker struct {
	*pluginschema.Checker
	update  func(ctx context.Context, plugin string) (bool, error)
	updated map[string]bool
}

func (c *updatingChecker) CheckProviderSection(ctx context.Context, file, app, field, provider string, section map[string]any) []pluginschema.Finding {
	findings := c.Checker.CheckProviderSection(ctx, file, app, field, provider, section)
	if len(findings) == 0 {
		return nil
	}
	plugin := findings[0].Plugin
	if _, tried := c.updated[plugin]; !tried {
		updated, err := c.update(ctx, plugin)
		if err != nil {
			log.Warn("Could not update plugin", "plugin", plugin, "error", err)
		}
		c.updated[plugin] = updated
		if updated {
			findings = c.Checker.CheckProviderSection(ctx, file, app, field, provider, section)
		}
	}
	if c.updated[plugin] && viper.GetBool("dry-run") {
		// The real run checks this section against the updated plugin.
		return nil
	}
	if !c.updated[plugin] {
		for i := range findings {
			findings[i].Message += fmt.Sprintf(" (if this entry is right, run 'devex plugin update %s')", plugin)
		}
	}
	return findings
}

// updatingPluginSchemaChecker is pluginSchemaChecker for install, update and
// upgrade.
func updatingPluginSchemaChecker(homeDir string, getPluginBootstrap pluginBootstrapProvider) config.PluginSchemaChecker {
	return &updatingChecker{
		Checker: pluginChecker(homeDir, getPluginBootstrap),
		updated: map[string]bool{},
		update: func(ctx context.Context, plugin string) (bool, error) {
			// These commands start the plugin runtime after this check, so
			// there is usually none to reuse yet.
			var plugins *bootstrap.PluginBootstrap
			if getPluginBootstrap != nil {
				plugins = getPluginBootstrap()
			}
			if plugins == nil {
				var err error
				plugins, err = bootstrap.NewPluginBootstrap(viper.GetBool("offline") || viper.GetBool("skip-plugin-download"))
				if err != nil {
					return false, err
				}
			}
			return plugins.UpdateOlderPlugin(ctx, plugin)
		},
	}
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
