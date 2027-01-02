package channels

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Preferences holds channel selection preferences in descending priority:
//  1. Channel (--channel flag or DEVEX_CHANNEL)
//  2. AppChannels (config `channels: {<app>: <option id>}`)
//  3. Stack.Roles (config `stack: {<role>: <provider>}`, for the app's role)
//  4. Stack.Default (config `stack: {default: [official, ...]}`)
//  5. Default (the catalog's first option for the platform)
type Preferences struct {
	Channel     string
	AppChannels map[string]string
	Stack       Stack
	// Backends names how Docker Desktop on Windows runs Linux containers
	// (config `backends: {Docker: docker-vmm}`).
	Backends map[string]string
}

// Stack is the user's `stack:` config: which provider installs each role's
// apps, then an ordered fallback list for apps the role entry cannot place.
type Stack struct {
	// Roles maps a role (runtimes, js-packages, ...) to a selector.
	Roles map[string]string
	// Default lists selectors tried, in order, for apps without a role entry
	// or without an option for their role's provider.
	Default []string
}

// Stack selectors besides provider names.
const (
	// SelectorOfficial picks the option marked official: true.
	SelectorOfficial = types.ChannelOfficial
	// SelectorNative picks an option whose provider declares the
	// system-packages role: the platform's own package manager.
	SelectorNative = "native"
)

// stackDefaultKey is the `stack:` key holding the fallback list.
const stackDefaultKey = "default"

// IsEmpty reports whether s selects nothing.
func (s Stack) IsEmpty() bool {
	return len(s.Roles) == 0 && len(s.Default) == 0
}

// ParseStack reads a `stack:` config value: role keys with one selector each,
// and `default` with a list (or comma-separated string) of selectors.
func ParseStack(raw any) (Stack, error) {
	var stack Stack
	if raw == nil {
		return stack, nil
	}
	entries, ok := toStringKeyedMap(raw)
	if !ok {
		return stack, fmt.Errorf("stack must be a map of role: provider entries, got %T", raw)
	}
	for key, value := range entries {
		role := strings.ToLower(strings.TrimSpace(key))
		if role == stackDefaultKey {
			defaults, err := parseSelectorList(value)
			if err != nil {
				return Stack{}, err
			}
			stack.Default = defaults
			continue
		}
		selector, ok := value.(string)
		if !ok {
			return Stack{}, fmt.Errorf("stack.%s must name one provider, got %T", key, value)
		}
		selector = strings.ToLower(strings.TrimSpace(selector))
		if role == "" || selector == "" {
			return Stack{}, fmt.Errorf("stack.%s must name a provider", key)
		}
		if stack.Roles == nil {
			stack.Roles = map[string]string{}
		}
		stack.Roles[role] = selector
	}
	return stack, nil
}

func toStringKeyedMap(raw any) (map[string]any, bool) {
	switch v := raw.(type) {
	case map[string]any:
		return v, true
	case map[string]string:
		out := make(map[string]any, len(v))
		for k, val := range v {
			out[k] = val
		}
		return out, true
	case map[any]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			key, ok := k.(string)
			if !ok {
				return nil, false
			}
			out[key] = val
		}
		return out, true
	}
	return nil, false
}

// Validate reports a role entry whose provider does not declare that role.
// official and native are install selectors. While no plugin manifest
// declares any provider, roles cannot be checked and every entry is accepted.
func (s Stack) Validate() error {
	var errs []string
	for _, role := range s.providerRoles() {
		selector := s.Roles[role]
		if !roleCheckable(role) {
			continue
		}
		if types.ProviderHasRole(selector, role) {
			continue
		}
		declaring := types.ProvidersWithRole(role)
		hint := "no provider declares it"
		if len(declaring) > 0 {
			hint = "providers that declare it: " + strings.Join(declaring, ", ")
		}
		if role != "vcs-host" {
			hint += "; or use official or native"
		}
		errs = append(errs, fmt.Sprintf("stack.%s: provider %q does not declare the %q role (%s)", role, selector, role, hint))
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

// Unchecked returns the roles, sorted, whose provider Validate accepted without
// checking it, because no available plugin manifest could confirm or refuse it.
func (s Stack) Unchecked() []string {
	return slices.DeleteFunc(s.providerRoles(), roleCheckable)
}

// providerRoles returns the roles that name a provider, sorted. official and
// native are install selectors, so a stack of those never waits on the
// registry index.
func (s Stack) providerRoles() []string {
	var roles []string
	for role, selector := range s.Roles {
		if role == "vcs-host" || (selector != SelectorOfficial && selector != SelectorNative) {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return roles
}

func roleCheckable(role string) bool {
	if role == "vcs-host" {
		return providers.Checked() && len(types.ProvidersWithRole(role)) > 0
	}
	return providers.Known()
}

// StackFromViper parses the `stack:` section of the loaded configuration.
func StackFromViper() (Stack, error) {
	return ParseStack(viper.Get("stack"))
}

// WithoutExplicitChannel returns a copy of p with the run-level Channel
// cleared, keeping per-app config overrides and the stack intact. This is
// used for auto-expanded dependencies/prerequisites when the user passed
// --channel for a specific target application.
func (p Preferences) WithoutExplicitChannel() Preferences {
	p.Channel = ""
	return p
}

// PreferencesFromViper reads channel preferences from the global Viper
// configuration (which already merges flags > DEVEX_* env > config.yaml > defaults).
// Startup validation rejects a malformed stack, so a parse error here leaves
// the stack empty.
func PreferencesFromViper() Preferences {
	return preferences(viper.GetViper())
}

func preferences(v *viper.Viper) Preferences {
	prefs := Preferences{
		Channel: strings.TrimSpace(v.GetString("channel")),
	}
	prefs.AppChannels = appSettings(v, "channels")
	prefs.Backends = appSettings(v, BackendKey)
	if stack, err := ParseStack(v.Get("stack")); err == nil {
		prefs.Stack = stack
	}
	return prefs
}

// appSettings reads a config section with one value for each application.
func appSettings(v *viper.Viper, section string) map[string]string {
	raw := v.GetStringMapString(section)
	if len(raw) == 0 {
		return nil
	}
	settings := make(map[string]string, len(raw))
	for k, v := range raw {
		key := normalizeAppKey(k)
		val := strings.TrimSpace(v)
		if key != "" && val != "" {
			settings[key] = val
		}
	}
	return settings
}

// parseSelectorList reads stack.default: a list of selectors or one
// comma-separated string. Anything else is a config error, so a typo never
// silently drops the fallback list.
func parseSelectorList(raw any) ([]string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil
	case string, []string:
		return parseStringList(v), nil
	case []any:
		for _, item := range v {
			if _, ok := item.(string); !ok {
				return nil, fmt.Errorf("stack.default entries must be provider names, got %T", item)
			}
		}
		return parseStringList(v), nil
	}
	return nil, fmt.Errorf("stack.default must be a list of providers, got %T", raw)
}

func parseStringList(raw any) []string {
	var out []string
	add := func(s string) {
		for _, part := range strings.Split(s, ",") {
			if trimmed := strings.ToLower(strings.TrimSpace(part)); trimmed != "" {
				out = append(out, trimmed)
			}
		}
	}
	switch v := raw.(type) {
	case string:
		add(v)
	case []string:
		for _, item := range v {
			add(item)
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				add(s)
			}
		}
	}
	return out
}

// roleSelector returns app's role and the stack's selector for it.
func (s Stack) roleSelector(app types.CrossPlatformApp) (role, selector string, ok bool) {
	role = strings.ToLower(strings.TrimSpace(app.Role))
	if role == "" {
		return "", "", false
	}
	selector, ok = s.Roles[role]
	return role, selector, ok
}

// choose applies the stack to app: the selector for its role, then each
// stack.default selector. ok is false when neither picks an option.
func (s Stack) choose(app types.CrossPlatformApp) (types.CrossPlatformApp, bool) {
	if _, selector, ok := s.roleSelector(app); ok {
		if chosen, ok := selectWith(app, selector); ok {
			return chosen, true
		}
	}
	for _, selector := range s.Default {
		if chosen, ok := selectWith(app, selector); ok {
			return chosen, true
		}
	}
	return app, false
}

// selectWith picks app's first available option matching selector: the
// official option, a native (system-packages) provider, or a named provider.
func selectWith(app types.CrossPlatformApp, selector string) (types.CrossPlatformApp, bool) {
	selector = strings.ToLower(strings.TrimSpace(selector))
	if selector == "" {
		return app, false
	}
	if selector == SelectorOfficial {
		if !hasAvailableOfficialChannel(app) {
			return app, false
		}
		chosen, err := app.WithChannel(types.ChannelOfficial)
		return chosen, err == nil
	}
	for _, ch := range app.Channels() {
		if !ch.Available {
			continue
		}
		matches := strings.EqualFold(ch.InstallMethod, selector)
		if selector == SelectorNative {
			matches = types.ProviderHasRole(ch.InstallMethod, "system-packages")
		}
		if !matches {
			continue
		}
		if chosen, err := app.WithChannel(ch.Name); err == nil {
			return chosen, true
		}
	}
	return app, false
}

// StackNote explains, for a plan, when the stack names a provider for app's
// role that app has no option for here, and what decides instead: stack.default
// when one of its entries matches, otherwise the channel app is installed
// through or, for a new install, the catalog default. It is empty when
// --channel or a per-app `channels:` entry decides first.
func StackNote(app types.CrossPlatformApp, prefs Preferences) string {
	if strings.TrimSpace(prefs.Channel) != "" {
		return ""
	}
	if _, ok := lookupAppChannel(app, prefs.AppChannels); ok {
		return ""
	}
	role, selector, ok := prefs.Stack.roleSelector(app)
	if !ok {
		return ""
	}
	if _, ok := selectWith(app, selector); ok {
		return ""
	}
	fallback := "falling back to stack.default"
	if _, ok := prefs.Stack.choose(app); !ok {
		fallback = "no stack.default entry applies, so it keeps its installed channel or uses the catalog default"
	}
	return fmt.Sprintf("%s has no %s option for the %s role here; %s", app.Name, selector, role, fallback)
}

// ConfiguredChannel returns the option id the user's config would choose for
// app now, and which part of the config chose it ("channels" or "stack").
// ok is false when no config entry applies and the catalog default decides.
func ConfiguredChannel(app types.CrossPlatformApp, prefs Preferences) (channel, source string, ok bool) {
	if perApp, found := lookupAppChannel(app, prefs.AppChannels); found {
		if selected, err := app.WithChannel(perApp); err == nil {
			return selected.SelectedChannel(), "channels", true
		}
		return "", "", false
	}
	if chosen, found := prefs.Stack.choose(app); found {
		return chosen.SelectedChannel(), "stack", true
	}
	return "", "", false
}

// DriftNote reports, for status, when app is recorded as installed through
// one channel but the user's config (a per-app `channels:` entry or the
// stack) now chooses another. Install keeps the recorded channel, so the
// note says how to switch. It is empty when they agree or no config applies.
func DriftNote(repo RecordReader, app types.CrossPlatformApp, prefs Preferences) string {
	recorded := strings.TrimSpace(InstalledChannelForApp(repo, app))
	if recorded == "" {
		return ""
	}
	want, source, ok := ConfiguredChannel(app, prefs)
	if !ok || strings.EqualFold(want, recorded) {
		return ""
	}
	return fmt.Sprintf(driftNotePrefix+"%q, but your %s config now chooses %q; to switch, run 'devex uninstall --app %q', then 'devex install %q'",
		recorded, source, want, app.Name, app.Name)
}

const driftNotePrefix = "Installed through channel "

// IsDriftNote reports whether a status issue came from DriftNote.
func IsDriftNote(issue string) bool {
	return strings.HasPrefix(issue, driftNotePrefix)
}

// Resolve selects the install channel for app according to:
//  1. recordedChannel (when non-empty, for update/uninstall/status so DevEx acts on what is installed)
//  2. prefs.Channel (--channel flag or DEVEX_CHANNEL)
//  3. prefs.AppChannels (per-app `channels:` config entry)
//  4. prefs.Stack (the `stack:` entry for the app's role, then stack.default)
//  5. default (the catalog's first option for the platform)
func Resolve(app types.CrossPlatformApp, prefs Preferences, recordedChannel string) (types.CrossPlatformApp, string, error) {
	if rec := strings.TrimSpace(recordedChannel); rec != "" {
		selected, err := app.WithChannel(rec)
		if err != nil {
			return types.CrossPlatformApp{}, "", err
		}
		return selected, selected.SelectedChannel(), nil
	}

	if explicit := strings.TrimSpace(prefs.Channel); explicit != "" {
		selected, err := app.WithChannel(explicit)
		if err != nil {
			return types.CrossPlatformApp{}, "", err
		}
		return selected, selected.SelectedChannel(), nil
	}

	if perApp, ok := lookupAppChannel(app, prefs.AppChannels); ok {
		selected, err := app.WithChannel(perApp)
		if err != nil {
			return types.CrossPlatformApp{}, "", err
		}
		return selected, selected.SelectedChannel(), nil
	}

	if chosen, ok := prefs.Stack.choose(app); ok {
		return chosen, chosen.SelectedChannel(), nil
	}

	return app, app.SelectedChannel(), nil
}

// ResolveForInstall selects the install channel for app during installation:
//  1. prefs.Channel (--channel flag or DEVEX_CHANNEL)
//  2. prefs.AppChannels (per-app `channels:` config entry)
//  3. prefs.Stack (the `stack:` entry for the app's role, then stack.default)
//  4. recordedChannel (keeps an already-installed channel when no preference matches)
//  5. default (the catalog's first option for the platform)
//
// For Docker Desktop on Windows it also sets the backend.
func ResolveForInstall(app types.CrossPlatformApp, prefs Preferences, recordedChannel string) (types.CrossPlatformApp, string, error) {
	selected, channel, err := resolveForInstall(app, prefs, recordedChannel)
	if err == nil {
		selected, err = WithBackend(selected, prefs)
	}
	if err != nil {
		return types.CrossPlatformApp{}, "", err
	}
	return selected, channel, nil
}

func resolveForInstall(app types.CrossPlatformApp, prefs Preferences, recordedChannel string) (types.CrossPlatformApp, string, error) {
	if explicit := strings.TrimSpace(prefs.Channel); explicit != "" {
		selected, err := app.WithChannel(explicit)
		if err != nil {
			return types.CrossPlatformApp{}, "", err
		}
		return selected, selected.SelectedChannel(), nil
	}

	if perApp, ok := lookupAppChannel(app, prefs.AppChannels); ok {
		selected, err := app.WithChannel(perApp)
		if err != nil {
			return types.CrossPlatformApp{}, "", err
		}
		return selected, selected.SelectedChannel(), nil
	}

	if chosen, ok := prefs.Stack.choose(app); ok {
		return chosen, chosen.SelectedChannel(), nil
	}

	if rec := strings.TrimSpace(recordedChannel); rec != "" {
		selected, err := app.WithChannel(rec)
		if err != nil {
			// Falling back to the default here would switch channels the user
			// never asked for.
			return types.CrossPlatformApp{}, "", fmt.Errorf("%s is installed through channel %q, which the catalog no longer offers here; run 'devex uninstall --app %q' first, or install it with --channel <name> (available channels: %s)",
				app.Name, rec, app.Name, types.FormatAvailableChannels(app.Channels()))
		}
		return selected, selected.SelectedChannel(), nil
	}

	return app, app.SelectedChannel(), nil
}

func hasAvailableOfficialChannel(app types.CrossPlatformApp) bool {
	for _, ch := range app.Channels() {
		if ch.Available && ch.Official {
			return true
		}
	}
	return false
}

// ResolveAll resolves channels for every app in apps. When multiple apps fail
// (for example, --channel passed with multiple apps or a category where some
// apps do not offer that channel), all failures are collected and reported
// together.
func ResolveAll(apps []types.CrossPlatformApp, prefs Preferences, recorded func(types.CrossPlatformApp) string) ([]types.CrossPlatformApp, error) {
	return resolveAllWith(apps, prefs, recorded, Resolve)
}

// ResolveAllForInstall resolves channels for installation, keeping each app's
// recorded channel unless an explicit preference matches.
func ResolveAllForInstall(apps []types.CrossPlatformApp, prefs Preferences, recorded func(types.CrossPlatformApp) string) ([]types.CrossPlatformApp, error) {
	return resolveAllWith(apps, prefs, recorded, ResolveForInstall)
}

func resolveAllWith(
	apps []types.CrossPlatformApp,
	prefs Preferences,
	recorded func(types.CrossPlatformApp) string,
	resolver func(types.CrossPlatformApp, Preferences, string) (types.CrossPlatformApp, string, error),
) ([]types.CrossPlatformApp, error) {
	resolved := make([]types.CrossPlatformApp, 0, len(apps))
	var failures []string
	for _, app := range apps {
		rec := ""
		if recorded != nil {
			rec = recorded(app)
		}
		selected, _, err := resolver(app, prefs, rec)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		resolved = append(resolved, selected)
	}
	if len(failures) == 1 {
		return nil, fmt.Errorf("%s", failures[0])
	}
	if len(failures) > 1 {
		return nil, fmt.Errorf("channel selection failed for %d application(s):\n  %s", len(failures), strings.Join(failures, "\n  "))
	}
	return resolved, nil
}

// InferRecordedChannel determines the channel recorded in receipt for app.
// Receipts with an explicit Channel return it directly. Legacy receipts name
// only the manager; see pickManagerChannel for how one of that manager's
// channels is chosen. It returns "" when no channel uses the manager.
func InferRecordedChannel(receipt inventory.Receipt, app types.CrossPlatformApp) string {
	if ch := strings.TrimSpace(receipt.Channel); ch != "" {
		return ch
	}
	mgr := strings.TrimSpace(receipt.Manager)
	if mgr == "" || mgr == "unknown" {
		return ""
	}
	return pickManagerChannel(app, mgr, receipt.Packages)
}

// pickManagerChannel chooses among app's channels that use manager mgr: the
// only one; else those whose package identifiers equal packages; ties and
// misses go to the platform's default channel, then the first available one.
// The result does not depend on which channel app currently selects.
func pickManagerChannel(app types.CrossPlatformApp, mgr string, packages []string) string {
	infos := map[string]types.ChannelInfo{}
	for _, ch := range app.Channels() {
		infos[strings.ToLower(ch.Name)] = ch
	}
	var available, unavailable []string
	for _, name := range app.CatalogChannelOrder() {
		ch, ok := infos[strings.ToLower(name)]
		if !ok || !strings.EqualFold(ch.InstallMethod, mgr) {
			continue
		}
		if ch.Available {
			available = append(available, ch.Name)
		} else {
			unavailable = append(unavailable, ch.Name)
		}
	}
	// A unique package match identifies the installed channel even when it is
	// no longer available here, so install refuses instead of switching.
	if len(packages) > 0 {
		var matches []string
		for _, name := range append(append([]string(nil), available...), unavailable...) {
			if packagesMatch(app, name, packages) {
				matches = append(matches, name)
			}
		}
		if len(matches) == 1 {
			return matches[0]
		}
	}
	candidates := available
	if len(candidates) == 0 {
		candidates = unavailable
	}
	switch len(candidates) {
	case 0:
		return ""
	case 1:
		return candidates[0]
	}
	if len(packages) > 0 {
		var matches []string
		for _, name := range candidates {
			if packagesMatch(app, name, packages) {
				matches = append(matches, name)
			}
		}
		if len(matches) > 0 {
			candidates = matches
		}
	}
	defaultName := app.DefaultChannel()
	for _, name := range candidates {
		if strings.EqualFold(name, defaultName) {
			return name
		}
	}
	return candidates[0]
}

// savedChannel maps a saved installed definition to one of app's current
// channels. Definitions saved without an explicit option id pick the matching
// option by provider and package identifiers.
func savedChannel(app types.CrossPlatformApp, saved types.CrossPlatformApp) string {
	opt := saved.SelectedOption()
	if name := strings.TrimSpace(opt.ID); name != "" {
		return name
	}
	var packages []string
	if request, err := opt.ResolvePackages(); err == nil {
		packages = request.Packages
	}
	if name := pickManagerChannel(app, opt.Provider, packages); name != "" {
		return name
	}
	return opt.OptionID()
}

// packagesMatch reports whether app's option name installs exactly packages,
// looking the option up whether or not it is available on this platform.
func packagesMatch(app types.CrossPlatformApp, name string, packages []string) bool {
	if selected, err := app.WithChannel(name); err == nil {
		return samePackages(selected.SelectedOption(), packages)
	}
	for _, opt := range channelOptions(app) {
		if strings.EqualFold(opt.OptionID(), name) && samePackages(opt, packages) {
			return true
		}
	}
	return false
}

// channelOptions returns the install options targeting the current catalog OS.
func channelOptions(app types.CrossPlatformApp) []types.InstallOption {
	var opts []types.InstallOption
	for _, opt := range app.Install {
		if opt.AppliesToOS(types.CatalogOS()) {
			opts = append(opts, opt)
		}
	}
	return opts
}

// samePackages reports whether opt installs exactly the packages a receipt lists.
func samePackages(opt types.InstallOption, packages []string) bool {
	request, err := opt.ResolvePackages()
	if err != nil || len(request.Packages) != len(packages) {
		return false
	}
	// Compare as multisets: order may differ, but every identifier must
	// appear as many times on both sides.
	want := make(map[string]int, len(packages))
	for _, pkg := range packages {
		want[pkg]++
	}
	for _, pkg := range request.Packages {
		if want[pkg] == 0 {
			return false
		}
		want[pkg]--
	}
	return true
}

// InstalledChannelForApp returns the channel currently recorded for app in repo
// (checking the inventory receipt first, then saved definition, then tracked
// app record), or "" when app has no recorded install channel.
// RecordReader reads the records DevEx keeps for installed applications.
type RecordReader interface {
	Get(key string) (string, error)
	GetApp(name string) (*types.AppConfig, error)
}

func InstalledChannelForApp(repo RecordReader, app types.CrossPlatformApp) string {
	if repo == nil {
		return ""
	}
	var saved types.CrossPlatformApp
	if data, err := repo.Get("installed-app-definition:" + normalizeAppKey(app.Name)); err == nil && data != "" {
		if json.Unmarshal([]byte(data), &saved) != nil {
			saved = types.CrossPlatformApp{}
		}
	}
	if receipt, ok := inventory.ReadReceipt(repo, app.Name); ok {
		if ch := strings.TrimSpace(receipt.Channel); ch != "" {
			return ch
		}
		// A receipt without an explicit channel names only the manager; a saved
		// definition with that provider says which option was installed.
		if saved.Name != "" && strings.EqualFold(saved.SelectedOption().Provider, receipt.Manager) {
			return savedChannel(app, saved)
		}
		if ch := InferRecordedChannel(receipt, app); ch != "" {
			return ch
		}
		if mgr := strings.TrimSpace(receipt.Manager); mgr != "" && mgr != "unknown" {
			return mgr
		}
		return ""
	}
	if saved.Name != "" {
		return savedChannel(app, saved)
	}
	if tracked, err := repo.GetApp(app.Name); err == nil && tracked != nil {
		if ch := strings.TrimSpace(tracked.Channel); ch != "" {
			return ch
		}
		return strings.TrimSpace(tracked.InstallMethod)
	}
	return ""
}

// InstalledDefinition returns app as it is installed: switched to its
// recorded channel, or the saved installed definition when the catalog no
// longer offers that channel. It fails, naming the recorded channel, when
// neither describes the installation, so maintenance never acts on a channel
// that was not installed.
func InstalledDefinition(repo RecordReader, app types.CrossPlatformApp) (types.CrossPlatformApp, error) {
	label := InstalledChannelForApp(repo, app)
	if label == "" {
		return app, nil
	}
	var saved types.CrossPlatformApp
	if data, err := repo.Get("installed-app-definition:" + normalizeAppKey(app.Name)); err == nil && data != "" {
		if json.Unmarshal([]byte(data), &saved) != nil {
			saved = types.CrossPlatformApp{}
		}
	}
	// The saved definition names what was actually installed, even if the
	// catalog has since renamed the package inside the same channel.
	if saved.Name != "" && strings.EqualFold(saved.SelectedChannel(), label) {
		return saved, nil
	}
	// A legacy receipt names only the manager and packages; a legacy saved
	// definition (no explicit channel) that installs those packages is the
	// installation, even when the catalog has since renamed its channels.
	if saved.Name != "" && strings.TrimSpace(saved.SelectedOption().ID) == "" {
		savedOpt := saved.SelectedOption()
		if receipt, ok := inventory.ReadReceipt(repo, app.Name); ok && strings.TrimSpace(receipt.Channel) == "" &&
			strings.EqualFold(savedOpt.Provider, receipt.Manager) && samePackages(savedOpt, receipt.Packages) {
			return saved, nil
		}
	}
	if strings.EqualFold(app.SelectedChannel(), label) {
		return app, nil
	}
	if selected, err := app.WithChannel(label); err == nil {
		return selected, nil
	}
	if saved.Name != "" {
		if selected, err := saved.WithChannel(label); err == nil {
			return selected, nil
		}
	}
	return types.CrossPlatformApp{}, fmt.Errorf("%s is installed through channel %q, which the catalog no longer offers and no saved definition describes; run 'devex uninstall --app %q' or remove it manually", app.Name, label, app.Name)
}

// StatusDefinition returns the definition status should inspect for name.
// A saved installed definition that agrees with the recorded channel wins,
// so a package renamed inside one channel is still checked by its installed
// name; otherwise catalog (when inCatalog) is resolved to its installed
// definition. found is false when DevEx has no record of the app. err is set
// when a recorded channel cannot be resolved, and status must then report
// the app as unknown rather than probe another channel.
func StatusDefinition(repo RecordReader, catalog types.CrossPlatformApp, inCatalog bool, name string) (types.CrossPlatformApp, bool, error) {
	if repo == nil {
		return types.CrossPlatformApp{}, false, nil
	}
	var saved types.CrossPlatformApp
	if data, err := repo.Get("installed-app-definition:" + normalizeAppKey(name)); err == nil && data != "" {
		if json.Unmarshal([]byte(data), &saved) != nil {
			saved = types.CrossPlatformApp{}
		}
	}
	if saved.Name != "" {
		label := InstalledChannelForApp(repo, saved)
		if label == "" || strings.EqualFold(label, saved.SelectedChannel()) {
			return mergeCatalogSources(saved, catalog, inCatalog), true, nil
		}
	}
	if inCatalog {
		if InstalledChannelForApp(repo, catalog) == "" {
			return types.CrossPlatformApp{}, false, nil
		}
		installed, err := InstalledDefinition(repo, catalog)
		if err != nil {
			return types.CrossPlatformApp{}, true, err
		}
		return installed, true, nil
	}
	if saved.Name != "" {
		return types.CrossPlatformApp{}, true, fmt.Errorf("%s: the saved definition does not describe its recorded channel", name)
	}
	return types.CrossPlatformApp{}, false, nil
}

// mergeCatalogSources carries declared provider sources from the matching
// catalog channel onto a saved installed definition that has none of its own.
// This covers apps installed before the catalog moved repository setup from a
// pre_install hook into provider sources, so status recognizes the vendor repo.
func mergeCatalogSources(saved, catalog types.CrossPlatformApp, inCatalog bool) types.CrossPlatformApp {
	if !inCatalog {
		return saved
	}
	savedOpt := saved.SelectedOption()
	if _, hasSources := savedOpt.Config["sources"]; hasSources {
		return saved
	}
	catalogCh, err := catalog.WithChannel(saved.SelectedChannel())
	if err != nil {
		return saved
	}
	catalogOpt := catalogCh.SelectedOption()
	if !strings.EqualFold(savedOpt.Provider, catalogOpt.Provider) {
		return saved
	}
	sources, ok := catalogOpt.Config["sources"]
	if !ok {
		return saved
	}
	cloned := saved
	cloned.Install = append([]types.InstallOption(nil), saved.Install...)
	for i := range cloned.Install {
		if cloned.Install[i].OptionID() == savedOpt.OptionID() && strings.EqualFold(cloned.Install[i].Provider, savedOpt.Provider) {
			cfg := make(map[string]any, len(cloned.Install[i].Config)+1)
			for k, v := range cloned.Install[i].Config {
				cfg[k] = v
			}
			cfg["sources"] = sources
			cloned.Install[i].Config = cfg
			break
		}
	}
	return cloned
}

// SwitchRefusalError formats the standard error returned when a path other than
// plain `devex install` would switch an already-installed application's channel.
func SwitchRefusalError(appName, oldChannel, newChannel string) error {
	return fmt.Errorf("%s is installed through channel %q; run 'devex uninstall --app %q' first, then install it with --channel %s",
		appName, oldChannel, appName, newChannel)
}

// CheckRefusedChannelSwitch returns SwitchRefusalError if installing app would
// switch away from a different channel recorded in repo.
func CheckRefusedChannelSwitch(repo types.Repository, app types.CrossPlatformApp) error {
	if repo == nil {
		return nil
	}
	newChannel := strings.TrimSpace(app.SelectedChannel())
	if newChannel == "" {
		return nil
	}
	oldChannel := InstalledChannelForApp(repo, app)
	if oldChannel == "" || strings.EqualFold(oldChannel, newChannel) {
		return nil
	}
	return SwitchRefusalError(app.Name, oldChannel, newChannel)
}

// CheckRefusedChannelSwitches checks every app in apps and returns an error if
// any would switch away from its recorded channel.
func CheckRefusedChannelSwitches(repo types.Repository, apps []types.CrossPlatformApp) error {
	if repo == nil {
		return nil
	}
	var errs []string
	for _, app := range apps {
		if err := CheckRefusedChannelSwitch(repo, app); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) == 1 {
		return fmt.Errorf("%s", errs[0])
	}
	if len(errs) > 1 {
		return fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return nil
}

func lookupAppChannel(app types.CrossPlatformApp, appChannels map[string]string) (string, bool) {
	if len(appChannels) == 0 {
		return "", false
	}
	normalized := make(map[string]string, len(appChannels))
	for k, v := range appChannels {
		key := normalizeAppKey(k)
		val := strings.TrimSpace(v)
		if key != "" && val != "" {
			normalized[key] = val
		}
	}
	for _, key := range appChannelKeys(app) {
		if ch, ok := normalized[key]; ok {
			return ch, true
		}
	}
	return "", false
}

func appChannelKeys(app types.CrossPlatformApp) []string {
	name := normalizeAppKey(app.Name)
	keys := []string{name, strings.ReplaceAll(name, " ", "-")}
	cmd := strings.TrimSpace(app.SelectedOption().InstallCommand())
	if cmd != "" && !strings.ContainsAny(cmd, " \t") {
		keys = append(keys, normalizeAppKey(cmd))
	}
	return keys
}

func normalizeAppKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
