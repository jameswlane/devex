package bootstrap

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/spf13/viper"
)

// PreviewPlugins asks plugins to describe requests for a dry run. It uses the
// installed plugins. A dry run installs none, so a plugin that is missing or
// too old is fetched into DevEx's cache instead, when that is allowed.
type PreviewPlugins struct {
	installed *PluginBootstrap
	// cached holds the fetched plugins; nil means only installed ones are used.
	cached  *PluginBootstrap
	sources map[string]previewSource
}

type previewSource struct {
	plugins  *PluginBootstrap
	metadata sdk.PluginMetadata
	err      error
}

// NewPreviewPlugins returns the plugins a dry run describes requests with.
// Without fetch it only uses the installed ones.
func NewPreviewPlugins(fetch bool) (*PreviewPlugins, error) {
	installed, err := NewPluginBootstrap(true)
	if err != nil {
		return nil, err
	}
	previews := &PreviewPlugins{installed: installed, sources: map[string]previewSource{}}
	if fetch {
		previews.cached, err = newPluginBootstrap(true, func(homeDir string) string {
			return filepath.Join(sdk.PathsForHome(homeDir).Cache, "plugins", "preview")
		})
		if err != nil {
			return nil, err
		}
		// Its messages say that plugins are installed.
		previews.cached.downloader.SetLogger(sdk.NewDefaultLogger(true))
	}
	return previews, nil
}

// Prepare finds the plugins to describe requests with. needs maps each name to
// the oldest version that will do, or to "" for any.
func (p *PreviewPlugins) Prepare(ctx context.Context, needs map[string]string) {
	var missing []string
	installed := p.installed.InstalledPlugins(ctx)
	for name, minVersion := range needs {
		metadata, present := installed[name]
		if err := p.installed.checkOrgPolicy(name); err != nil {
			p.sources[name] = previewSource{err: err}
		} else if present && newEnough(metadata, minVersion) {
			p.sources[name] = previewSource{plugins: p.installed, metadata: metadata}
		} else {
			p.sources[name] = previewSource{err: fmt.Errorf("%w: %s", ErrPluginNotInstalled, name)}
			missing = append(missing, name)
		}
	}
	if p.cached == nil || len(missing) == 0 {
		return
	}
	if !viper.GetBool("offline") && !viper.GetBool("skip-plugin-download") {
		p.fetch(ctx, missing)
	}
	if err := p.cached.manager.DiscoverPluginsWithContext(ctx); err != nil {
		log.Debug("Could not read the plugins cached for previews", "error", err)
		return
	}
	cached := p.cached.InstalledPlugins(ctx)
	for _, name := range missing {
		if metadata, present := cached[name]; present && newEnough(metadata, needs[name]) {
			p.sources[name] = previewSource{plugins: p.cached, metadata: metadata}
		}
	}
}

// fetch brings the cached copies of names up to date, all at the same time.
func (p *PreviewPlugins) fetch(ctx context.Context, names []string) {
	var downloads sync.WaitGroup
	for _, name := range names {
		downloads.Go(func() {
			if err := p.cached.downloader.DownloadValidatedPluginWithContext(ctx, name); err != nil {
				log.Debug("Could not fetch a plugin to preview its work", "plugin", name, "error", err)
			}
		})
	}
	downloads.Wait()
}

func newEnough(plugin sdk.PluginMetadata, minVersion string) bool {
	required, err := semver.NewVersion(minVersion)
	return err != nil || pluginSatisfies(plugin, required)
}

// Metadata returns the plugin that Describe asks, once Prepare found it.
func (p *PreviewPlugins) Metadata(name string) (sdk.PluginMetadata, error) {
	source, known := p.sources[name]
	if !known {
		return sdk.PluginMetadata{}, fmt.Errorf("%w: %s", ErrPluginNotInstalled, name)
	}
	return source.metadata, source.err
}

// Describe asks a plugin that Prepare found what req would change here.
func (p *PreviewPlugins) Describe(ctx context.Context, name string, req sdk.Request) (sdk.Description, error) {
	if _, err := p.Metadata(name); err != nil {
		return sdk.Description{}, err
	}
	return p.sources[name].plugins.DescribePlugin(ctx, name, req)
}
