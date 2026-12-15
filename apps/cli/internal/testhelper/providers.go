package testhelper

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// PackagesDir returns the repository's packages directory, found by walking
// up from the working directory of the running spec.
func PackagesDir() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		candidate := filepath.Join(dir, "packages")
		if _, err := os.Stat(filepath.Join(candidate, "plugin-sdk")); err == nil {
			return candidate, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no packages directory above the working directory")
		}
		dir = parent
	}
}

// FirstPartyProviders returns the providers the repository's own plugin
// manifests (packages/*/metadata.yaml) declare.
func FirstPartyProviders() ([]providers.Provider, error) {
	dir, err := PackagesDir()
	if err != nil {
		return nil, err
	}
	manifests, err := providers.ReadMetadataDir(dir)
	if err != nil {
		return nil, err
	}
	built := providers.Build(manifests, nil)
	names := make([]string, 0, len(built))
	for name := range built {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]providers.Provider, 0, len(names))
	for _, name := range names {
		out = append(out, built[name])
	}
	return out, nil
}

// PinFirstPartyProviders makes provider lookups answer from the repository's
// plugin manifests, plus extra, until the returned function restores them.
// Specs use it so they neither read a registry cache nor fetch one.
func PinFirstPartyProviders(extra ...providers.Provider) func() {
	pinned, err := FirstPartyProviders()
	if err != nil {
		panic(err)
	}
	return providers.PinForTesting(append(pinned, extra...)...)
}

// SeedProviderIndex writes the registry index cache a devex process with the
// environment env (HOME and the other ProfileEnv entries) reads providers
// from, holding the repository's plugin manifests, as if the registry had
// been fetched before. It returns the cache file's path.
func SeedProviderIndex(env []string) (string, error) {
	dir, err := PackagesDir()
	if err != nil {
		return "", err
	}
	manifests, err := providers.ReadMetadataDir(dir)
	if err != nil {
		return "", err
	}
	values := map[string]string{}
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			values[key] = value
		}
	}
	paths := sdk.ResolvePathsFor(runtime.GOOS, values["HOME"], func(key string) string { return values[key] })
	path := filepath.Join(paths.Cache, "plugins", "registry.json")
	data, err := json.Marshal(sdk.PluginRegistry{LastUpdated: time.Now(), Plugins: manifests})
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, data, 0o600)
}

// FirstPartyBatchManifests models batch, artifact and installed-query
// declarations for the pinned providers. Suites pin them with
// installers.SetProviderPluginInfoForTesting.
func FirstPartyBatchManifests() map[string]sdk.PluginInfo {
	batch := []string{sdk.CapabilityBatchInstall}
	item := []string{"item", "settings"}
	infos := map[string]sdk.PluginInfo{
		"apt": {Schemas: item, Capabilities: batch, Commands: []sdk.PluginCommand{
			{Name: sdk.CommandInstall}, {Name: sdk.CommandAddRepository},
		}},
		"mise":     {Schemas: item, Capabilities: batch},
		"brew":     {Schemas: item, Capabilities: batch},
		"npm":      {Schemas: item, Capabilities: batch},
		"pnpm":     {Schemas: item, Capabilities: batch},
		"flatpak":  {Capabilities: batch},
		"curlpipe": {Schemas: item, Capabilities: []string{sdk.CapabilityDownloadsArtifacts, sdk.CapabilityRequiresInstalledBinary}},
		"deb":      {Schemas: item},
		"appimage": {Schemas: item, Capabilities: []string{sdk.CapabilityDownloadsArtifacts}},
	}
	// All first-party package managers advertise a per-item query.
	for _, name := range providers.Names() {
		info := infos[name]
		info.Commands = append(info.Commands, sdk.PluginCommand{Name: sdk.CommandIsInstalled})
		infos[name] = info
	}
	return infos
}
