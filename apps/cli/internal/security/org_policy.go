package security

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"gopkg.in/yaml.v3"
)

// SystemOrgPolicyPath is the administrator-managed policy location.
var SystemOrgPolicyPath = "/etc/devex/policy.yaml"

var cachedOrgPolicy struct {
	sync.Mutex
	loaded  bool
	homeDir string
	policy  *OrgPolicy
	err     error
}

// PolicyRules contains glob or URL-prefix allow and deny rules.
type PolicyRules struct {
	Allow []string `yaml:"allow,omitempty" json:"allow"`
	Deny  []string `yaml:"deny,omitempty" json:"deny"`
}

// OrgPrivilegePolicy limits the privilege scope an installation may request.
type OrgPrivilegePolicy struct {
	MaxScope string `yaml:"max_scope,omitempty" json:"max_scope"`
}

// OrgSecurityPolicy sets the organization command-security floor.
type OrgSecurityPolicy struct {
	MinimumLevel       string   `yaml:"minimum_level,omitempty" json:"minimum_level"`
	AllowUserOverrides bool     `yaml:"allow_user_overrides" json:"allow_user_overrides"`
	DenyCommands       []string `yaml:"deny_commands,omitempty" json:"deny_commands"`
}

// OrgPolicy is the single organization policy applied to an operation.
type OrgPolicy struct {
	Version        string             `yaml:"version" json:"version"`
	Name           string             `yaml:"name,omitempty" json:"name,omitempty"`
	Applications   PolicyRules        `yaml:"applications,omitempty" json:"applications"`
	InstallMethods PolicyRules        `yaml:"install_methods,omitempty" json:"install_methods"`
	Plugins        PolicyRules        `yaml:"plugins,omitempty" json:"plugins"`
	Sources        PolicyRules        `yaml:"sources,omitempty" json:"sources"`
	Privilege      OrgPrivilegePolicy `yaml:"privilege,omitempty" json:"privilege"`
	Security       OrgSecurityPolicy  `yaml:"security,omitempty" json:"security"`
	Approval       OrgApprovalPolicy  `yaml:"approval,omitempty" json:"approval"`
	Source         string             `yaml:"-" json:"source"`
	SHA256         string             `yaml:"-" json:"sha256"`
}

type rawOrgPolicy struct {
	Version        string             `yaml:"version"`
	Name           string             `yaml:"name"`
	Applications   PolicyRules        `yaml:"applications"`
	InstallMethods PolicyRules        `yaml:"install_methods"`
	Plugins        PolicyRules        `yaml:"plugins"`
	Sources        PolicyRules        `yaml:"sources"`
	Privilege      OrgPrivilegePolicy `yaml:"privilege"`
	Approval       OrgApprovalPolicy  `yaml:"approval"`
	Security       struct {
		MinimumLevel       string   `yaml:"minimum_level"`
		AllowUserOverrides *bool    `yaml:"allow_user_overrides"`
		DenyCommands       []string `yaml:"deny_commands"`
	} `yaml:"security"`
}

// PolicyViolationError identifies the organization rule that rejected a subject.
type PolicyViolationError struct {
	PolicyName    string
	PolicyVersion string
	Rule          string
	Subject       string
	// Application is the application whose install method, plugin, source or
	// hook was denied. It is empty when Subject is the application itself or
	// no application is involved.
	Application string
}

func (e *PolicyViolationError) Error() string {
	name := e.PolicyName
	if name == "" {
		name = "organization"
	}
	subject := fmt.Sprintf("%q", e.Subject)
	if e.Application != "" {
		subject += fmt.Sprintf(" for application %q", e.Application)
	}
	return fmt.Sprintf("organization policy %s %s denied %s by %s; contact your administrator or run 'devex policy show'", name, e.PolicyVersion, subject, e.Rule)
}

// forApplication names the application a denial of its installation
// definition belongs to.
func forApplication(name string, err error) error {
	if err == nil || name == "" {
		return err
	}
	var violation *PolicyViolationError
	if errors.As(err, &violation) {
		named := *violation
		named.Application = name
		return &named
	}
	// %s, not %q: redaction of sensitive answers matches the raw text.
	return fmt.Errorf("application %s: %w", name, err)
}

// DisplayName returns a useful name when the optional policy name is omitted.
func (p *OrgPolicy) DisplayName() string {
	if p.Name == "" {
		return "organization"
	}
	return p.Name
}

// TeamConfigDir returns the team configuration directory for a home directory.
func TeamConfigDir(homeDir string) string {
	if teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR"); teamDir != "" {
		return teamDir
	}
	return filepath.Join(devexpaths.ForHome(homeDir).Config, "team")
}

// LoadOrgPolicy loads the system policy, or the team policy when no system file exists.
func LoadOrgPolicy(homeDir string) (*OrgPolicy, error) {
	candidates := []string{SystemOrgPolicyPath, filepath.Join(TeamConfigDir(homeDir), "policy.yaml")}
	for _, candidate := range candidates {
		_, err := os.Stat(candidate)
		if errorsIsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("load organization policy %s: %w", candidate, err)
		}
		return loadOrgPolicyFile(candidate)
	}
	return nil, nil
}

// LoadOrgPolicyCached loads the process-wide plugin policy once. Tests must call
// ResetOrgPolicyCache before changing the policy file or its locations.
func LoadOrgPolicyCached(homeDir string) (*OrgPolicy, error) {
	cachedOrgPolicy.Lock()
	defer cachedOrgPolicy.Unlock()
	if cachedOrgPolicy.loaded && cachedOrgPolicy.homeDir == homeDir {
		return cachedOrgPolicy.policy, cachedOrgPolicy.err
	}
	cachedOrgPolicy.loaded = true
	cachedOrgPolicy.homeDir = homeDir
	cachedOrgPolicy.policy, cachedOrgPolicy.err = LoadOrgPolicy(homeDir)
	return cachedOrgPolicy.policy, cachedOrgPolicy.err
}

// PluginFilter returns a plugin manager filter that rejects plugins the
// organization policy denies, and every plugin when the policy cannot load.
func PluginFilter(homeDir string) func(pluginName string) error {
	return func(pluginName string) error {
		policy, err := LoadOrgPolicyCached(homeDir)
		if err != nil {
			return err
		}
		return policy.CheckPlugin(pluginName)
	}
}

// ResetOrgPolicyCache clears the process-wide plugin policy cache.
func ResetOrgPolicyCache() {
	cachedOrgPolicy.Lock()
	defer cachedOrgPolicy.Unlock()
	cachedOrgPolicy.loaded = false
	cachedOrgPolicy.homeDir = ""
	cachedOrgPolicy.policy = nil
	cachedOrgPolicy.err = nil
}

func errorsIsNotExist(err error) bool {
	return err != nil && os.IsNotExist(err)
}

func loadOrgPolicyFile(path string) (*OrgPolicy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("load organization policy %s: %w", path, err)
	}
	var raw rawOrgPolicy
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&raw); err != nil {
		return nil, fmt.Errorf("invalid organization policy %s: %w", path, err)
	}
	if err := ensureYAMLEnd(decoder); err != nil {
		return nil, fmt.Errorf("invalid organization policy %s: %w", path, err)
	}
	allowOverrides := true
	if raw.Security.AllowUserOverrides != nil {
		allowOverrides = *raw.Security.AllowUserOverrides
	}
	policy := &OrgPolicy{
		Version: raw.Version, Name: raw.Name,
		Applications: raw.Applications, InstallMethods: raw.InstallMethods,
		Plugins: raw.Plugins, Sources: raw.Sources, Privilege: raw.Privilege, Approval: raw.Approval,
		Security: OrgSecurityPolicy{MinimumLevel: raw.Security.MinimumLevel, AllowUserOverrides: allowOverrides, DenyCommands: raw.Security.DenyCommands},
		Source:   path,
	}
	sum := sha256.Sum256(data)
	policy.SHA256 = hex.EncodeToString(sum[:])
	if policy.Privilege.MaxScope == "" {
		policy.Privilege.MaxScope = "system"
	}
	if err := policy.validate(); err != nil {
		return nil, fmt.Errorf("invalid organization policy %s: %w", path, err)
	}
	return policy, nil
}

func ensureYAMLEnd(decoder *yaml.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("multiple YAML documents are not supported")
		}
		return err
	}
	return nil
}

func (p *OrgPolicy) validate() error {
	if strings.TrimSpace(p.Version) == "" {
		return fmt.Errorf("version is required")
	}
	if p.Privilege.MaxScope != "user" && p.Privilege.MaxScope != "system" {
		return fmt.Errorf("privilege.max_scope must be user or system")
	}
	if _, err := parseSecurityLevel(p.Security.MinimumLevel); err != nil {
		return fmt.Errorf("security.minimum_level: %w", err)
	}
	for _, pattern := range p.Security.DenyCommands {
		if _, err := regexp.Compile(pattern); err != nil {
			return fmt.Errorf("security.deny_commands pattern %q: %w", pattern, err)
		}
	}
	if err := p.Approval.validate(); err != nil {
		return err
	}
	for _, rules := range []PolicyRules{p.Applications, p.InstallMethods, p.Plugins} {
		for _, pattern := range append(append([]string{}, rules.Allow...), rules.Deny...) {
			if _, err := path.Match(pattern, ""); err != nil {
				return fmt.Errorf("invalid glob %q: %w", pattern, err)
			}
		}
	}
	return nil
}

func parseSecurityLevel(level string) (SecurityLevel, error) {
	switch level {
	case "strict":
		return SecurityLevelStrict, nil
	case "moderate", "":
		return SecurityLevelModerate, nil
	case "permissive":
		return SecurityLevelPermissive, nil
	case "enterprise":
		return SecurityLevelEnterprise, nil
	default:
		return SecurityLevelModerate, fmt.Errorf("must be strict, moderate, permissive, or enterprise")
	}
}

func (p *OrgPolicy) violation(rule, subject string) error {
	return &PolicyViolationError{PolicyName: p.Name, PolicyVersion: p.Version, Rule: rule, Subject: subject}
}

// matchName compares names case-insensitively, like application lookup does.
func matchName(pattern, subject string) bool {
	matched, _ := path.Match(strings.ToLower(strings.TrimSpace(pattern)), strings.ToLower(strings.TrimSpace(subject)))
	return matched
}

func (p *OrgPolicy) checkRules(rules PolicyRules, rule, subject string) error {
	for _, pattern := range rules.Deny {
		if matchName(pattern, subject) {
			return p.violation(rule+".deny", subject)
		}
	}
	if len(rules.Allow) == 0 {
		return nil
	}
	for _, pattern := range rules.Allow {
		if matchName(pattern, subject) {
			return nil
		}
	}
	return p.violation(rule+".allow", subject)
}

// CheckPlugin rejects a plugin denied by name.
func (p *OrgPolicy) CheckPlugin(name string) error {
	if p == nil {
		return nil
	}
	return p.checkRules(p.Plugins, "plugins", name)
}

// CheckPluginSettings rejects a source in the effective settings block sent
// to a provider plugin when organization source policy denies it. Sources are
// the values the plugin's settings schema marks x-devex-source.
func (p *OrgPolicy) CheckPluginSettings(ctx context.Context, plugin string, settings any) error {
	if p == nil {
		return nil
	}
	return p.checkSection(ctx, plugin, sectionSettings, settings)
}

// CheckPluginItems checks the items of a request that runs command on plugin
// against the source rules, and with them the URLs the command fetches by
// itself. The command decides whether an operand is a source: Docker pulls the
// operand of `pull`, but `restart` takes a name.
func (p *OrgPolicy) CheckPluginItems(ctx context.Context, plugin, command string, items []json.RawMessage) error {
	if p == nil {
		return nil
	}
	if err := p.checkCommand(ctx, plugin, command); err != nil {
		return err
	}
	for _, item := range items {
		if err := p.checkItem(ctx, plugin, command, item); err != nil {
			return err
		}
	}
	return nil
}

// CheckHook rejects denied shell text and privilege exceeding max_scope.
func (p *OrgPolicy) CheckHook(shell string, scope sdk.OperationScope) error {
	if p == nil {
		return nil
	}
	for _, pattern := range p.Security.DenyCommands {
		if regexp.MustCompile(pattern).MatchString(shell) {
			return p.violation("security.deny_commands", shell)
		}
	}
	if scope == "" {
		scope = sdk.ScopeUser
	}
	if scope == sdk.ScopeSystem && p.Privilege.MaxScope == "user" {
		return p.violation("privilege.max_scope", string(scope))
	}
	return nil
}

// CheckApp rejects an application and its selected installation definition.
func (p *OrgPolicy) CheckApp(ctx context.Context, app types.CrossPlatformApp) error {
	if p == nil {
		return nil
	}
	return p.checkAppFor(ctx, app, sdk.CommandInstall)
}

// checkAppFor checks app for a request that sends its provider section with
// command. An empty command means that the request doesn't send the section.
func (p *OrgPolicy) checkAppFor(ctx context.Context, app types.CrossPlatformApp, command string) error {
	if err := p.checkRules(p.Applications, "applications", app.Name); err != nil {
		return err
	}
	return forApplication(app.Name, p.checkOption(ctx, app.Name, command, app.SelectedOption()))
}

// checkAppConfigBase checks app for a request that sends its provider section
// with command, and returns that section. It is empty for an inline template
// step that only has arguments.
func (p *OrgPolicy) checkAppConfigBase(ctx context.Context, app types.AppConfig, command string) (map[string]any, error) {
	cfg := app.ProviderConfig
	if app.InstallMethod == "script" {
		// Check the command that runs, whichever field holds it.
		if shell := cmp.Or(app.InstallCommand, strings.Join(app.Packages, " ")); shell != "" {
			cfg = map[string]any{"options": map[string]any{"command": shell}}
		}
	}
	if len(cfg) == 0 && app.InstallCommand != "" && app.InstallMethod == types.InstallMethodPlugin {
		// An inline template plugin step names its command only; it is the
		// provider section.
		cfg = types.ProviderConfig(nil, map[string]any{"command": app.InstallCommand})
	}
	if len(cfg) == 0 && app.InstallCommand != "" && providers.Policy(app.InstallMethod).Verb != "" {
		// `docker run postgres:16` installs the image it names.
		packages, err := p.commandPackages(app.InstallMethod, app.InstallCommand, command, app.Options)
		if err != nil {
			return nil, forApplication(app.Name, err)
		}
		if len(packages) > 0 {
			cfg = map[string]any{"packages": packages}
		}
	}
	err := p.checkAppFor(ctx, types.CrossPlatformApp{
		Name:        app.Name,
		DependsOn:   app.Dependencies,
		Conflicts:   app.Conflicts,
		ConfigFiles: app.ConfigFiles,
		Themes:      app.Themes,
		Hooks:       types.Hooks{PreInstall: app.PreInstall, PostInstall: app.PostInstall},
		Install: []types.InstallOption{{
			Provider:     app.InstallMethod,
			Scope:        app.InstallScope,
			SelfUpdating: app.SelfUpdating,
			Config:       cfg,
		}},
	}, command)
	return cfg, err
}

// CheckAppConfig applies application policy to the flat AppConfig shape.
func (p *OrgPolicy) CheckAppConfig(ctx context.Context, app types.AppConfig) error {
	if p == nil {
		return nil
	}
	cfg, err := p.checkAppConfigBase(ctx, app, sdk.CommandInstall)
	if err != nil {
		return err
	}
	if len(cfg) == 0 && app.InstallCommand != "" {
		// An inline template step for an installer sends its arguments as
		// a request: flags are settings and operands are items.
		args, err := types.SplitInstallCommand(app.InstallMethod, app.InstallCommand)
		if err != nil {
			return forApplication(app.Name, err)
		}
		return forApplication(app.Name, p.checkRequest(ctx, types.InstallPluginName(app.InstallMethod, ""), sdk.CommandInstall, args))
	}
	return nil
}

// CheckPlannedApp applies application policy to a planned template app step.
// It is CheckAppConfig, except that a step without a provider section is
// checked as the request it will send, not one rebuilt from InstallCommand.
func (p *OrgPolicy) CheckPlannedApp(ctx context.Context, app types.AppConfig, request PlannedRequest) error {
	if p == nil {
		return nil
	}
	sectionCommand := request.Command
	if !request.SendsSection {
		sectionCommand = ""
	}
	cfg, err := p.checkAppConfigBase(ctx, app, sectionCommand)
	if err != nil || types.InstallsWithoutPlugin(app.InstallMethod) {
		// Such a step sends no request.
		return err
	}
	if len(cfg) == 0 {
		return forApplication(app.Name, p.checkRequest(ctx, request.Plugin, request.Command, request.Args))
	}
	if request.SendsSection && request.CatalogArgs {
		return nil
	}
	req, err := sdk.RequestFromArgs(request.Command, request.Args)
	if err != nil {
		return forApplication(app.Name, err)
	}
	return forApplication(app.Name, p.CheckPluginItems(ctx, request.Plugin, request.Command, req.Items))
}

// PlannedRequest is the request a template app step sends.
type PlannedRequest struct {
	Plugin  string
	Command string
	Args    []string
	// CatalogArgs marks Args the plan copied from the application's section.
	CatalogArgs bool
	// SendsSection marks a command that acts on the application's section. Any
	// other command acts on Args alone.
	SendsSection bool
}

// checkOption checks the option SelectedOption chose for this platform;
// unselected options never run, so they are not checked. command runs on the
// provider section, or is empty when nothing does.
func (p *OrgPolicy) checkOption(ctx context.Context, appName, command string, opt types.InstallOption) error {
	if err := p.checkRules(p.InstallMethods, "install_methods", opt.Provider); err != nil {
		return err
	}
	plugin := types.InstallPluginName(opt.Provider, opt.InstallCommand())
	if opt.Provider != types.InstallMethodConfig {
		if err := p.CheckPlugin(plugin); err != nil {
			return err
		}
	}
	switch {
	case opt.Provider == "script":
		// No plugin reads a script option: its command runs in the CLI's own
		// shell, so the hook rules apply to it and the source rules don't.
		if err := p.CheckHook(strings.TrimSpace(opt.InstallCommand()), sdk.OperationScope(opt.Scope)); err != nil {
			var denied *PolicyViolationError
			if errors.As(err, &denied) && denied.Rule == "security.deny_commands" {
				// The command can hold secrets, so it isn't shown.
				denied.Subject = "script command"
			}
			return err
		}
	case opt.Provider == types.InstallMethodPlugin:
		// A plugin install method's section holds a command, not an item: its
		// request is what the plugin receives.
		if err := p.checkPluginCommand(ctx, opt.InstallCommand()); err != nil {
			return err
		}
	case command != "" && len(opt.Config) > 0:
		// The plugin receives the section with the application's name as its
		// id, which Docker runs as the image when the section names none.
		item := maps.Clone(opt.Config)
		item["id"] = appName
		packages := opt.Packages()
		if install := opt.InstallCommand(); install != "" && (len(packages) == 0 || providers.Policy(opt.Provider).Verb != "") {
			// options.command names the packages, and wins over the ones listed
			// when the provider has a verb, such as `docker run`.
			resolved, err := p.commandPackages(opt.Provider, install, command, opt.Flags())
			if err != nil {
				return err
			}
			item["packages"] = append(slices.Clone(packages), resolved...)
		}
		if err := p.checkCommand(ctx, plugin, command); err != nil {
			return err
		}
		if err := p.checkItem(ctx, plugin, command, item); err != nil {
			return err
		}
	}
	for _, source := range cliSources(opt) {
		if err := p.checkSource(source); err != nil {
			return err
		}
	}
	for _, hook := range append(append([]types.InstallCommand{}, opt.Hooks.PreInstall...), opt.Hooks.PostInstall...) {
		if err := p.CheckHook(hook.Shell, sdk.OperationScope(hook.Scope)); err != nil {
			return err
		}
		// shell_init lines are shell commands too: they run when a shell starts.
		// The shell file gets them trimmed, so the rules match that form.
		for _, line := range hook.ShellInit {
			if err := p.CheckHook(strings.TrimSpace(line), sdk.OperationScope(hook.Scope)); err != nil {
				return err
			}
		}
		// So is what an alias stands for: it runs when the alias is used.
		for _, command := range hook.Alias {
			if err := p.CheckHook(strings.TrimSpace(command), sdk.OperationScope(hook.Scope)); err != nil {
				return err
			}
		}
	}
	return nil
}

// commandPackages returns the packages an install command names. Setup can run
// such a command as it is written, so under source rules one that cannot be
// read is refused, unless command only removes or looks up the application.
func (p *OrgPolicy) commandPackages(provider, install, command string, flags []string) ([]string, error) {
	resolved, err := types.ResolvePackageInstall(provider, install, nil, flags)
	if err == nil {
		return resolved.Packages, nil
	}
	if command == "" || fetchesNothing(command) || !p.HasSourceRules() {
		return nil, nil
	}
	// The command can hold secrets, such as an -e value, so it isn't shown.
	return nil, fmt.Errorf("organization policy %s %s refuses the %s command: what it installs cannot be checked (%w)",
		p.DisplayName(), p.Version, provider, err)
}

// checkPluginCommand checks the request a plugin install method command
// becomes: its flags are the plugin's settings and its operands its items, so
// they are checked before any hook runs.
func (p *OrgPolicy) checkPluginCommand(ctx context.Context, command string) error {
	plugin, args, err := types.ParsePluginCommand(command)
	if err != nil {
		return err
	}
	return p.checkRequest(ctx, plugin, args[0], args[1:])
}

// checkRequest checks the request a command line becomes for plugin: its
// flags against the settings schema and its operands against the item schema.
func (p *OrgPolicy) checkRequest(ctx context.Context, plugin, command string, args []string) error {
	req, err := sdk.RequestFromArgs(command, args)
	if err != nil {
		return err
	}
	if err := p.checkSection(ctx, plugin, sectionSettings, req.Settings); err != nil {
		return err
	}
	return p.CheckPluginItems(ctx, plugin, command, req.Items)
}

// normalizePolicyURL lowercases the scheme and host of an http(s) URL so policy
// prefix matching is case-insensitive for scheme and host regardless of input casing.
func normalizePolicyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if parsed, err := url.Parse(trimmed); err == nil {
		scheme := strings.ToLower(parsed.Scheme)
		if scheme == "http" || scheme == "https" {
			parsed.Scheme = scheme
			if parsed.Host != "" {
				parsed.Host = strings.ToLower(parsed.Host)
			}
			return parsed.String()
		}
	}
	lower := strings.ToLower(trimmed)
	for _, prefix := range []string{"http://", "https://"} {
		if strings.HasPrefix(lower, prefix) {
			rest := trimmed[len(prefix):]
			if idx := strings.IndexAny(rest, "/?#"); idx >= 0 {
				return prefix + strings.ToLower(rest[:idx]) + rest[idx:]
			}
			return prefix + strings.ToLower(rest)
		}
	}
	return trimmed
}

func isHTTPURLToken(token string) bool {
	if parsed, err := url.Parse(token); err == nil {
		scheme := strings.ToLower(parsed.Scheme)
		if (scheme == "http" || scheme == "https") && parsed.Host != "" {
			return true
		}
	}
	lower := strings.ToLower(token)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func extractHTTPURLTokens(value string) []string {
	var sources []string
	for _, token := range strings.Fields(value) {
		token = trimURLToken(token)
		if isHTTPURLToken(token) {
			sources = append(sources, normalizePolicyURL(token))
		}
	}
	return sources
}

// trimURLToken strips delimiters that surround a URL inside a larger string
// (quotes, commas, parentheses, brackets) while keeping the closing bracket
// of a bracketed IPv6 host such as https://[2001:db8::1].
func trimURLToken(token string) string {
	token = strings.TrimLeft(token, `"'(,[`)
	for token != "" {
		last := token[len(token)-1]
		switch last {
		case '"', '\'', ',', ')':
		case ']':
			if endsWithBracketedHost(token) {
				return token
			}
		default:
			return token
		}
		token = token[:len(token)-1]
	}
	return token
}

// endsWithBracketedHost reports whether token is a URL whose authority runs to
// the end of the token and is a valid bracketed IP literal, so its final ']'
// belongs to the host rather than to surrounding text.
func endsWithBracketedHost(token string) bool {
	_, rest, ok := strings.Cut(token, "://")
	if !ok || strings.ContainsAny(rest, "/?#") {
		return false
	}
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		rest = rest[at+1:]
	}
	if !strings.HasPrefix(rest, "[") || !strings.HasSuffix(rest, "]") {
		return false
	}
	literal := rest[1 : len(rest)-1]
	if zone := strings.IndexByte(literal, '%'); zone >= 0 {
		literal = literal[:zone]
	}
	ip := net.ParseIP(literal)
	return ip != nil && strings.Contains(literal, ":")
}

// cliSources returns the http(s) URLs in the fields the CLI owns itself:
// configuration files, theme files and copy hooks. Provider sections are the
// plugin's, and their sources come from its schema instead.
func cliSources(opt types.InstallOption) []string {
	var sources []string
	add := func(value string) {
		sources = append(sources, extractHTTPURLTokens(value)...)
	}
	for _, file := range opt.ConfigFiles {
		add(file.Source)
	}
	for _, theme := range opt.Themes {
		for _, file := range theme.Files {
			add(file.Source)
		}
	}
	for _, hook := range append(append([]types.InstallCommand{}, opt.Hooks.PreInstall...), opt.Hooks.PostInstall...) {
		if hook.Copy != nil {
			add(hook.Copy.Source)
		}
	}
	return sources
}

func (p *OrgPolicy) checkSource(source string) error {
	return p.checkSourceNames(source, "")
}

// checkSourceNames checks a source that aliases also name: a rule matching any
// of its names decides.
func (p *OrgPolicy) checkSourceNames(source, kind string) error {
	normalized := normalizePolicyURL(source)
	names := sourceNames(source, kind)
	matches := func(prefix string) bool {
		return strings.HasPrefix(normalized, normalizePolicyURL(prefix)) ||
			slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, sourceRule(prefix, kind)) })
	}
	if slices.ContainsFunc(p.Sources.Deny, matches) {
		return p.violation("sources.deny", normalized)
	}
	if len(p.Sources.Allow) == 0 || slices.ContainsFunc(p.Sources.Allow, matches) {
		return nil
	}
	return p.violation("sources.allow", normalized)
}
