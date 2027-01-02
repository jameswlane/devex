// Package providers knows the install and setup providers plugins declare. A provider
// (apt, mise, ...) exists only because a plugin manifest lists it under
// `provides`; the CLI keeps no list of its own. Manifests come from the
// cached registry index and from installed plugins, so adding a provider
// plugin to the registry makes it usable in catalog entries with no CLI
// change.
package providers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// OS families a provider can support, as catalog platform keys use them.
const (
	Linux   = "linux"
	MacOS   = "macos"
	Windows = "windows"
)

// PackageManagerType is the plugin type whose provides are install providers.
const PackageManagerType = "package-manager"

// PluginPrefix starts the name of every installation provider plugin: the CLI dispatches
// provider apt to plugin package-manager-apt.
const PluginPrefix = PackageManagerType + "-"

// Provider is one provider and what its plugin's manifest declares.
type Provider struct {
	// Catalog comes from the installed executable when it declares one
	// (an explicit empty policy included), else from the registry, so an
	// installed release older than the declaration plans like a fresh one.
	// CatalogKnown is false only when neither source declares a policy.
	Catalog      sdk.CatalogPolicy
	CatalogKnown bool
	// ItemSchema reports whether the plugin takes raw catalog items: the
	// installed one when there is one, else the registry's.
	ItemSchema bool
	// Name is the value catalog entries use in `provider:`.
	Name string
	// Plugin is the plugin whose manifest provides it.
	Plugin string
	// InstalledOnly marks a local plugin with no matching registry entry.
	InstalledOnly bool
	// Platforms are the OS families (linux, macos, windows) it supports.
	Platforms []string
	// Distributions limits Linux support to these IDs. Empty means any distro.
	Distributions []string
	// Conflicts names plugins that cannot be selected together.
	Conflicts []string
	// Priority orders plugin downloads, lowest first.
	Priority int
	// Roles are the stack roles (system-packages, runtimes, ...) it fills.
	Roles []string
	// Requires are the catalog apps that install the provider's own tool.
	Requires []string
	// OperandRules convert a package operand into a catalog item without
	// running the plugin (#1036).
	OperandRules []sdk.OperandRule
	// Detect names the executables that show the provider's tool is
	// installed (#1034). Empty means Name: see Executables.
	Detect []string
}

// Executables returns the executables that show the provider's tool is
// installed: any one on PATH is enough. Without a detect list in the
// manifest, the provider's name is the executable.
func (p Provider) Executables() []string {
	if len(p.Detect) > 0 {
		return p.Detect
	}
	return []string{p.Name}
}

// Supports reports whether the provider supports an OS family.
func (p Provider) Supports(osFamily string) bool {
	return slices.Contains(p.Platforms, osFamily)
}

// IndexLoader returns plugin manifests: the cached registry index, fetched
// first when nothing is cached and the CLI may use the network. A fetch stops
// when ctx ends.
type IndexLoader func(ctx context.Context) (map[string]sdk.PluginMetadata, error)

// InstalledLoader returns the manifests of plugins installed on this machine.
type InstalledLoader func() (map[string]sdk.PluginMetadata, error)

var state struct {
	mu              sync.RWMutex
	loader          IndexLoader
	installedLoader InstalledLoader
	loaded          bool
	installedLoaded bool
	index           map[string]sdk.PluginMetadata
	installed       map[string]sdk.PluginMetadata
	catalog         map[string]Provider
	pinned          map[string]Provider
	ctx             context.Context
	// fetching is closed when the registry fetch in flight ends. Other
	// callers wait on it without holding mu, so each stops at its own
	// context's end.
	fetching chan struct{}
	// generation changes whenever the index or its loader is replaced, so a
	// fetch that started before does not overwrite the newer state.
	generation uint64
	// unchecked makes provider names unverifiable: see SkipChecks.
	unchecked bool
	// skipInstalled counts the open SkipInstalled scopes. While there is one,
	// loadInstalled doesn't run installed plugins.
	skipInstalled int
}

// Lookups outside UseContext fetch with the loader's own timeout only.
func init() {
	state.ctx = context.Background()
}

// SetIndexLoader sets how the registry index is read. The plugin bootstrap
// sets it; the index is read once, by Load or else on the first lookup.
func SetIndexLoader(loader IndexLoader) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.loader = loader
	state.loaded = false
	state.catalog = nil
	state.generation++
}

// SetInstalledLoader sets how locally installed plugin manifests are read
// before PluginBootstrap.Initialize runs (for example during startup
// configuration loading and `devex config validate`).
func SetInstalledLoader(loader InstalledLoader) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.installedLoader = loader
	state.installed = nil
	state.installedLoaded = false
	state.catalog = nil
}

// SetIndex replaces the registry index, for example after the plugin
// bootstrap fetched a newer one.
func SetIndex(index map[string]sdk.PluginMetadata) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.index = index
	state.loaded = true
	state.catalog = nil
	state.generation++
}

// Refresh sets the index loader and the installed manifests together, so no
// lookup builds providers from one without the other. Passing a nil installed
// map clears the cached installed manifests so the installed loader runs again
// on the next lookup.
func Refresh(loader IndexLoader, installed map[string]sdk.PluginMetadata) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.loader = loader
	state.loaded = false
	state.installed = installed
	state.installedLoaded = installed != nil
	state.catalog = nil
	state.generation++
}

// SetInstalled records the manifests of the plugins installed on this
// machine. An installed plugin's manifest wins over its registry entry.
func SetInstalled(installed map[string]sdk.PluginMetadata) {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.installed = installed
	state.installedLoaded = true
	state.catalog = nil
}

// PinForTesting replaces every provider with providers until the returned
// function restores the previous state.
func PinForTesting(providers ...Provider) func() {
	state.mu.Lock()
	defer state.mu.Unlock()
	previous := state.pinned
	pinned := make(map[string]Provider, len(providers))
	for _, p := range providers {
		pinned[normalize(p.Name)] = p
	}
	state.pinned = pinned
	return func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.pinned = previous
	}
}

// UnpinForTesting makes lookups read plugin manifests again, undoing any
// PinForTesting, until the returned function restores the pinned providers.
func UnpinForTesting() func() {
	state.mu.Lock()
	defer state.mu.Unlock()
	previous := state.pinned
	state.pinned = nil
	return func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.pinned = previous
	}
}

func current() map[string]Provider {
	state.mu.RLock()
	if state.pinned != nil {
		defer state.mu.RUnlock()
		return state.pinned
	}
	if state.catalog != nil {
		defer state.mu.RUnlock()
		return state.catalog
	}
	ctx := state.ctx
	state.mu.RUnlock()

	// When the caller's context ends first, answer from what is known
	// without caching it: the next lookup reads the index again.
	fetchErr := fetchIndex(ctx)

	state.mu.Lock()
	defer state.mu.Unlock()
	if state.pinned != nil {
		return state.pinned
	}
	if state.catalog != nil {
		return state.catalog
	}
	// A loader set after the fetch leaves the index unread: answer without
	// caching, as for a stopped fetch.
	if fetchErr != nil || (!state.loaded && state.loader != nil) {
		return Build(state.index, state.installed)
	}
	state.loaded = true
	state.catalog = Build(state.index, state.installed)
	return state.catalog
}

// fetchIndex reads the registry index within ctx unless it is already read.
// Only one fetch runs at a time; other callers wait for it without holding
// the lock and stop waiting when their own ctx ends. A fetch whose ctx ended
// is not cached, so a waiter then starts its own. Any other failure caches an
// empty index; lookups then report each provider as unknown by name.
func fetchIndex(ctx context.Context) error {
	for {
		state.mu.Lock()
		// Check ctx under the lock that publishes a fetch, so a result is
		// accepted only while ctx is live.
		if err := ctx.Err(); err != nil {
			state.mu.Unlock()
			return err
		}
		if state.pinned != nil || state.loaded || state.loader == nil {
			state.mu.Unlock()
			return nil
		}
		if inFlight := state.fetching; inFlight != nil {
			state.mu.Unlock()
			select {
			case <-inFlight:
				// Recheck ctx and the state before accepting the result.
				continue
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		done := make(chan struct{})
		state.fetching = done
		loader, generation := state.loader, state.generation
		state.mu.Unlock()

		if err := runFetch(ctx, loader, generation, done); err != nil {
			return err
		}
		// A loader or index set during the fetch superseded it: look again,
		// and fetch within ctx if the index is still unread.
	}
}

// runFetch runs one registry fetch and releases its waiters however the
// loader returns. It returns ctx's error, as seen when the result is
// published, so a fetch it does not cache never reports success.
func runFetch(ctx context.Context, loader IndexLoader, generation uint64, done chan struct{}) (err error) {
	var index map[string]sdk.PluginMetadata
	defer func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.fetching = nil
		close(done)
		err = ctx.Err()
		if err == nil && generation == state.generation {
			state.index = index
			state.loaded = true
			state.catalog = nil
		}
	}()
	index, _ = loader(ctx)
	return nil
}

// UseContext makes lookups read the registry index within ctx until the
// returned function restores the previous context. The one registry fetch a
// lookup may make then stops when ctx ends, and a fetch it stopped is not
// cached, so a later lookup reads the index again. Without a context,
// lookups fetch with their own timeout only.
func UseContext(ctx context.Context) func() { //nolint:contextcheck // the returned func restores the context set before, by design
	state.mu.Lock()
	defer state.mu.Unlock()
	previous := state.ctx
	state.ctx = ctx
	return func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.ctx = previous
	}
}

// Load reads the registry index now, within ctx, unless it is already read.
// Callers with a deadline or a cancellable command call it before their
// first lookup, so the one registry fetch a lookup may make stops when they
// do. When ctx ends first, Load returns ctx's error and leaves the index
// unread: the next Load or lookup reads it again instead of every lookup
// seeing an empty index. Any other failure is left to lookups, which then
// report each provider as unknown by name.
func Load(ctx context.Context) error {
	return fetchIndex(ctx)
}

// find returns the provider declared under name. Before the plugin bootstrap
// has reported the installed plugins, a name the registry index does not
// declare may belong to a plugin installed only locally, so a miss reads the
// installed manifests once and looks again. Names the index declares never
// pay for running the installed plugins.
func find(name string) (Provider, bool) {
	if p, ok := current()[name]; ok {
		return p, ok
	}
	// Look again even when another caller loaded the manifests first.
	loadInstalled()
	p, ok := current()[name]
	return p, ok
}

// loadInstalled reads the installed manifests through the installed loader
// unless they are already known or SkipInstalled is active.
func loadInstalled() {
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.pinned != nil || state.installedLoaded || state.installedLoader == nil || state.skipInstalled > 0 {
		return
	}
	state.installedLoaded = true
	installed, _ := state.installedLoader()
	if len(installed) == 0 {
		return
	}
	state.installed = installed
	state.catalog = nil
}

// SkipInstalled stops provider lookups from running installed plugins to read
// their manifests, until the returned function is called. Manifests that are
// already loaded stay usable, and a later lookup outside the scope loads the
// rest. Scopes can overlap.
func SkipInstalled() func() {
	state.mu.Lock()
	defer state.mu.Unlock()
	state.skipInstalled++
	return sync.OnceFunc(func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.skipInstalled--
	})
}

// InstalledSkipped reports whether SkipInstalled is active and locally
// installed plugin manifests have not already been loaded in memory.
func InstalledSkipped() bool {
	state.mu.RLock()
	defer state.mu.RUnlock()
	return state.skipInstalled > 0 && !state.installedLoaded && state.pinned == nil
}

// Build derives providers from registry manifests and installed manifests.
// Each declaration an installed plugin makes replaces its registry entry's.
// One it leaves out (an installed release older than the declaration, or
// platforms, which --plugin-info does not report) keeps the registry's, so
// plans are the same before and after a provider's plugin is downloaded.
func Build(index, installed map[string]sdk.PluginMetadata) map[string]Provider {
	merged := make(map[string]sdk.PluginMetadata, len(index)+len(installed))
	for name, metadata := range index {
		merged[pluginName(name, metadata)] = metadata
	}
	installedOnly := make(map[string]bool, len(installed))
	for name, metadata := range installed {
		name = pluginName(name, metadata)
		if registry, ok := merged[name]; ok {
			if metadata.Type == "" {
				metadata.Type = registry.Type
			}
			if metadata.Catalog == nil && metadata.Supports.Catalog == nil {
				metadata.Catalog = registry.Catalog
				metadata.Supports.Catalog = registry.Supports.Catalog
			}
			metadata.Platforms = orElse(metadata.Platforms, registry.Platforms)
			metadata.Supports.Distributions = orElse(metadata.Supports.Distributions, registry.Supports.Distributions)
			metadata.Supports.ItemFromOperand = orElse(metadata.Supports.ItemFromOperand, registry.Supports.ItemFromOperand)
			metadata.Supports.Detect = orElse(metadata.Supports.Detect, registry.Supports.Detect)
			if metadata.Priority == 0 {
				metadata.Priority = registry.Priority
			}
			metadata.Conflicts = orElse(metadata.Conflicts, registry.Conflicts)
			metadata.Provides = orElse(metadata.Provides, registry.Provides)
			metadata.Roles = orElse(metadata.Roles, registry.Roles)
			metadata.Requires = orElse(metadata.Requires, registry.Requires)
		} else {
			installedOnly[name] = true
		}
		merged[name] = metadata
	}

	out := map[string]Provider{}
	for _, name := range sortedKeys(merged) {
		metadata := merged[name]
		platforms := osFamilies(metadata.Platforms)
		for _, provided := range metadata.Provides {
			key := normalize(provided)
			if key == "" {
				continue
			}
			// Installed --plugin-info may omit Type. Require an exact
			// plugin name in either case and keep the namespaces separate.
			install := (metadata.Type == "" || metadata.Type == PackageManagerType) && normalize(name) == PluginPrefix+key
			tool := (metadata.Type == "" || metadata.Type == "tool") && normalize(name) == "tool-"+key &&
				slices.Contains(metadata.Roles, "vcs-host")
			// Desktop names may coincide with package managers. Keep a separate
			// key so a desktop can never satisfy an install provider lookup.
			if (metadata.Type == "" || metadata.Type == "desktop") && normalize(name) == "desktop-"+key && slices.Contains(metadata.Roles, "desktop") {
				key = desktopPrefix + key
			} else if !install && (!tool || out[key].Name != "") {
				continue
			}
			var policy sdk.CatalogPolicy
			if metadata.Catalog != nil {
				policy = *metadata.Catalog
			} else if metadata.Supports.Catalog != nil {
				policy = *metadata.Supports.Catalog
			}
			out[key] = Provider{
				ItemSchema:    slices.Contains(metadata.Schemas, "item"),
				Catalog:       policy,
				CatalogKnown:  metadata.Catalog != nil || metadata.Supports.Catalog != nil,
				Name:          key,
				Plugin:        name,
				InstalledOnly: installedOnly[name],
				Platforms:     platforms,
				Distributions: distributions(metadata.Supports.Distributions),
				Conflicts:     clean(metadata.Conflicts),
				Priority:      metadata.Priority,
				Roles:         clean(metadata.Roles),
				Requires:      clean(metadata.Requires),
				OperandRules:  metadata.Supports.ItemFromOperand,
				Detect:        clean(metadata.Supports.Detect),
			}
		}
	}
	return out
}

func orElse[T any](values, fallback []T) []T {
	if len(values) > 0 {
		return values
	}
	return fallback
}

func pluginName(key string, metadata sdk.PluginMetadata) string {
	if metadata.Name != "" {
		return metadata.Name
	}
	return key
}

// osFamilies maps manifest platform names to catalog OS families.
func osFamilies(platforms []string) []string {
	var out []string
	for _, platform := range platforms {
		family := strings.ToLower(strings.TrimSpace(platform))
		if family == "darwin" {
			family = MacOS
		}
		if family != Linux && family != MacOS && family != Windows {
			continue
		}
		if !slices.Contains(out, family) {
			out = append(out, family)
		}
	}
	sort.Strings(out)
	return out
}

func distributions(ids []string) []string {
	var normalized []string
	for _, id := range ids {
		if id = normalize(id); id != "" && !slices.Contains(normalized, id) {
			normalized = append(normalized, id)
		}
	}
	return normalized
}

func clean(values []string) []string {
	var out []string
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !slices.Contains(out, value) {
			out = append(out, value)
		}
	}
	return out
}

func normalize(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// Lookup returns the provider a plugin manifest declares under name. The
// name must match exactly (apt, not APT): installs dispatch provider X to
// plugin package-manager-X, so a spelling that only matches case-folded
// would validate and then find no plugin.
func Lookup(name string) (Provider, bool) {
	p, ok := find(strings.TrimSpace(name))
	if strings.HasPrefix(p.Plugin, "tool-") || strings.HasPrefix(p.Plugin, "desktop-") {
		return Provider{}, false
	}
	return p, ok
}

const desktopPrefix = "desktop:"

// Desktop resolves the desktop plugin declared for a session name.
func Desktop(name string) (Provider, bool) {
	name = normalize(name)
	if name == "plasma" {
		name = "kde"
	}
	p, ok := find(desktopPrefix + name)
	return p, ok && p.Plugin == "desktop-"+name
}

// VCSHost resolves a setup-only tool without making it a catalog installer.
func VCSHost(name string) (Provider, bool) {
	p, ok := find(name)
	return p, ok && p.Plugin == "tool-"+name && slices.Contains(p.Roles, "vcs-host")
}

// Names returns every install provider, sorted.
func Names() []string {
	loadInstalled()
	return slices.DeleteFunc(sortedKeys(current()), func(name string) bool { _, ok := Lookup(name); return !ok })
}

// Known reports whether any plugin manifest declares a provider. With no
// registry index yet (a first run offline, or an index fetched before the
// registry served provides) nothing does, and provider checks cannot tell a
// real provider from a typo, so callers skip them instead of rejecting every
// provider; installs still dispatch each provider to its plugin.
func Known() bool {
	// Only install providers count: a lone vcs-host tool must not make every
	// catalog provider look unknown.
	return Checked() && len(Names()) > 0
}

// Checked reports whether provider names can be verified. It is false inside
// SkipChecks.
func Checked() bool {
	state.mu.RLock()
	defer state.mu.RUnlock()
	return !state.unchecked
}

// SkipChecks makes provider names unverified until the returned function
// restores the previous setting. Commands that read only cached and installed
// manifests use it: that metadata can be incomplete, so a provider it omits
// is not an error.
func SkipChecks() func() {
	state.mu.Lock()
	defer state.mu.Unlock()
	previous := state.unchecked
	state.unchecked = true
	return func() {
		state.mu.Lock()
		defer state.mu.Unlock()
		state.unchecked = previous
	}
}

// Unknown returns the error for a provider no manifest declares.
func Unknown(name string) error {
	return fmt.Errorf("unknown provider %q: no plugin manifest declares it; known providers: %s", name, strings.Join(Names(), ", "))
}

// Unchecked returns the error for a provider name nothing could verify,
// because no plugin manifest is available.
func Unchecked(name string) error {
	return fmt.Errorf("provider %q could not be checked: no provider list is available; run this again while online", name)
}

// UncheckedSkippedInstalled returns the error for a provider absent from the
// registry index while locally installed plugins are not being probed.
func UncheckedSkippedInstalled(name string) error {
	return fmt.Errorf("provider %q could not be checked: validate_config does not run plugins; run \"devex config validate\" to check installed plugins", name)
}

// Roles returns the roles provider's plugin declares.
func Roles(provider string) []string {
	p, _ := find(strings.TrimSpace(provider))
	return append([]string(nil), p.Roles...)
}

// HasRole reports whether provider's plugin declares role.
func HasRole(provider, role string) bool {
	role = normalize(role)
	return slices.ContainsFunc(Roles(provider), func(r string) bool {
		return normalize(r) == role
	})
}

// WithRole returns the providers whose plugins declare role, sorted.
func WithRole(role string) []string {
	loadInstalled()
	var out []string
	for _, name := range sortedKeys(current()) {
		if HasRole(name, role) {
			out = append(out, name)
		}
	}
	return out
}

// Requirements returns the catalog apps that install provider's own tool
// (mise for the mise provider). They are installed before anything that
// provider installs. A name the catalog misses reads the installed
// manifests, so a provider only an installed plugin declares reports its
// requirements before the plugin bootstrap runs.
func Requirements(provider string) []string {
	p, _ := find(strings.TrimSpace(provider))
	return append([]string(nil), p.Requires...)
}

// CatalogDeclaration distinguishes default behavior (catalog: {}) from
// missing metadata. Optional features stay disabled without a declaration.
type CatalogDeclaration struct {
	sdk.CatalogPolicy
	Known bool
}

// PolicyForScope checks the installed provider's scope choices when the
// registry index may predate its support for system-scoped packages.
func PolicyForScope(name, scope string) CatalogDeclaration {
	policy := Policy(name)
	if scope == "system" && policy.ScopeOption != "" {
		loadInstalled()
		return Policy(name)
	}
	return policy
}

func Policy(name string) CatalogDeclaration {
	if name == "script" || name == "plugin" || name == "config" {
		return CatalogDeclaration{Known: true}
	}
	if name != "" {
		if p, ok := Lookup(name); ok {
			return CatalogDeclaration{CatalogPolicy: p.Catalog, Known: p.CatalogKnown}
		}
	}
	return CatalogDeclaration{}
}

// ErrMissingPolicy marks a decision that needs a provider's catalog policy
// when neither its installed plugin nor the registry declares one.
var ErrMissingPolicy = errors.New("plugin_unavailable: missing catalog metadata")

func MissingPolicyError(name string) error {
	return fmt.Errorf("%w for %q; connect to refresh the registry or run 'devex plugin update %s%s' while online", ErrMissingPolicy, name, PluginPrefix, name)
}
