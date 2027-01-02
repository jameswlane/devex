package types

import (
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

// Hooks defines shell or declarative commands run before and after installation.
type Hooks struct {
	PreInstall  []InstallCommand `mapstructure:"pre_install" yaml:"pre_install,omitempty" json:"pre_install,omitempty"`
	PostInstall []InstallCommand `mapstructure:"post_install" yaml:"post_install,omitempty" json:"post_install,omitempty"`
}

// IsEmpty reports whether no pre-install or post-install hooks are configured.
func (h Hooks) IsEmpty() bool {
	return len(h.PreInstall) == 0 && len(h.PostInstall) == 0
}

// Validate checks every pre-install and post-install hook command.
func (h Hooks) Validate() error {
	for _, commands := range [][]InstallCommand{h.PreInstall, h.PostInstall} {
		for _, command := range commands {
			if err := command.Validate(); err != nil {
				return err
			}
		}
	}
	return nil
}

// Verify describes how DevEx checks whether an application is installed.
type Verify struct {
	// RecheckConfig reruns a config prerequisite whose external state may
	// have changed since its last successful check.
	RecheckConfig bool `mapstructure:"recheck_config" yaml:"recheck_config,omitempty" json:"recheck_config,omitempty"`
	// Binary names the executable the app installs. Setup skips the app
	// when it is already present.
	Binary string `mapstructure:"binary" yaml:"binary,omitempty" json:"binary,omitempty"`
	// StatusCommands overrides the executable for PATH and version checks by
	// channel, falling back to "default". These names do not satisfy install
	// or dependency checks.
	StatusCommands map[string]string `mapstructure:"status_commands" yaml:"status_commands,omitempty" json:"status_commands,omitempty"`
}

// ValidateStatusCommands checks names before any channel is selected.
func (v Verify) ValidateStatusCommands(options []InstallOption) error {
	if len(v.StatusCommands) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	for _, key := range slices.Sorted(maps.Keys(v.StatusCommands)) {
		id := strings.ToLower(key)
		if id != "default" && !slices.ContainsFunc(options, func(o InstallOption) bool {
			return id != "" && strings.EqualFold(o.OptionID(), key)
		}) {
			return fmt.Errorf("verify.status_commands: unknown channel %q", key)
		}
		if seen[id] {
			return fmt.Errorf("verify.status_commands: duplicate channel %q", key)
		}
		seen[id] = true
		if !ValidPackageNamePattern.MatchString(v.StatusCommands[key]) {
			return fmt.Errorf("verify.status_commands: expected a bare executable name for %q", key)
		}
	}
	return nil
}

func (v Verify) statusCommand(channel string) string {
	var fallback string
	for key, name := range v.StatusCommands {
		if strings.EqualFold(key, channel) {
			return name
		}
		if strings.EqualFold(key, "default") {
			fallback = name
		}
	}
	return fallback
}

// InstallOption defines one way to install an application through a provider.
// Provider-specific settings live under a YAML key named after Provider and are
// stored in Config.
type InstallOption struct {
	ID                   string             `mapstructure:"id" yaml:"id,omitempty" json:"id,omitempty"`
	Provider             string             `mapstructure:"provider" yaml:"provider" json:"provider"`
	Platforms            []string           `mapstructure:"platforms" yaml:"platforms,omitempty" json:"platforms,omitempty"`
	Official             bool               `mapstructure:"official" yaml:"official,omitempty" json:"official,omitempty"`
	Scope                string             `mapstructure:"scope" yaml:"scope,omitempty" json:"scope,omitempty"`
	SelfUpdating         bool               `mapstructure:"self_updating" yaml:"self_updating,omitempty" json:"self_updating,omitempty"`
	DependsOn            []string           `mapstructure:"depends_on" yaml:"depends_on,omitempty" json:"depends_on,omitempty"`
	Hooks                Hooks              `mapstructure:"hooks" yaml:"hooks,omitempty" json:"hooks,omitempty"`
	SystemRequirements   SystemRequirements `mapstructure:"system_requirements" yaml:"system_requirements,omitempty" json:"system_requirements,omitempty"`
	ConfigFiles          []ConfigFile       `mapstructure:"config_files" yaml:"config_files,omitempty" json:"config_files,omitempty"`
	Themes               []Theme            `mapstructure:"themes" yaml:"themes,omitempty" json:"themes,omitempty"`
	SandboxPrerequisites []string           `mapstructure:"sandbox_prerequisites" yaml:"sandbox_prerequisites,omitempty" json:"sandbox_prerequisites,omitempty"`

	Verify Verify `mapstructure:"verify" yaml:"verify,omitempty" json:"verify,omitzero"`

	// Config holds the provider-owned section decoded from the YAML key named
	// after Provider (for example `apt:`, `brew:`, `curlpipe:`).
	Config map[string]any `mapstructure:"-" yaml:"-" json:"config,omitempty"`
}

var installOptionBaseKeys = map[string]bool{
	"id":                    true,
	"provider":              true,
	"platforms":             true,
	"official":              true,
	"scope":                 true,
	"self_updating":         true,
	"depends_on":            true,
	"hooks":                 true,
	"verify":                true,
	"system_requirements":   true,
	"config_files":          true,
	"themes":                true,
	"sandbox_prerequisites": true,
}

// installedIDsKey is the winget section field InstalledIDs returns. DevEx reads
// it itself and never sends it to the plugin. It sits beside packages because
// released DevEx versions refuse a registry catalog with an unknown options key.
const installedIDsKey = "installed_ids"

type rawInstallOption struct {
	ID                   string             `yaml:"id,omitempty"`
	Provider             string             `yaml:"provider"`
	Platforms            []string           `yaml:"platforms,omitempty"`
	Official             bool               `yaml:"official,omitempty"`
	Scope                string             `yaml:"scope,omitempty"`
	SelfUpdating         bool               `yaml:"self_updating,omitempty"`
	DependsOn            []string           `yaml:"depends_on,omitempty"`
	Hooks                Hooks              `yaml:"hooks,omitempty"`
	Verify               Verify             `yaml:"verify,omitempty"`
	SystemRequirements   SystemRequirements `yaml:"system_requirements,omitempty"`
	ConfigFiles          []ConfigFile       `yaml:"config_files,omitempty"`
	Themes               []Theme            `yaml:"themes,omitempty"`
	SandboxPrerequisites []string           `yaml:"sandbox_prerequisites,omitempty"`
}

// UnmarshalYAML decodes an InstallOption and its provider-named section.
// Any unknown key — including a section named after a different provider — is
// rejected.
func (opt *InstallOption) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("install option must be a YAML mapping (line %d)", value.Line)
	}

	// Flatten any YAML merge keys (<<) while preserving key order.
	entries, err := FlattenMappingNode(value)
	if err != nil {
		return err
	}

	var provider string
	for i := 0; i+1 < len(entries); i += 2 {
		if entries[i].Value == "provider" {
			if err := entries[i+1].Decode(&provider); err != nil {
				return fmt.Errorf("install option provider (line %d): %w", entries[i+1].Line, err)
			}
			provider = strings.TrimSpace(provider)
		}
	}

	baseNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	var providerSection *yaml.Node
	for i := 0; i+1 < len(entries); i += 2 {
		keyNode, valNode := entries[i], entries[i+1]
		key := keyNode.Value
		if installOptionBaseKeys[key] {
			baseNode.Content = append(baseNode.Content, keyNode, valNode)
			continue
		}
		if provider != "" && key == provider {
			if providerSection != nil {
				return fmt.Errorf("duplicate provider section %q (line %d)", key, keyNode.Line)
			}
			providerSection = valNode
			continue
		}
		if provider != "" {
			return fmt.Errorf("unknown field %q in install option for provider %q (line %d, column %d)", key, provider, keyNode.Line, keyNode.Column)
		}
		return fmt.Errorf("unknown field %q in install option (line %d, column %d)", key, keyNode.Line, keyNode.Column)
	}

	var raw rawInstallOption
	if err := baseNode.Decode(&raw); err != nil {
		return err
	}
	*opt = InstallOption{
		ID:                   raw.ID,
		Provider:             strings.TrimSpace(raw.Provider),
		Platforms:            raw.Platforms,
		Official:             raw.Official,
		Scope:                raw.Scope,
		SelfUpdating:         raw.SelfUpdating,
		DependsOn:            raw.DependsOn,
		Hooks:                raw.Hooks,
		Verify:               raw.Verify,
		SystemRequirements:   raw.SystemRequirements,
		ConfigFiles:          raw.ConfigFiles,
		Themes:               raw.Themes,
		SandboxPrerequisites: raw.SandboxPrerequisites,
	}

	if providerSection != nil {
		target := providerSection
		if target.Kind == yaml.AliasNode && target.Alias != nil {
			target = target.Alias
		}
		if target.Kind == yaml.ScalarNode && target.Tag == "!!null" {
			return nil
		}
		if target.Kind != yaml.MappingNode {
			return fmt.Errorf("provider section %q must be a YAML mapping (line %d)", provider, providerSection.Line)
		}
		if provider == InstallMethodConfig && len(target.Content) > 0 {
			return fmt.Errorf("provider %s installs no package and takes no section (line %d): put config_files and hooks beside provider", provider, providerSection.Line)
		}
		if err := validateProviderSectionNode(provider, target); err != nil {
			return err
		}
		var cfg map[string]any
		if err := target.Decode(&cfg); err != nil {
			return fmt.Errorf("decode provider section %q: %w", provider, err)
		}
		if provider == "apt" {
			SetAptKeyFileRoot(cfg, "")
		}
		opt.Config = cfg
		if opt.IsVisualStudio() {
			for _, key := range []string{"flags", "uninstall_command"} {
				if _, ok := opt.optionsMap()[key]; ok {
					return fmt.Errorf("visual_studio does not accept options.%s: use scope: system on the install option and let Visual Studio Installer remove the whole product", key)
				}
			}
		}
	}
	return nil
}

func derefAlias(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// validateProviderSectionNode checks the CLI-read fields ("packages" and
// "options") of a provider section at decode time so malformed shapes and
// unknown options keys fail with line numbers instead of being ignored.
func validateProviderSectionNode(provider string, section *yaml.Node) error {
	// upgrade_command only means something for a plugin step, and version for
	// an entry its hooks install, so other providers refuse them.
	allowed := "flags, command, uninstall_command, cleanup_files, install_dir_file"
	upgradeKey := ""
	if provider == InstallMethodPlugin {
		upgradeKey = "upgrade_command"
	} else if policy := providers.Policy(provider); policy.ScriptDownload || !policy.Known {
		// The catalog also loads before any provider's policy is known, such as
		// on the first run, and must not be refused then.
		upgradeKey = "version"
	}
	if upgradeKey != "" {
		allowed += ", " + upgradeKey
	}
	entries, err := FlattenMappingNode(section)
	if err != nil {
		return err
	}
	checkStringList := func(field string, node *yaml.Node) error {
		node = derefAlias(node)
		if node.Kind != yaml.SequenceNode {
			return fmt.Errorf("%s must be a list of strings (line %d)", field, node.Line)
		}
		for _, item := range node.Content {
			item = derefAlias(item)
			if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
				if item.Kind == yaml.ScalarNode && item.Value != "" {
					return fmt.Errorf("%s entries must be strings (line %d): quote %q if it is meant as text", field, item.Line, item.Value)
				}
				return fmt.Errorf("%s entries must be strings (line %d): quote non-string values", field, item.Line)
			}
		}
		return nil
	}
	packageCount, installedIDsLine := 0, 0
	for i := 0; i+1 < len(entries); i += 2 {
		key, val := entries[i].Value, derefAlias(entries[i+1])
		if val.Kind == yaml.ScalarNode && val.Tag == "!!null" {
			continue
		}
		switch key {
		case "packages":
			if err := checkStringList("packages", val); err != nil {
				return err
			}
			packageCount = len(val.Content)
		case installedIDsKey:
			if provider != "winget" {
				return fmt.Errorf("%s is only for provider winget (line %d)", key, entries[i].Line)
			}
			if err := checkStringList(key, val); err != nil {
				return err
			}
			installedIDsLine = entries[i].Line
		case "options":
			if val.Kind != yaml.MappingNode {
				return fmt.Errorf("options must be a map (line %d): put flags in options.flags, such as options: {flags: [--add-user]}", val.Line)
			}
			optEntries, err := FlattenMappingNode(val)
			if err != nil {
				return err
			}
			for j := 0; j+1 < len(optEntries); j += 2 {
				optKey, optVal := optEntries[j].Value, derefAlias(optEntries[j+1])
				if upgradeKey != "" && optKey == upgradeKey {
					// Checked like the other string options.
					optKey = "uninstall_command"
				}
				switch optKey {
				case "flags", "cleanup_files":
					if optVal.Kind == yaml.ScalarNode && optVal.Tag == "!!null" {
						continue
					}
					if err := checkStringList("options."+optKey, optVal); err != nil {
						return err
					}
				case "command", "uninstall_command", "install_dir_file":
					if optVal.Kind == yaml.ScalarNode && optVal.Tag == "!!null" {
						continue
					}
					if optVal.Kind != yaml.ScalarNode || optVal.Tag != "!!str" {
						return fmt.Errorf("options.%s must be a string (line %d): quote non-string values", optEntries[j].Value, optVal.Line)
					}
				default:
					return fmt.Errorf("unknown key %q in options (line %d): allowed keys are %s", optKey, optEntries[j].Line, allowed)
				}
			}
		}
	}
	if installedIDsLine > 0 && packageCount != 1 {
		// One of these IDs stands in for the app, not for one package of several.
		return fmt.Errorf("%s needs exactly one entry in packages (line %d)", installedIDsKey, installedIDsLine)
	}
	return nil
}

// FlattenMappingNode returns node's keys and values with merge keys (<<)
// expanded. As in YAML, a key node sets itself wins over a merged one, and the
// first of several merged mappings wins.
func FlattenMappingNode(node *yaml.Node) ([]*yaml.Node, error) {
	return flattenMapping(node, map[*yaml.Node][]*yaml.Node{})
}

// flattenMapping expands node. expanded holds each mapping's result, so one
// merged many times is expanded once; it is nil while the mapping is being
// expanded, so one that merges itself is an error.
func flattenMapping(node *yaml.Node, expanded map[*yaml.Node][]*yaml.Node) ([]*yaml.Node, error) {
	if entries, ok := expanded[node]; ok {
		if entries == nil {
			return nil, fmt.Errorf("YAML mapping merges itself (line %d)", node.Line)
		}
		return entries, nil
	}
	expanded[node] = nil
	seen := map[string]bool{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if key := node.Content[i]; key.Tag != "!!merge" {
			if seen[key.Value] {
				return nil, fmt.Errorf("mapping key %q already defined (line %d)", key.Value, key.Line)
			}
			seen[key.Value] = true
		}
	}
	out := []*yaml.Node{}
	merge := func(source *yaml.Node) error {
		entries, err := flattenMapping(source, expanded)
		if err != nil {
			return err
		}
		for i := 0; i+1 < len(entries); i += 2 {
			if key := entries[i].Value; !seen[key] {
				seen[key] = true
				out = append(out, entries[i], entries[i+1])
			}
		}
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		if key.Tag == "!!merge" {
			merged := val
			if merged.Kind == yaml.AliasNode && merged.Alias != nil {
				merged = merged.Alias
			}
			switch merged.Kind {
			case yaml.MappingNode:
				if err := merge(merged); err != nil {
					return nil, err
				}
			case yaml.SequenceNode:
				for _, item := range merged.Content {
					if item.Kind == yaml.AliasNode && item.Alias != nil {
						item = item.Alias
					}
					if item.Kind != yaml.MappingNode {
						return nil, fmt.Errorf("YAML merge target must be a mapping (line %d)", item.Line)
					}
					if err := merge(item); err != nil {
						return nil, err
					}
				}
			default:
				return nil, fmt.Errorf("YAML merge target must be a mapping (line %d)", val.Line)
			}
			continue
		}
		out = append(out, key, val)
	}
	expanded[node] = out
	return out, nil
}

// MarshalYAML encodes an InstallOption with its provider section emitted under
// the key named after Provider.
func (opt InstallOption) MarshalYAML() (any, error) {
	raw := rawInstallOption{
		ID:                   opt.ID,
		Provider:             opt.Provider,
		Platforms:            opt.Platforms,
		Official:             opt.Official,
		Scope:                opt.Scope,
		SelfUpdating:         opt.SelfUpdating,
		DependsOn:            opt.DependsOn,
		Hooks:                opt.Hooks,
		Verify:               opt.Verify,
		SystemRequirements:   opt.SystemRequirements,
		ConfigFiles:          opt.ConfigFiles,
		Themes:               opt.Themes,
		SandboxPrerequisites: opt.SandboxPrerequisites,
	}
	var node yaml.Node
	if err := node.Encode(raw); err != nil {
		return nil, err
	}
	if opt.Provider != "" && len(opt.Config) > 0 {
		var keyNode, valNode yaml.Node
		keyNode.SetString(opt.Provider)
		section := opt.Config
		if opt.Provider == "apt" {
			section = cloneAnyMap(section)
			SetAptKeyFileRoot(section, "")
		}
		if err := valNode.Encode(section); err != nil {
			return nil, err
		}
		node.Content = append(node.Content, &keyNode, &valNode)
	}
	return &node, nil
}

// Clone returns a deep copy of opt, including its slices and provider Config map.
func (opt InstallOption) Clone() InstallOption {
	cloned := opt
	cloned.Verify.StatusCommands = maps.Clone(opt.Verify.StatusCommands)
	cloned.Platforms = append([]string(nil), opt.Platforms...)
	cloned.DependsOn = append([]string(nil), opt.DependsOn...)
	cloned.Hooks = Hooks{
		PreInstall:  append([]InstallCommand(nil), opt.Hooks.PreInstall...),
		PostInstall: append([]InstallCommand(nil), opt.Hooks.PostInstall...),
	}
	cloned.SystemRequirements = opt.SystemRequirements.Clone()
	cloned.ConfigFiles = append([]ConfigFile(nil), opt.ConfigFiles...)
	cloned.Themes = append([]Theme(nil), opt.Themes...)
	cloned.SandboxPrerequisites = append([]string(nil), opt.SandboxPrerequisites...)
	if opt.Config != nil {
		cloned.Config = cloneAnyMap(opt.Config)
	}
	return cloned
}

func cloneAnyMap(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = cloneAnyValue(v)
	}
	return dst
}

func cloneAnyValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return cloneAnyMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = cloneAnyValue(elem)
		}
		return out
	case []string:
		return append([]string(nil), typed...)
	default:
		return v
	}
}

// OptionID returns the stable option identifier: its explicit id when set, or
// else its provider name.
func (opt InstallOption) OptionID() string {
	if id := strings.TrimSpace(opt.ID); id != "" {
		return id
	}
	return strings.TrimSpace(opt.Provider)
}

// ChannelName is an alias for OptionID, matching channel preference and receipt keys.
func (opt InstallOption) ChannelName() string {
	return opt.OptionID()
}

// optionsMap returns the `options` map inside the provider section, or nil.
func (opt InstallOption) optionsMap() map[string]any {
	if opt.Config == nil {
		return nil
	}
	raw, ok := opt.Config["options"]
	if !ok || raw == nil {
		return nil
	}
	if m, ok := raw.(map[string]any); ok {
		return m
	}
	return nil
}

// Packages returns the package tokens declared in the provider section.
func (opt InstallOption) Packages() []string {
	if opt.Config == nil {
		return nil
	}
	return stringSliceValue(opt.Config["packages"])
}

// InstalledIDs returns the other winget IDs under which this app counts as
// installed, such as the one winget gives a copy from the vendor's own
// installer. They answer the installed check only: install, upgrade and
// uninstall use Packages.
func (opt InstallOption) InstalledIDs() []string {
	return stringSliceValue(opt.Config[installedIDsKey])
}

// WithoutInstalledIDs returns a provider section without installed_ids, which
// no plugin's item schema knows.
func WithoutInstalledIDs(section map[string]any) map[string]any {
	kept := maps.Clone(section)
	delete(kept, installedIDsKey)
	return kept
}

// Flags returns the native package-manager flag options from options.flags.
func (opt InstallOption) Flags() []string {
	opts := opt.optionsMap()
	if opts == nil {
		return nil
	}
	return stringSliceValue(opts["flags"])
}

var plainCommandWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// quoteCommandWord quotes word for a command string if a shell would split or
// expand it.
func quoteCommandWord(word string) string {
	if plainCommandWord.MatchString(word) {
		return word
	}
	return "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
}

// JoinCommandWords preserves literal arguments across a command string boundary.
func JoinCommandWords(words []string) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = quoteCommandWord(word)
	}
	return strings.Join(quoted, " ")
}

// InstallCommand returns the space-joined command tokens for callers that still
// pass a single command string (such as plugin steps, docker run previews, or
// package lookup keys).
func (opt InstallOption) InstallCommand() string {
	pkgs := opt.Packages()
	if opt.Provider == InstallMethodPlugin {
		tokens := append([]string{}, pkgs...)
		tokens = append(tokens, opt.Flags()...)
		if len(tokens) > 0 {
			return JoinCommandWords(tokens)
		}
		return stringValue(opt.optionsMap(), "command")
	}
	if verb := providers.Policy(opt.Provider).Verb; verb != "" {
		if cmd := stringValue(opt.optionsMap(), "command"); cmd != "" {
			return cmd
		}
		if len(pkgs) > 0 {
			flags := opt.Flags()
			tokens := []string{opt.Provider, verb}
			for _, flag := range flags {
				if name, val, ok := strings.Cut(flag, "="); ok {
					tokens = append(tokens, name, val)
				} else {
					tokens = append(tokens, flag)
				}
			}
			for _, pkg := range pkgs {
				tokens = append(tokens, strings.TrimSpace(pkg))
			}
			return JoinCommandWords(tokens)
		}
		return ""
	}
	if len(pkgs) > 0 {
		return strings.Join(pkgs, " ")
	}
	return stringValue(opt.optionsMap(), "command")
}

// ListsSeveralItems reports whether the provider section lists more than one
// package and no options.command, which would win over them. Each one installs
// on its own.
func (opt InstallOption) ListsSeveralItems() bool {
	return len(opt.Packages()) > 1 && stringValue(opt.optionsMap(), "command") == ""
}

// PackageFlags carries a catalog scope into the package selectors used by
// status, removal and upgrades. An explicit selector always wins. A scope the
// provider's metadata does not list yet stays out of the flags, which would be
// refused; the install request carries it on its own.
func (opt InstallOption) PackageFlags() []string {
	flags := opt.Flags()
	if opt.Scope != "" {
		policy := providers.PolicyForScope(opt.Provider, opt.Scope)
		choices := policy.Choices[policy.ScopeOption]
		listed := len(choices) == 0 || slices.Contains(choices, opt.Scope)
		if policy.ScopeOption != "" && listed && kindSelector(policy, policy.ScopeOption, flags) == "" {
			return append(slices.Clone(flags), policy.ScopeOption+"="+opt.Scope)
		}
	}
	return flags
}

// ResolvePackages returns the structured packages and native flags for this
// install option.
func (opt InstallOption) ResolvePackages() (PackageInstallRequest, error) {
	if opt.Provider == InstallMethodPlugin {
		return ResolvePackageInstall(opt.Provider, opt.InstallCommand(), nil, nil)
	}
	return ResolvePackageInstall(opt.Provider, "", opt.Packages(), opt.PackageFlags())
}

// UninstallCommand returns options.uninstall_command from the provider section.
func (opt InstallOption) UninstallCommand() string {
	return stringValue(opt.optionsMap(), "uninstall_command")
}

// InstallDirFile returns options.install_dir_file from the provider section:
// the file in which the installer recorded the directory it chose.
func (opt InstallOption) InstallDirFile() string {
	return stringValue(opt.optionsMap(), "install_dir_file")
}

// UpgradeCommand returns options.upgrade_command from the provider section: the
// "<plugin> <command> [args...]" step `devex upgrade` runs for an app a plugin
// step installs.
func (opt InstallOption) UpgradeCommand() string {
	return stringValue(opt.optionsMap(), "upgrade_command")
}

// HookVersion returns options.version from the provider section: the version
// the install hooks of a hook-driven entry install. Declaring it promises that
// the hooks can run again over an older DevEx install, so `devex upgrade`
// reruns them when the installed version differs.
func (opt InstallOption) HookVersion() string {
	return stringValue(opt.optionsMap(), "version")
}

// DownloadURL returns the url field of the provider section: the artifact a
// download provider (curlpipe, deb, appimage) fetches.
func (opt InstallOption) DownloadURL() string {
	return stringValue(opt.Config, "url")
}

// CleanupFiles returns options.cleanup_files from the provider section.
func (opt InstallOption) CleanupFiles() []string {
	opts := opt.optionsMap()
	if opts == nil {
		return nil
	}
	return stringSliceValue(opts["cleanup_files"])
}

// InstalledBinary returns the executable that shows the app is present: the
// provider section's installed_binary (which download providers check in
// is-installed and upgrade) or else the app-level verify.binary. A config option
// places none: a program it only configures doesn't show that it was applied.
func (opt InstallOption) InstalledBinary() string {
	if opt.Provider == InstallMethodConfig {
		return ""
	}
	if binary := stringValue(opt.Config, "installed_binary"); binary != "" {
		return binary
	}
	return opt.Verify.Binary
}

// StatusCommand returns a bare executable name. An absolute download
// destination is not evidence that the program is on PATH.
func (opt InstallOption) StatusCommand() string {
	command := opt.Verify.statusCommand(opt.OptionID())
	if command == "" {
		command = filepath.Base(opt.InstalledBinary())
	}
	if !ValidPackageNamePattern.MatchString(command) {
		return ""
	}
	return command
}

// HasProviderSources reports whether this option's provider section carries a
// non-empty top-level "sources" list without reading provider-specific fields.
func (opt InstallOption) HasProviderSources() bool {
	return MapHasSources(opt.Config)
}

// MapHasSources reports whether config carries a non-empty top-level "sources"
// list or map (case-insensitive key match).
func MapHasSources(config map[string]any) bool {
	return MapHasNonEmptyKey(config, "sources")
}

// UsesStructuredItem reports whether this option needs a raw provider item.
// A metadata lookup is needed only for packages-only providers.
func (opt InstallOption) UsesStructuredItem(hasItemSchema func(string) bool) bool {
	if len(opt.Config) == 0 {
		return false
	}
	switch opt.Provider {
	case "", "script", InstallMethodPlugin:
		return false
	}
	policy := providers.Policy(opt.Provider)
	if policy.Verb != "" {
		return false
	}
	return policy.Structured || HasStructuredProviderFields(opt.Config) || (hasItemSchema != nil && hasItemSchema(opt.Provider))
}

// IsVisualStudio identifies winget entries that need an inventory check for every ID.
func (opt InstallOption) IsVisualStudio() bool {
	return opt.Provider == "winget" && opt.Config["visual_studio"] != nil
}

// HasStructuredProviderFields reports whether a provider section carries any
// provider-owned top-level field beyond the "packages", "options" and
// "installed_ids" keys the CLI reads itself.
func HasStructuredProviderFields(config map[string]any) bool {
	for k := range config {
		if k != "packages" && k != "options" && k != installedIDsKey {
			return true
		}
	}
	return false
}

// MapHasNonEmptyKey reports whether config carries a non-empty top-level value
// for key (case-insensitive match) for slices, arrays, maps, or non-blank strings.
func MapHasNonEmptyKey(config map[string]any, key string) bool {
	if len(config) == 0 {
		return false
	}
	var raw any
	var found bool
	if val, ok := config[key]; ok {
		raw, found = val, true
	} else {
		for k, val := range config {
			if strings.EqualFold(k, key) {
				raw, found = val, true
				break
			}
		}
	}
	if !found || raw == nil {
		return false
	}
	v := reflect.ValueOf(raw)
	switch v.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map:
		return v.Len() > 0
	case reflect.String:
		return strings.TrimSpace(v.String()) != ""
	default:
		return false
	}
}

func hasProviderSources(config map[string]any) bool {
	return MapHasSources(config)
}

// IsHookDrivenCurlpipe reports whether this option uses curlpipe purely as a
// hook-driven installation (hooks with no download URL or packages).
func (opt InstallOption) IsHookDrivenCurlpipe() bool {
	return providers.Policy(opt.Provider).ScriptDownload &&
		opt.DownloadURL() == "" &&
		len(opt.Packages()) == 0 &&
		!opt.Hooks.IsEmpty()
}

// ShellPackageArguments quotes each structured argument for the legacy streaming
// installer. The plugin path uses argv directly and does not use this adapter.
func (opt InstallOption) ShellPackageArguments() (string, error) {
	request, err := opt.ResolvePackages()
	if err != nil {
		return "", err
	}
	args := append(append([]string{}, request.Options...), request.Packages...)
	for i, arg := range args {
		args[i] = "'" + strings.ReplaceAll(arg, "'", "'\"'\"'") + "'"
	}
	return strings.Join(args, " "), nil
}

// WithPackages returns a copy of opt with its provider section's packages
// replaced, leaving the original option untouched.
func (opt InstallOption) WithPackages(packages []string) InstallOption {
	copied := opt
	cfg := make(map[string]any, len(opt.Config)+1)
	for k, v := range opt.Config {
		cfg[k] = v
	}
	if len(packages) > 0 {
		cfg["packages"] = append([]string(nil), packages...)
	} else {
		delete(cfg, "packages")
	}
	copied.Config = cfg
	return copied
}

// ProviderConfig constructs a provider section map with optional packages and
// options map. Nil/empty entries are omitted.
func ProviderConfig(packages []string, options map[string]any) map[string]any {
	cfg := map[string]any{}
	if len(packages) > 0 {
		cfg["packages"] = append([]string(nil), packages...)
	}
	if len(options) > 0 {
		opts := make(map[string]any, len(options))
		for k, v := range options {
			opts[k] = v
		}
		cfg["options"] = opts
	}
	if len(cfg) == 0 {
		return nil
	}
	return cfg
}

func stringValue(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func stringSliceValue(raw any) []string {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []string:
		if len(v) == 0 {
			return nil
		}
		return append([]string(nil), v...)
	case []any:
		if len(v) == 0 {
			return nil
		}
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

// PlatformSpec is the parsed form of a platform constraint string:
// `<os-or-distro>[@<version-constraint>][/<arch>][:<libc>]`.
type PlatformSpec struct {
	Target  string // lowercased OS or distro ID ("linux", "macos", "windows", "ubuntu", "debian", ...)
	Version string // optional semver constraint (for example ">=12", "<25.10")
	Arch    string // optional normalized architecture ("amd64", "arm64", ...)
	Libc    string // optional Linux C library ("glibc" or "musl")
}

var platformTargetPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// ParsePlatformSpec parses `<os-or-distro>[@<version-constraint>][/<arch>][:<libc>]`.
func ParsePlatformSpec(raw string) (PlatformSpec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return PlatformSpec{}, fmt.Errorf("platform entry must not be empty")
	}
	var spec PlatformSpec
	s, libcPart, hasLibc := strings.Cut(s, ":")
	if hasLibc {
		libcPart = strings.ToLower(strings.TrimSpace(libcPart))
		switch libcPart {
		case platform.LibcGlibc, platform.LibcMusl:
			spec.Libc = libcPart
		default:
			return PlatformSpec{}, fmt.Errorf("unsupported platform libc %q in %q (use glibc or musl)", libcPart, raw)
		}
	}
	osPart, archPart, hasArch := strings.Cut(s, "/")
	if hasArch {
		archPart = strings.ToLower(strings.TrimSpace(archPart))
		if archPart == "" || strings.Contains(archPart, "/") {
			return PlatformSpec{}, fmt.Errorf("invalid platform architecture in %q", raw)
		}
		normalizedArch := catalogArchitecture(archPart)
		switch normalizedArch {
		case "amd64", "arm64", "386", "arm":
			spec.Arch = normalizedArch
		default:
			return PlatformSpec{}, fmt.Errorf("unsupported platform architecture %q in %q", archPart, raw)
		}
	}
	targetPart, verPart, hasVer := strings.Cut(osPart, "@")
	targetPart = strings.ToLower(strings.TrimSpace(targetPart))
	if targetPart == "" {
		return PlatformSpec{}, fmt.Errorf("missing OS or distribution in platform %q", raw)
	}
	if !platformTargetPattern.MatchString(targetPart) {
		return PlatformSpec{}, fmt.Errorf("invalid platform target %q in %q", targetPart, raw)
	}
	if targetPart == "darwin" {
		targetPart = "macos"
	}
	spec.Target = targetPart
	if spec.Libc != "" && spec.OSFamily() != "linux" {
		return PlatformSpec{}, fmt.Errorf("platform libc constraints are only supported on Linux in %q", raw)
	}
	if hasVer {
		if spec.Target == "macos" || spec.Target == "windows" {
			return PlatformSpec{}, fmt.Errorf("platform version constraints are not supported on %s in %q", spec.Target, raw)
		}
		verPart = strings.TrimSpace(verPart)
		if verPart == "" {
			return PlatformSpec{}, fmt.Errorf("invalid platform version constraint in %q", raw)
		}
		if _, err := parseVersionConstraint(verPart); err != nil {
			return PlatformSpec{}, fmt.Errorf("invalid platform version constraint %q in %q: %w", verPart, raw, err)
		}
		spec.Version = verPart
	}
	return spec, nil
}

func parseVersionConstraint(raw string) (*semver.Constraints, error) {
	constraint := strings.TrimSpace(raw)
	if strings.HasSuffix(constraint, "+") {
		constraint = ">=" + strings.TrimSuffix(constraint, "+")
	}
	return semver.NewConstraint(constraint)
}

// PlatformOSNames lists the OS targets accepted in platform constraints.
func PlatformOSNames() []string {
	return []string{"linux", "macos", "darwin", "windows", "freebsd", "openbsd"}
}

// OSFamily treats any other target as a Linux distribution ID.
func (s PlatformSpec) OSFamily() string {
	if s.Target == "darwin" {
		return "macos"
	}
	if slices.Contains(PlatformOSNames(), s.Target) {
		return s.Target
	}
	return "linux"
}

func normalizeOSName(goos string) string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "darwin", "macos":
		return "macos"
	default:
		return strings.ToLower(strings.TrimSpace(goos))
	}
}

const (
	rankExactDistro = 0
	rankOSOnly      = 1000
	rankNoMatch     = 1 << 20
)

// PlatformRank returns how specifically opt matches (goos, detected), with
// smaller numbers being more specific:
//   - 0: exact distro ID
//   - 1 + i: ID_LIKE parent at index i (nearest first)
//   - 1000: OS-only (`linux`/`macos`/`windows`) or empty `platforms`
//
// A version constraint on an exact distro or OS-only entry compares against
// detected.Version; a constraint on an ID_LIKE parent compares against
// detected.ParentVersion(parent) and never matches when that release is empty.
//
// ok is false when no entry in opt.Platforms matches the host.
func (opt InstallOption) PlatformRank(goos string, detected platform.DetectionResult) (int, bool) {
	if strings.TrimSpace(opt.Provider) == "" {
		return rankNoMatch, false
	}
	if len(opt.Platforms) == 0 {
		return rankOSOnly, true
	}

	hostOS := normalizeOSName(goos)
	if hostOS == "" {
		hostOS = normalizeOSName(detected.OS)
	}
	if hostOS == "" && detected.Distribution != "" {
		hostOS = "linux"
	}
	hostArch := catalogArchitecture(strings.ToLower(strings.TrimSpace(detected.Architecture)))
	hostLibc := strings.ToLower(strings.TrimSpace(detected.Libc))
	hostDistro := strings.ToLower(strings.TrimSpace(detected.Distribution))

	best := rankNoMatch
	for _, raw := range opt.Platforms {
		spec, err := ParsePlatformSpec(raw)
		if err != nil {
			continue
		}
		if spec.Arch != "" && (hostArch == "" || spec.Arch != hostArch) {
			continue
		}
		// An undetected libc does not exclude the option: DevEx cannot tell,
		// and the provider reports its own failure.
		if spec.Libc != "" && hostLibc != "" && spec.Libc != hostLibc {
			continue
		}

		rank := rankNoMatch
		version := detected.Version
		if hostOS == "linux" {
			switch {
			case hostDistro != "" && spec.Target == hostDistro && spec.Target != "linux":
				rank = rankExactDistro
			case spec.Target == "linux":
				rank = rankOSOnly
			default:
				for i, like := range detected.DistributionLike {
					like = strings.ToLower(strings.TrimSpace(like))
					if like != "" && like != "linux" && spec.Target == like {
						rank = 1 + i
						version = detected.ParentVersion(like)
						break
					}
				}
			}
		} else if spec.Target == hostOS {
			rank = rankOSOnly
		}
		if rank == rankNoMatch {
			continue
		}

		if spec.Version != "" {
			parsed, err := semver.NewVersion(version)
			if err != nil {
				continue
			}
			constraint, err := parseVersionConstraint(spec.Version)
			if err != nil || !constraint.Check(parsed) {
				continue
			}
		}

		if rank < best {
			best = rank
		}
	}
	return best, best < rankNoMatch
}

// MatchesHost reports whether opt matches (goos, detected).
func (opt InstallOption) MatchesHost(goos string, detected platform.DetectionResult) bool {
	_, ok := opt.PlatformRank(goos, detected)
	return ok
}

// MatchesCurrentPlatform reports whether opt matches the current catalog OS,
// architecture, and detected platform.
func (opt InstallOption) MatchesCurrentPlatform() bool {
	return opt.MatchesHost(catalogOS, currentCatalogPlatform())
}

// AppliesToOS reports whether opt targets goos (for example, any Linux distro
// or "linux" applies to "linux"; empty platforms applies to every OS).
func (opt InstallOption) AppliesToOS(goos string) bool {
	if strings.TrimSpace(opt.Provider) == "" {
		return false
	}
	if len(opt.Platforms) == 0 {
		return true
	}
	want := normalizeOSName(goos)
	for _, raw := range opt.Platforms {
		spec, err := ParsePlatformSpec(raw)
		if err != nil {
			continue
		}
		if spec.OSFamily() == want {
			return true
		}
	}
	return false
}

// IsArchitectureSupported reports whether opt allows arch. When no platform
// entry declares an arch constraint (or any entry leaves arch empty), the
// option is architecture-independent.
func (opt InstallOption) IsArchitectureSupported(arch string) bool {
	if len(opt.Platforms) == 0 || arch == "" {
		return true
	}
	target := catalogArchitecture(strings.ToLower(strings.TrimSpace(arch)))
	for _, raw := range opt.Platforms {
		spec, err := ParsePlatformSpec(raw)
		if err != nil {
			continue
		}
		if spec.Arch == "" || spec.Arch == target {
			return true
		}
	}
	return false
}

// SupportedArchitectures returns the deduplicated normalized architectures
// declared in Platforms, or nil when any platform entry is architecture-independent.
func (opt InstallOption) SupportedArchitectures() []string {
	if len(opt.Platforms) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(opt.Platforms))
	var arches []string
	for _, raw := range opt.Platforms {
		spec, err := ParsePlatformSpec(raw)
		if err != nil {
			continue
		}
		if spec.Arch == "" {
			return nil
		}
		if !seen[spec.Arch] {
			seen[spec.Arch] = true
			arches = append(arches, spec.Arch)
		}
	}
	return arches
}

// OptionsDisjointOnPlatforms reports whether two options can share an option
// id because selection never has to choose between them on one host: every
// pair of their platform specs targets a different OS family or, for options
// sharing a provider, a different explicit architecture or, when both have
// the same official flag, a different distribution. Two distribution specs
// can both match one host through ID_LIKE (Ubuntu matches `debian`), but
// selection always prefers the more specific one, so each host still resolves
// the id to exactly one option; the matching official flag keeps the
// channel's official marker true for whichever entry that is.
func OptionsDisjointOnPlatforms(a, b InstallOption) bool {
	if len(a.Platforms) == 0 || len(b.Platforms) == 0 {
		return false
	}
	sameProvider := strings.EqualFold(strings.TrimSpace(a.Provider), strings.TrimSpace(b.Provider))
	specsA := make([]PlatformSpec, 0, len(a.Platforms))
	for _, raw := range a.Platforms {
		spec, err := ParsePlatformSpec(raw)
		if err != nil {
			return false
		}
		specsA = append(specsA, spec)
	}
	specsB := make([]PlatformSpec, 0, len(b.Platforms))
	for _, raw := range b.Platforms {
		spec, err := ParsePlatformSpec(raw)
		if err != nil {
			return false
		}
		specsB = append(specsB, spec)
	}
	for _, sa := range specsA {
		for _, sb := range specsB {
			if sa.OSFamily() != sb.OSFamily() {
				continue
			}
			if sameProvider && sa.Arch != "" && sb.Arch != "" && sa.Arch != sb.Arch {
				continue
			}
			if sameProvider && a.Official == b.Official && sa.OSFamily() == "linux" && sa.Target != sb.Target && sa.Target != "linux" && sb.Target != "linux" {
				continue
			}
			return false
		}
	}
	return true
}
