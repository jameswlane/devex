package agentapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Error carries stable machine semantics without leaking underlying config values.
type Error struct {
	Category  string `json:"category"`
	Retryable bool   `json:"retryable"`
	Message   string `json:"message"`
	cause     error
}

func (e *Error) Error() string { return e.Message }
func (e *Error) Unwrap() error { return e.cause }
func APIError(err error) *Error {
	if err == nil {
		return nil
	}
	var api *Error
	if errors.As(err, &api) {
		return api
	}
	category := "invalid_request"
	if errors.Is(err, context.Canceled) {
		category = "cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		category = "deadline_exceeded"
	}
	return &Error{Category: category, Message: category, cause: err}
}

// yamlMismatch and yamlUndecodable match the value YAML quotes in a type error,
// as in "cannot unmarshal !!str `sk-1234...` into []string", where it is at most
// 10 bytes, and "cannot decode !!str `sk-12345678` as a !!int". The value can
// itself hold backticks and line breaks. yamlQuoteHint matches the scalar value
// quoted by DevEx's string-list decoder ("quote %q if it is meant as text").
var (
	yamlMismatch    = regexp.MustCompile("(?s)(cannot unmarshal [^`\n]*) `.{0,10}` into ")
	yamlUndecodable = regexp.MustCompile("(?s)(cannot decode [^`\n]*) `.*` as a ")
	yamlQuoteHint   = regexp.MustCompile(`(?s): quote "(?:[^"\\]|\\.)*" if it is meant as text`)
)

// WithoutYAMLValues removes configured values from the YAML type errors in
// message.
func WithoutYAMLValues(message string) string {
	message = yamlMismatch.ReplaceAllString(message, "$1 into ")
	message = yamlUndecodable.ReplaceAllString(message, "$1 as a ")
	return yamlQuoteHint.ReplaceAllString(message, ": quote non-string values")
}

// ConfigError marks an error from loading or validating configuration as safe
// to show, so APIError keeps its message instead of hiding it. The message
// names files by their full path: the CLI shows it, the MCP server shortens it.
func ConfigError(err error) error {
	return showable("invalid_config", err)
}

// showable types err under category with its own message, without the excerpts
// of configured values. Typed, cancelled and timed-out errors are returned
// unchanged.
func showable(category string, err error) error {
	var api *Error
	if err == nil || errors.As(err, &api) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &Error{Category: category, Message: WithoutYAMLValues(err.Error()), cause: err}
}

type PlanRequest struct {
	// FreshSystem includes dependencies even when already installed on this computer.
	FreshSystem bool
	Names       []string
	Categories  []string
	Channel     string
	// AppChannels overrides channels: while evaluating answers to prompts.
	AppChannels map[string]string
	// Backends overrides backends: in the same way. types.BackendNone leaves
	// Docker Desktop out.
	Backends map[string]string
	// WithoutHomebrew leaves out what needs a Homebrew that isn't there.
	WithoutHomebrew     bool
	Choices             []channels.ConflictChoice
	Candidate           *channels.Candidate
	RecordedChannel     func(types.CrossPlatformApp) string
	Repo                types.Repository
	RefuseChannelSwitch bool
	// SkipChannels returns the selected applications with their default
	// channels, for callers such as maintenance that resolve each app's
	// channel themselves.
	SkipChannels bool
}

// PlanChannel describes one available install channel for an application on the
// current platform.
type PlanChannel struct {
	Name     string `json:"name" yaml:"name"`
	Official bool   `json:"official" yaml:"official"`
	Default  bool   `json:"default,omitempty" yaml:"default,omitempty"`
}

func availablePlanChannels(app types.CrossPlatformApp) []PlanChannel {
	return planChannels(app, false)
}

func planChannels(app types.CrossPlatformApp, forChoice bool) []PlanChannel {
	all := app.Channels()
	if len(all) == 0 {
		return nil
	}
	out := make([]PlanChannel, 0, len(all))
	for _, ch := range all {
		if !ch.Available || (forChoice && !channels.CanSaveChannel(ch.InstallMethod)) {
			continue
		}
		out = append(out, PlanChannel{
			Name:     ch.Name,
			Official: ch.Official,
			Default:  ch.Default,
		})
	}
	return out
}

func planChannelPreferences(r PlanRequest) channels.Preferences {
	prefs := channels.PreferencesFromViper()
	if r.Candidate != nil {
		// --channel and DEVEX_CHANNEL still apply to the saved file.
		runChannel := prefs.Channel
		prefs = r.Candidate.Preferences
		prefs.Channel = runChannel
	}
	prefs.AppChannels = maps.Clone(prefs.AppChannels)
	if len(r.AppChannels) > 0 && prefs.AppChannels == nil {
		prefs.AppChannels = map[string]string{}
	}
	for name, ch := range r.AppChannels {
		prefs.AppChannels[normalizeInstallLookup(name)] = ch
	}
	for name, backend := range r.Backends {
		prefs = prefs.WithBackend(types.CrossPlatformApp{Name: name}, backend)
	}
	if ch := strings.TrimSpace(r.Channel); ch != "" {
		prefs.Channel = ch
	}
	return prefs
}

type Plan struct {
	Apps               []PlannedApp `json:"apps"`
	DependencyOrder    []string     `json:"dependency_order"`
	Warnings           []string     `json:"warnings"`
	OrganizationPolicy *PolicyRef   `json:"organization_policy,omitempty"`
}

// PolicyRef identifies the exact organization policy file used for a plan.
type PolicyRef struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version"`
	Source  string `json:"source"`
	SHA256  string `json:"sha256"`
	// ApprovalRequired means the plan installs only with a signed approval
	// of its digest (install --expect-plan <digest> --approval <file>).
	ApprovalRequired bool `json:"approval_required,omitempty"`
}
type PlannedApp struct {
	AlreadyInstalled bool          `json:"already_installed,omitempty"`
	InstalledChanges []string      `json:"installed_changes,omitempty"`
	Name             string        `json:"name"`
	Method           string        `json:"method"`
	Channel          string        `json:"channel,omitempty"`
	Channels         []PlanChannel `json:"channels,omitempty"`
	Backend          string        `json:"backend,omitempty"`
	Plugin           string        `json:"plugin"`
	Dependencies     []string      `json:"dependencies"`
	Effects          []string      `json:"effects"`
	Privileges       string        `json:"privileges"`
	UnknownEffects   bool          `json:"unknown_effects"`
}

// SelectionResult holds the applications selected for installation together
// with the merged settings and any skip notices emitted during filtering.
type SelectionResult struct {
	Apps     []types.CrossPlatformApp
	Settings config.CrossPlatformSettings
	Warnings []string
	// Homebrew is set when the plan needs a Homebrew that isn't there and that
	// nobody asked for by name.
	Homebrew  HomebrewNeed
	requested map[string]bool
}

// WithoutHomebrew returns the applications that are left without Homebrew, and
// the names of those that go with it.
func (r SelectionResult) WithoutHomebrew() (kept []types.CrossPlatformApp, dropped []string) {
	return r.Homebrew.WithoutHomebrew(r.Apps, func(name string) bool { return r.requested[normalizeInstallLookup(name)] })
}

// HeadlessSkipMessage formats the user-facing skip notice emitted when an
// application requiring a graphical desktop is skipped on a headless Linux host.
func HeadlessSkipMessage(appName string) string {
	return fmt.Sprintf("Skipped %s: needs a graphical desktop, and none was found (no DISPLAY/WAYLAND_DISPLAY session and no installed X11/Wayland sessions)", appName)
}

func headlessLinux() bool {
	return types.CatalogOS() == "linux" && platform.IsHeadless()
}

func filterHeadlessApplications(apps []types.CrossPlatformApp) ([]types.CrossPlatformApp, []string) {
	if !headlessLinux() {
		return apps, nil
	}
	filtered := make([]types.CrossPlatformApp, 0, len(apps))
	var warnings []string
	for _, app := range apps {
		if app.RequiresGraphicalDesktop() {
			warnings = append(warnings, HeadlessSkipMessage(app.Name))
			continue
		}
		filtered = append(filtered, app)
	}
	return filtered, warnings
}

// selectExpanded is the shared CLI install execution and
// planning selection policy: the requested applications filtered for the
// current OS and desktop environment, plus the sandbox prerequisites declared
// by the remaining applications and the missing catalog dependencies.
func selectExpanded(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest, omit map[string]bool) (SelectionResult, error) {
	apps, s, osWarnings, err := selectRequestedApplications(ctx, s, r, skipUnsupported)
	if err != nil {
		return SelectionResult{Settings: s}, err
	}
	filtered, headlessWarnings := filterHeadlessApplications(apps)
	if len(omit) > 0 {
		filtered = slices.DeleteFunc(filtered, func(app types.CrossPlatformApp) bool { return omit[normalizeInstallLookup(app.Name)] })
	}
	homebrewIndex := slices.IndexFunc(filtered, func(app types.CrossPlatformApp) bool { return homebrew.IsApp(app.Name) })
	if homebrewIndex >= 0 && !r.SkipChannels && (r.FreshSystem || !homebrew.Present()) {
		if reason := homebrew.Problem(); reason != "" {
			return SelectionResult{Settings: s}, &Error{Category: "invalid_request", Message: "DevEx can't install Homebrew here: " + reason}
		}
	}
	// Dependencies expand first, so an agent installed as a dependency also
	// gets its sandbox prerequisites. Both expansions skip graphical apps on
	// headless Linux hosts before resolving or visiting them.
	prereqPrefs := r.dependencyPreferences()
	withDependencies, depWarnings, err := expandDependencies(ctx, filtered, s, prereqPrefs, r)
	if err != nil {
		return SelectionResult{Settings: s}, &Error{Category: "invalid_request", Message: err.Error(), cause: err}
	}
	prereqWarnings := depWarnings
	// Prerequisites go first; order everything after its dependencies and
	// sandbox prerequisites again, adding what the added apps need, until
	// nothing new is added. Each round only grows the list, so it ends.
	expanded := withDependencies
	for {
		withPrerequisites, skipped, err := expandSandboxPrerequisites(expanded, s, prereqPrefs, r.Repo)
		if err != nil {
			return SelectionResult{Settings: s}, &Error{Category: "invalid_request", Message: err.Error(), cause: err}
		}
		prereqWarnings = append(prereqWarnings, skipped...)
		ordered, skippedDeps, err := expandDependencies(ctx, withPrerequisites, s, prereqPrefs, r)
		if err != nil {
			return SelectionResult{Settings: s}, &Error{Category: "invalid_request", Message: err.Error(), cause: err}
		}
		prereqWarnings = append(prereqWarnings, skippedDeps...)
		grew := len(ordered) > len(expanded)
		expanded = ordered
		if !grew {
			break
		}
	}
	warnings := uniqueWarnings(osWarnings, headlessWarnings, prereqWarnings)
	requested := make(map[string]bool, len(filtered))
	for _, app := range filtered {
		requested[normalizeInstallLookup(app.Name)] = true
	}
	if !r.SkipChannels && r.RecordedChannel == nil {
		warnings = append(warnings, stackNotes(expanded, requested, planChannelPreferences(r), prereqPrefs)...)
	}
	var need HomebrewNeed
	if !r.SkipChannels && !requested[normalizeInstallLookup(homebrew.App)] {
		need = HomebrewNeedOf(expanded, r.Repo)
		if r.WithoutHomebrew && len(need.Apps) > 0 {
			expanded, _ = need.WithoutHomebrew(expanded, func(name string) bool { return requested[normalizeInstallLookup(name)] })
			need = HomebrewNeed{}
		}
	}
	return SelectionResult{
		Apps:      expanded,
		Settings:  s,
		Warnings:  warnings,
		Homebrew:  need,
		requested: requested,
	}, nil
}

func uniqueWarnings(groups ...[]string) []string {
	warnings := []string{}
	for _, warning := range slices.Concat(groups...) {
		if !slices.Contains(warnings, warning) {
			warnings = append(warnings, warning)
		}
	}
	return warnings
}

// stackNotes says, for every app in the plan, when the stack's provider for
// its role has no option for it here so stack.default placed it. Requested
// apps resolved with rootPrefs; dependencies and prerequisites with
// addedPrefs, as expansion resolved them.
func stackNotes(planned []types.CrossPlatformApp, isRequested map[string]bool, rootPrefs, addedPrefs channels.Preferences) []string {
	var notes []string
	for _, app := range planned {
		prefs := addedPrefs
		if isRequested[normalizeInstallLookup(app.Name)] {
			prefs = rootPrefs
		}
		if note := channels.StackNote(app, prefs); note != "" {
			notes = append(notes, note)
		}
	}
	return notes
}

// SelectApplications is the shared CLI install execution and planning
// selection policy: the requested applications plus the sandbox prerequisites
// they declare for the current platform and their missing catalog dependencies.
func SelectApplications(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest) ([]types.CrossPlatformApp, config.CrossPlatformSettings, error) {
	result, err := SelectApplicationsWithWarnings(ctx, s, r)
	return result.Apps, result.Settings, err
}

// SelectRequestedApplications resolves only the requested applications, for
// operations such as update and upgrade that must not add install prerequisites.
func SelectRequestedApplications(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest) ([]types.CrossPlatformApp, config.CrossPlatformSettings, error) {
	apps, merged, _, err := selectRequestedApplications(ctx, s, r, requireSupported)
	return apps, merged, err
}

// RejectNullApplications returns an invalid_config error when the loaded
// configuration declares an "applications:" key with no value.
func RejectNullApplications() error {
	if viper.IsSet("applications") || !slices.Contains(viper.AllKeys(), "applications") {
		return nil
	}
	return &Error{
		Category: "invalid_config",
		Message:  fmt.Sprintf("config file %q has an \"applications:\" key with no value; add a list, use \"applications: []\" to select nothing, or remove the key to use the catalog defaults", viper.ConfigFileUsed()),
	}
}

// rejectMissingApplications returns the error for installing the list of a
// config file that has none. A typo or missing key in an explicit config file
// must not fall back to installing the catalog defaults. A "config" key inside
// the standard config.yaml names a file that was never loaded.
func rejectMissingApplications() error {
	if viper.IsSet("applications") {
		return nil
	}
	if cfg := viper.GetString("config"); cfg != "" && cfg == viper.ConfigFileUsed() {
		return &Error{
			Category: "invalid_config",
			Message:  fmt.Sprintf("config file %q has no applications list: the \"applications:\" key is missing, misspelled or has no value; add the list, or select applications by name or with --categories", cfg),
		}
	}
	return RejectNullApplications()
}

func selectRequestedApplications(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest, mode selectionMode) ([]types.CrossPlatformApp, config.CrossPlatformSettings, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, s, nil, err
	}
	if len(r.Names) > 0 && len(r.Categories) > 0 {
		return nil, s, nil, &Error{Category: "invalid_request", Message: "cannot combine applications and categories"}
	}
	configured, merged, present, err := ConfiguredApplications(ctx, s)
	if err != nil {
		return nil, s, nil, err
	}
	s = merged
	var apps []types.CrossPlatformApp
	var warnings []string
	switch {
	case len(r.Names) > 0:
		apps, warnings, err = resolveAppsByName(s, r.Names, mode)
	case len(r.Categories) > 0:
		apps, err = resolveAppsByCategory(s, r.Categories, mode)
		if listed := len(apps); mode == skipUnsupported && !r.SkipChannels && !homebrew.Present() {
			// A category names no application. Homebrew comes back for what needs it, after a question.
			apps = slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool { return homebrew.IsApp(app.Name) })
			if len(apps) < listed {
				warnings = append(warnings, "Homebrew isn't installed with a category. To install it, run 'devex install homebrew'.")
			}
		}
	case present:
		apps = configured
	default:
		if err := rejectMissingApplications(); err != nil {
			return nil, s, nil, err
		}
		apps = s.GetDefaultApps()
	}
	if err != nil {
		return nil, s, nil, err
	}
	selected := apps[:0]
	for _, app := range apps {
		if reason := unknownPlatformReason(app); reason != "" {
			if mode == requireSupported {
				return nil, s, nil, &Error{Category: "unsupported_platform", Message: reason}
			}
			warnings = append(warnings, "Skipped "+reason)
			continue
		}
		selected = append(selected, app)
	}
	apps = selected
	if len(apps) == 0 && len(warnings) == 0 && !present {
		return nil, s, nil, &Error{Category: "not_found", Message: "no applications matched the install request"}
	}
	if r.SkipChannels {
		return apps, s, warnings, nil
	}
	var resolved []types.CrossPlatformApp
	if r.RecordedChannel != nil {
		resolved, err = channels.ResolveAll(apps, planChannelPreferences(r), r.RecordedChannel)
	} else {
		var installedLookup func(types.CrossPlatformApp) string
		if r.Repo != nil {
			installedLookup = func(app types.CrossPlatformApp) string {
				return channels.InstalledChannelForApp(r.Repo, app)
			}
		}
		resolved, err = channels.ResolveAllForInstall(apps, planChannelPreferences(r), installedLookup)
	}
	if err != nil {
		return nil, s, nil, &Error{Category: "invalid_request", Message: err.Error(), cause: err}
	}
	return resolved, s, warnings, nil
}

// expandSandboxPrerequisites puts the current-platform sandbox_prerequisites
// of the selected apps first, in declaration order and deduplicated, followed by
// the remaining apps in their selected order. Prerequisites are filtered to
// catalog applications supported on this platform; on headless Linux hosts,
// unrequested prerequisites that require a graphical desktop are skipped with
// a warning before channel resolution. The order depends only on the set of
// selected apps' declarations, so resolving the expanded names again (as MCP
// confirmation does) yields the same roots in the same order.
func expandSandboxPrerequisites(apps []types.CrossPlatformApp, settings config.CrossPlatformSettings, prereqPrefs channels.Preferences, repo types.Repository) ([]types.CrossPlatformApp, []string, error) {
	if len(apps) == 0 {
		return apps, nil, nil
	}
	catalog := make(map[string]types.CrossPlatformApp)
	for _, app := range settings.GetAllApps() {
		catalog[normalizeInstallLookup(app.Name)] = app
	}
	// A prerequisite the user also asked for keeps the channel chosen for it.
	selected := make(map[string]types.CrossPlatformApp, len(apps))
	for _, app := range apps {
		selected[normalizeInstallLookup(app.Name)] = app
	}
	headless := headlessLinux()
	var (
		prerequisites []types.CrossPlatformApp
		warnings      []string
		failures      []error
	)
	isPrerequisite := map[string]bool{}
	for _, app := range apps {
		appKey := normalizeInstallLookup(app.Name)
		for _, name := range app.SelectedOption().SandboxPrerequisites {
			key := normalizeInstallLookup(name)
			if key == "" || key == appKey || isPrerequisite[key] {
				continue
			}
			prerequisite, ok := catalog[key]
			if !ok || !prerequisite.IsSupported() {
				if reason := unknownPlatformReason(prerequisite); ok && reason != "" {
					warnings = append(warnings, "Skipped "+reason)
				}
				continue
			}
			if chosen, requested := selected[key]; requested {
				prerequisite = chosen
			} else {
				if headless && prerequisite.RequiresGraphicalDesktop() {
					warnings = append(warnings, HeadlessSkipMessage(prerequisite.Name))
					continue
				}
				resolved, _, err := channels.ResolveForInstall(prerequisite, prereqPrefs, channels.InstalledChannelForApp(repo, prerequisite))
				if err != nil {
					failures = append(failures, fmt.Errorf("sandbox prerequisite of %s: %w", app.Name, err))
					continue
				}
				prerequisite = resolved
			}
			isPrerequisite[key] = true
			prerequisites = append(prerequisites, prerequisite)
		}
	}
	if len(failures) > 0 {
		return nil, nil, errors.Join(failures...)
	}
	if len(prerequisites) == 0 {
		return apps, warnings, nil
	}
	expanded := append([]types.CrossPlatformApp(nil), prerequisites...)
	emitted := map[string]bool{}
	for _, app := range apps {
		key := normalizeInstallLookup(app.Name)
		if isPrerequisite[key] || emitted[key] {
			continue
		}
		emitted[key] = true
		expanded = append(expanded, app)
	}
	return expanded, warnings, nil
}

// PlanInstall has no installer, executor, filesystem writer, or network dependency.
// Plugin and script effects are deliberately unknown until plugins support describe.
func PlanInstall(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest) (Plan, error) {
	selection, err := SelectApplicationsWithWarnings(ctx, s, r)
	if err != nil {
		return Plan{Apps: []PlannedApp{}, DependencyOrder: []string{}, Warnings: []string{}}, APIError(err)
	}
	plan, err := planSelection(ctx, selection)
	if err == nil {
		plan.Warnings = append(plan.Warnings, r.droppedApps(selection)...)
	}
	return plan, err
}

// CheckOrgPolicy loads the active organization policy and validates every
// selected application and referenced plugin settings block against it.
func CheckOrgPolicy(ctx context.Context, selection SelectionResult) (*security.OrgPolicy, error) {
	orgPolicy, err := security.LoadOrgPolicy(selection.Settings.HomeDir)
	if err != nil {
		return nil, &Error{Category: "policy_denied", Message: err.Error(), cause: err}
	}
	if orgPolicy == nil {
		return nil, nil
	}
	var violations []string
	checkedPluginSettings := map[string]bool{}
	for _, app := range selection.Apps {
		if err := ctx.Err(); err != nil {
			return orgPolicy, APIError(err)
		}
		if err := orgPolicy.CheckApp(ctx, app); err != nil {
			violations = append(violations, err.Error())
		} else if err := checkAppDownloads(ctx, orgPolicy, app, selection.Apps); err != nil {
			violations = append(violations, err.Error())
		}
		opt := app.SelectedOption()
		pluginName := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		if pluginName != "" && !checkedPluginSettings[pluginName] {
			checkedPluginSettings[pluginName] = true
			if err := orgPolicy.CheckPluginSettings(ctx, pluginName, effectiveSettingsForPlugin(selection.Settings.Plugins, pluginName)); err != nil {
				violations = append(violations, err.Error())
			}
		}
	}
	if len(violations) > 0 {
		err := fmt.Errorf("organization policy denied installation:\n%s", strings.Join(violations, "\n"))
		return orgPolicy, &Error{Category: "policy_denied", Message: err.Error(), cause: err}
	}
	return orgPolicy, nil
}

// UnknownEffectsWarning marks a plan made without asking any plugin.
const UnknownEffectsWarning = "Plugin effects and required privileges are unknown; no plugins or hooks were executed."

// checkAppDownloads refuses app when its plugin says that installing it here
// downloads a built-in URL the policy denies. An app that something else in
// the plan prepares for is left to the check right before it installs: only
// then does the plugin see what the earlier step installed, such as mise.
func checkAppDownloads(ctx context.Context, orgPolicy *security.OrgPolicy, app types.CrossPlatformApp, planned []types.CrossPlatformApp) error {
	plugins := security.PlanDescriber()
	opt := app.SelectedOption()
	if plugins == nil || !orgPolicy.HasSourceRules() || len(opt.Hooks.PreInstall) > 0 {
		return nil
	}
	needs := map[string]bool{}
	for _, name := range slices.Concat(app.DependencyApps, app.DependsOn, opt.DependsOn) {
		needs[normalizeInstallLookup(name)] = true
	}
	if slices.ContainsFunc(planned, func(other types.CrossPlatformApp) bool { return needs[normalizeInstallLookup(other.Name)] }) {
		return nil
	}
	plugin, req, err := installers.InstallRequest(app, func(pluginName, _ string) (sdk.PluginMetadata, error) {
		return plugins.InstalledPlugins(ctx)[pluginName], nil
	})
	if err != nil || plugin == "" {
		return nil //nolint:nilerr // the install itself reports a section it can't send
	}
	return orgPolicy.CheckPlannedDownloads(ctx, plugin, req, sdk.PluginRunOptions{})
}

// planSelection plans an existing selection. Selection reads host state
// (binaries on PATH, tracked apps, the graphical session), so a caller that
// also executes the selection plans it here instead of selecting again (#811).
func planSelection(ctx context.Context, selection SelectionResult) (Plan, error) {
	result := Plan{Apps: []PlannedApp{}, DependencyOrder: []string{}, Warnings: []string{}}
	apps := selection.Apps
	s := selection.Settings
	if len(selection.Warnings) > 0 {
		result.Warnings = append(result.Warnings, selection.Warnings...)
	}
	if err := config.RequireValidConfig(ctx, s); err != nil {
		return result, APIError(ConfigError(err))
	}
	orgPolicy, err := CheckOrgPolicy(ctx, selection)
	if orgPolicy != nil {
		result.OrganizationPolicy = &PolicyRef{Name: orgPolicy.Name, Version: orgPolicy.Version, Source: orgPolicy.Source, SHA256: orgPolicy.SHA256, ApprovalRequired: orgPolicy.ApprovalRequired()}
	}
	if err != nil {
		return result, err
	}
	// The selection already holds every dependency that will install, so the
	// plan orders only those; missing or present dependencies stay listed in
	// each app's dependencies.
	byName := make(map[string]types.CrossPlatformApp, len(apps))
	for _, app := range apps {
		byName[normalizeInstallLookup(app.Name)] = app
	}
	visited := map[string]bool{}
	var visit func(types.CrossPlatformApp) error
	visit = func(app types.CrossPlatformApp) error {
		if err := ctx.Err(); err != nil {
			return APIError(err)
		}
		key := normalizeInstallLookup(app.Name)
		if visited[key] {
			return nil
		}
		visited[key] = true
		opt := app.SelectedOption()
		pluginName := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		effectivePluginSettings := effectiveSettingsForPlugin(s.Plugins, pluginName)
		deps := append([]string{}, opt.DependsOn...)
		for _, name := range app.DependencyApps {
			if dependency, ok := byName[normalizeInstallLookup(name)]; ok {
				if err := visit(dependency); err != nil {
					return err
				}
			}
		}
		effects := []string{}
		if opt.Provider != types.InstallMethodConfig {
			effects = append(effects, "package_install")
		}
		if len(opt.Hooks.PreInstall) > 0 {
			effects = append(effects, "pre_install_hooks")
		}
		if len(opt.Hooks.PostInstall) > 0 {
			effects = append(effects, "post_install_hooks")
		}
		if len(opt.ConfigFiles) > 0 {
			effects = append(effects, "configuration_files")
		}
		if len(opt.Themes) > 0 {
			effects = append(effects, "themes")
		}
		if len(opt.CleanupFiles()) > 0 {
			effects = append(effects, "cleanup_files")
		}
		if hasPackageSources(ctx, s.PluginSchemas, pluginName, opt.Config, effectivePluginSettings) {
			effects = append(effects, "package_sources")
		}
		for i, dep := range deps {
			if slices.ContainsFunc(apps, func(planned types.CrossPlatformApp) bool { return planned.Name == dep }) {
				continue
			}
			if strings.Contains(dep, "://") || strings.ContainsAny(dep, " \t\n$=?#\\") {
				deps[i] = "[redacted]"
			}
		}
		result.Apps = append(result.Apps, PlannedApp{
			Name:           app.Name,
			Method:         opt.Provider,
			Channel:        app.SelectedChannel(),
			Channels:       availablePlanChannels(app),
			Backend:        app.Backend,
			Plugin:         pluginName,
			Dependencies:   deps,
			Effects:        effects,
			Privileges:     "unknown",
			UnknownEffects: true,
		})
		result.DependencyOrder = append(result.DependencyOrder, app.Name)
		if config.ClassifyInstallMethod(opt.Provider) != config.MethodSupported {
			result.Warnings = append(result.Warnings, "unsupported install method")
		}
		return nil
	}
	for _, app := range apps {
		if err := visit(app); err != nil {
			return result, APIError(err)
		}
	}
	if len(apps) > 0 {
		result.Warnings = append(result.Warnings, UnknownEffectsWarning)
	}
	return result, nil
}

type EffectiveApp struct {
	Name    string `json:"name"`
	Method  string `json:"method"`
	Default bool   `json:"default"`
}
type EffectiveConfig struct {
	Applications      []EffectiveApp `json:"applications"`
	Precedence        []string       `json:"precedence"`
	ApplicationSource string         `json:"application_source"`
}

// Effective returns only explicitly allowlisted fields; scripts, URLs, env and paths are absent.
func Effective(ctx context.Context, s config.CrossPlatformSettings) (EffectiveConfig, error) {
	result := EffectiveConfig{Applications: []EffectiveApp{}, Precedence: []string{"flags", "environment", "config", "defaults"}, ApplicationSource: "configuration_tiers"}
	if err := ctx.Err(); err != nil {
		return result, APIError(err)
	}
	_, merged, present, err := ConfiguredApplications(ctx, s)
	if err != nil {
		return result, APIError(err)
	}
	if present {
		result.ApplicationSource = "applications_override"
	}
	for _, app := range merged.GetAllApps() {
		if err := ctx.Err(); err != nil {
			return result, APIError(err)
		}
		opt := app.SelectedOption()
		result.Applications = append(result.Applications, EffectiveApp{Name: app.Name, Method: opt.Provider, Default: app.Default})
	}
	return result, nil
}

type providerSourceChecker interface {
	HasSources(ctx context.Context, plugin string, item, settings map[string]any) (hasSources, checked bool)
}

func hasPackageSources(ctx context.Context, checker config.PluginSchemaChecker, pluginName string, itemConfig, effectiveSettings map[string]any) bool {
	if sc, ok := checker.(providerSourceChecker); ok && pluginName != "" {
		if has, checked := sc.HasSources(ctx, pluginName, itemConfig, effectiveSettings); checked {
			return has
		}
	}
	return types.MapHasSources(itemConfig) || types.MapHasSources(effectiveSettings)
}

func effectiveSettingsForPlugin(plugins map[string]map[string]any, pluginName string) map[string]any {
	if pluginName == "" || len(plugins) == 0 {
		return nil
	}
	block := plugins[pluginName]
	if pluginschema.Disabled(block) {
		return nil
	}
	return pluginschema.ProviderSettings(block)
}
