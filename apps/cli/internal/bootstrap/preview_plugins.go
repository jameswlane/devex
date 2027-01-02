package bootstrap

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/Masterminds/semver/v3"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/security"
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
	err      error // why the plugin can't be asked at all
}

// NewPreviewPlugins returns the plugins a dry run describes requests with.
// Without fetch it only uses the installed ones.
func NewPreviewPlugins(fetch bool) (*PreviewPlugins, error) {
	return newPreviewPlugins(sdk.NewPrivilegeResolver(), fetch)
}

func newPreviewPlugins(resolver sdk.PrivilegeResolver, fetch bool) (*PreviewPlugins, error) {
	installed, err := newPluginBootstrap(resolver, true, func(homeDir string) string { return sdk.PathsForHome(homeDir).Plugins() })
	if err != nil {
		return nil, err
	}
	previews := &PreviewPlugins{installed: installed, sources: map[string]previewSource{}}
	if fetch {
		previews.cached, err = newPluginBootstrap(resolver, true, func(homeDir string) string {
			return sdk.PathsForHome(homeDir).PluginPreviews()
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
// the oldest version that each request accepts, or "" for any. When no copy
// satisfies them all, the installed one still serves the requests it can.
func (p *PreviewPlugins) Prepare(ctx context.Context, needs map[string][]string) {
	var missing []string
	installed := p.installed.InstalledPlugins(ctx)
	for name, minVersions := range needs {
		if err := p.installed.checkOrgPolicy(name); err != nil {
			p.sources[name] = previewSource{err: err}
			continue
		}
		metadata, present := installed[name]
		present = present && metadata.APIVersion >= sdk.APIVersion
		if present {
			p.sources[name] = previewSource{plugins: p.installed, metadata: metadata}
		} else {
			p.sources[name] = previewSource{err: fmt.Errorf("%w: %s", ErrPluginNotInstalled, name)}
		}
		if !present || !newEnough(metadata, minVersions...) {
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
		metadata, present := cached[name]
		if present && metadata.APIVersion == sdk.APIVersion && (p.sources[name].err != nil || newEnough(metadata, needs[name]...)) {
			p.sources[name] = previewSource{plugins: p.cached, metadata: metadata}
		}
	}
}

// fetch brings the cached copies of names up to date, all at the same time.
func (p *PreviewPlugins) fetch(ctx context.Context, names []string) {
	// Behind sudo a new folder is root's until it is handed to the invoking user,
	// and a download that finds it in between refuses it.
	if err := p.cached.downloader.PrepareInstallDirectory(); err != nil {
		log.Debug("Could not create the folder for plugins to preview", "error", err)
		return
	}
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

// newEnough reports whether plugin satisfies every one of minVersions.
func newEnough(plugin sdk.PluginMetadata, minVersions ...string) bool {
	return !slices.ContainsFunc(minVersions, func(minVersion string) bool {
		required, err := semver.NewVersion(minVersion)
		return err == nil && !pluginSatisfies(plugin, required)
	})
}

// HasInstalled reports whether the preview uses an installed plugin whose
// schema is also available to organization policy outside the preview cache.
func (p *PreviewPlugins) HasInstalled(name string) bool {
	return p != nil && p.sources[name].plugins == p.installed
}

// Metadata returns the plugin that Describe asks, once Prepare found it. It
// fails when that plugin is older than minVersion.
func (p *PreviewPlugins) Metadata(name, minVersion string) (sdk.PluginMetadata, error) {
	source, known := p.sources[name]
	if !known {
		return sdk.PluginMetadata{}, fmt.Errorf("%w: %s", ErrPluginNotInstalled, name)
	}
	if source.err == nil && !newEnough(source.metadata, minVersion) {
		return sdk.PluginMetadata{}, fmt.Errorf("%w: %s %s or newer", ErrPluginNotInstalled, name, minVersion)
	}
	return source.metadata, source.err
}

// Source returns the exact installed or cached plugin source selected for a preview.
func (p *PreviewPlugins) Source(name string) *PluginBootstrap { return p.sources[name].plugins }

// CheckPartial checks an incomplete preview against the invoking user's policy.
func (p *PreviewPlugins) CheckPartial(description sdk.Description) error {
	policy, err := security.LoadOrgPolicyCached(p.installed.homeDir)
	if err != nil {
		return err
	}
	return policy.CheckDescription(description)
}

// Describe asks a plugin that Prepare found what req would change here.
func (p *PreviewPlugins) Describe(ctx context.Context, name string, req sdk.Request) (sdk.Description, error) {
	if _, err := p.Metadata(name, ""); err != nil {
		return sdk.Description{}, err
	}
	return p.sources[name].plugins.DescribePlugin(ctx, name, req)
}

// DryRun asks the same installed or cached copy that described the request
// to validate it, without allowing a preview to install or update a plugin.
func (p *PreviewPlugins) DryRun(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	if _, err := p.Metadata(name, ""); err != nil {
		return sdk.Response{}, err
	}
	req.Options.DryRun = true
	return p.sources[name].plugins.RunInstalledPlugin(ctx, name, req, opts)
}
