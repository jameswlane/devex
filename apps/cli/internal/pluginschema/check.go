package pluginschema

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Finding is one configuration problem a plugin's own schema found, or one
// section the CLI could not check at all.
type Finding struct {
	// Plugin owns the schema the section was checked against.
	Plugin string
	// File is the configuration file the section came from, when known.
	File string
	// App is the application whose install option carried the section, for a
	// catalog provider section.
	App string
	// Field locates the section, plus a JSON pointer into it:
	// "plugins.package-manager-brew/tap".
	Field string
	// Message says what is wrong.
	Message string
	// Unvalidated marks a section the CLI could not check, because the plugin
	// is not installed or could not be asked. The section is never dropped.
	Unvalidated bool
}

// String renders a finding the way the CLI reports it.
func (f Finding) String() string {
	location := f.Field
	if f.App != "" {
		location = f.App + " " + location
	}
	if f.File != "" {
		location = f.File + ": " + location
	}
	return location + ": " + f.Message
}

// Checker validates configuration sections against the schemas their plugins
// own.
type Checker struct {
	store *Store
}

// NewChecker returns a checker reading schemas through store.
func NewChecker(store *Store) *Checker {
	return &Checker{store: store}
}

// CheckSettings validates each `plugins.<name>` block in the user's
// configuration against that plugin's settings schema.
func (c *Checker) CheckSettings(ctx context.Context, file string, blocks map[string]map[string]any) []Finding {
	var findings []Finding
	for _, plugin := range sortedBlockNames(blocks) {
		block := blocks[plugin]
		field := "plugins." + plugin
		doc, err := c.load(ctx, plugin)
		if err != nil {
			findings = append(findings, unvalidated(plugin, file, "", field, err))
			continue
		}
		if doc.Settings == nil {
			findings = append(findings, Finding{
				Plugin: plugin, File: file, Field: field, Unvalidated: true,
				Message: fmt.Sprintf("plugin %s declares no settings schema; this block was not checked", plugin),
			})
			continue
		}
		for _, issue := range ValidateShape(doc.Settings, toAny(block)) {
			findings = append(findings, Finding{
				Plugin:  plugin,
				File:    file,
				Field:   field + issue.Pointer,
				Message: issue.Message,
			})
		}
	}
	return findings
}

// CheckPluginCommand validates the flags of a catalog or template plugin
// command, such as "package-manager-docker@0.1.9 ensure-installed --add-user",
// against the plugin's settings schema. Those flags are the provider section a
// plugin step carries today, and the plugin refuses an unknown one at run
// time; checking the schema first reports it before anything is installed.
func (c *Checker) CheckPluginCommand(ctx context.Context, file, app, field, command string) []Finding {
	plugin, args, err := types.ParsePluginCommand(command)
	if err != nil {
		// Malformed commands are reported by application-graph validation.
		return nil
	}
	request, err := sdk.RequestFromArgs(args[0], args[1:])
	if err != nil {
		return []Finding{{Plugin: plugin, File: file, App: app, Field: field, Message: err.Error()}}
	}
	settings := decodeSettings(request.Settings)
	if len(settings) == 0 {
		return nil
	}
	doc, loadErr := c.load(ctx, plugin)
	if loadErr != nil {
		// The plugin an install option names is absent until that option
		// runs. The caller decides whether the unchecked flags are worth
		// reporting: on a fresh machine, those of every catalog command are.
		return []Finding{unvalidated(plugin, file, app, field, loadErr)}
	}
	if doc.Settings == nil {
		return []Finding{unvalidated(plugin, file, app, field, fmt.Errorf("%w: plugin %s declares no settings schema", ErrUnavailable, plugin))}
	}
	if minimum := types.PluginCommandMinVersion(command); olderThan(doc.Version, minimum) {
		// The step names a newer plugin than this machine has, and the
		// install updates the plugin before running it. These flags will meet
		// that release's schema, not the one installed here.
		return []Finding{unvalidated(plugin, file, app, field, fmt.Errorf("%w: plugin %s %s is installed, but this needs %s or newer", ErrUnavailable, plugin, doc.Version, minimum))}
	}
	// Flags reach the provider, not the CLI, and they carry text: validate
	// them the way the provider decodes them.
	schema := providerSchema(doc.Settings)
	var findings []Finding
	for _, issue := range ValidateShape(schema, flagValues(schema, settings)) {
		findings = append(findings, Finding{
			Plugin:  plugin,
			File:    file,
			App:     app,
			Field:   field + issue.Pointer,
			Message: flagMessage(issue),
		})
	}
	return findings
}

// OmitsRepoID reports whether an item should omit the optional repository
// hint. YUM and Zypper use it only for diagnostics, so a plugin without that
// field can still install and inspect the package.
func (d *Doc) OmitsRepoID() bool {
	if d.Plugin != "package-manager-yum" && d.Plugin != "package-manager-zypper" {
		return false
	}
	properties, _ := d.Item["properties"].(map[string]any)
	return properties["repo_id"] == nil
}

// CheckProviderSection validates the provider-owned section of a catalog
// install option against that provider plugin's item schema. When the plugin is
// not installed yet, the section is reported as unvalidated, as
// CheckPluginCommand does. A plugin without an item schema takes only the
// packages and options the CLI checks itself, so only other fields are.
func (c *Checker) CheckProviderSection(ctx context.Context, file, app, field, provider string, section map[string]any) []Finding {
	if len(section) == 0 || provider == "" || provider == types.InstallMethodPlugin {
		return nil
	}
	plugin := "package-manager-" + provider
	doc, err := c.load(ctx, plugin)
	if err != nil {
		return []Finding{unvalidated(plugin, file, app, field, err)}
	}
	if doc.Item == nil {
		if !types.HasStructuredProviderFields(section) {
			return nil
		}
		return []Finding{unvalidated(plugin, file, app, field, fmt.Errorf("%w: plugin %s declares no item schema", ErrUnavailable, plugin))}
	}
	var findings []Finding
	item := types.WithoutInstalledIDs(section)
	if doc.OmitsRepoID() {
		delete(item, "repo_id")
	}
	for _, issue := range ValidateShape(doc.Item, toAny(item)) {
		findings = append(findings, Finding{
			Plugin:  plugin,
			File:    file,
			App:     app,
			Field:   field + issue.Pointer,
			Message: issue.Message,
		})
	}
	return findings
}

// providerSchema is a settings schema without the properties the CLI consumes
// itself. A flag of such a name is not a provider setting, and the provider
// refuses it at run time, so validation must refuse it too.
func providerSchema(schema map[string]any) map[string]any {
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return schema
	}
	kept := make(map[string]any, len(properties))
	for name, property := range properties {
		if node, ok := property.(map[string]any); ok {
			if owned, ok := node[sdk.AnnotationCLIOwned].(bool); ok && owned {
				continue
			}
		}
		kept[name] = property
	}
	if len(kept) == len(properties) {
		return schema
	}
	copied := make(map[string]any, len(schema))
	for key, value := range schema {
		copied[key] = value
	}
	copied["properties"] = kept
	return copied
}

// flagValues converts the text a flag carries the way the provider's decoder
// does, so a valid `--add-user=false` is not reported as a type error. Only
// "true" and "false" are converted, which is the one coercion the SDK makes.
func flagValues(schema map[string]any, settings map[string]any) map[string]any {
	properties, ok := schema["properties"].(map[string]any)
	if !ok {
		return settings
	}
	converted := make(map[string]any, len(settings))
	for key, value := range settings {
		converted[key] = value
		text, isText := value.(string)
		if !isText {
			continue
		}
		declaration, _ := propertyFor(properties, key)
		property, ok := declaration.(map[string]any)
		if !ok {
			continue
		}
		if want, ok := property["type"].(string); !ok || want != "boolean" {
			continue
		}
		switch text {
		case "true":
			converted[key] = true
		case "false":
			converted[key] = false
		}
	}
	return converted
}

// flagMessage reports a settings issue in the words of the flag that set it,
// because that is what the configuration actually writes.
func flagMessage(issue Issue) string {
	key := strings.TrimPrefix(issue.Pointer, "/")
	if key == "" || strings.Contains(key, "/") {
		return issue.Message
	}
	flag := "--" + strings.ReplaceAll(key, "_", "-")
	if strings.HasPrefix(issue.Message, "unknown field") {
		message := strings.Replace(issue.Message, fmt.Sprintf("unknown field %q", key), fmt.Sprintf("unsupported flag %s", flag), 1)
		// The field names the plugin declares are typed as flags here.
		if accepted, list, found := strings.Cut(message, "this provider accepts "); found {
			names := strings.Split(list, ", ")
			for i, name := range names {
				names[i] = "--" + strings.ReplaceAll(name, "_", "-")
			}
			message = accepted + "this provider accepts " + strings.Join(names, ", ")
		}
		return message
	}
	return fmt.Sprintf("%s: %s", flag, issue.Message)
}

// RedactCommand returns a plugin command safe to write to a log: every flag
// value the plugin marked x-devex-secret is replaced, and when the plugin's
// schema cannot be read at all, which is the case the first time a command
// installs the plugin it runs, every flag value is replaced instead. A log
// file outlives the run and gets shared, so it never carries a value the CLI
// could not vouch for.
func (c *Checker) RedactCommand(ctx context.Context, command string) string {
	secrets, ok := c.secretFlags(ctx, command)
	if !ok {
		return RedactFlagValues(command)
	}
	if len(secrets) == 0 {
		return command
	}
	return redactFlags(command, func(key string) bool { return secrets[strings.ToLower(key)] })
}

// RedactKnownSecrets returns a plugin command with the flag values the plugin
// marked x-devex-secret replaced. When the plugin's schema cannot be read,
// flags whose names suggest a secret are replaced instead while ordinary flags
// stay readable, because the plan is worth reading only if it says what will
// run.
func (c *Checker) RedactKnownSecrets(ctx context.Context, command string) string {
	secrets, ok := c.secretFlags(ctx, command)
	if !ok {
		return RedactLikelySecrets(command)
	}
	if len(secrets) == 0 {
		return command
	}
	return redactFlags(command, func(key string) bool { return secrets[strings.ToLower(key)] })
}

// secretFlags names the settings a command's plugin marks secret, and reports
// whether its schema could be read at all.
func (c *Checker) secretFlags(ctx context.Context, command string) (map[string]bool, bool) {
	plugin, _, err := types.ParsePluginCommand(command)
	if err != nil {
		return nil, false
	}
	doc, err := c.load(ctx, plugin)
	if err != nil || doc.Settings == nil || olderThan(doc.Version, types.PluginCommandMinVersion(command)) {
		return nil, false
	}
	return SecretFields(doc.Settings), true
}

// RedactFlagValues replaces the value of every inline flag in a plugin
// command. It is what a caller shows when it cannot read the plugin's schema,
// and so cannot tell a secret value from any other.
func RedactFlagValues(command string) string {
	return redactFlags(command, func(string) bool { return true })
}

// RedactLikelySecrets replaces the value of inline flags whose names suggest a
// secret, leaving ordinary flags readable. It is used when no plugin schema
// can be read to tell which flags are marked x-devex-secret.
func RedactLikelySecrets(command string) string {
	return redactFlags(command, isLikelySecretFlag)
}

var likelySecretSubstrings = []string{
	"token",
	"password",
	"passwd",
	"passphrase",
	"secret",
	"credential",
	"api_key",
	"apikey",
	"access_key",
	"private_key",
}

func isLikelySecretFlag(key string) bool {
	lower := strings.ToLower(key)
	switch lower {
	case "env", "build_arg", "build_args":
		return true
	}
	for _, needle := range likelySecretSubstrings {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// RedactFlagValue hides an inline flag value in one already parsed argument.
func RedactFlagValue(arg string) string {
	if name, _, ok := strings.Cut(arg, "="); ok && strings.HasPrefix(name, "-") {
		return name + "=" + RedactedValue
	}
	return arg
}

// redactFlags works on the words sent to the plugin. Broken quoting makes
// the end of a secret unknowable, so withhold the entire command.
func redactFlags(command string, match func(key string) bool) string {
	plugin, args, err := types.ParsePluginCommand(command)
	if err != nil {
		return RedactedValue
	}
	if version := types.PluginCommandMinVersion(command); version != "" {
		plugin += "@" + version
	}
	for i, arg := range args {
		name, _, inline := strings.Cut(arg, "=")
		key := strings.TrimSpace(strings.TrimLeft(name, "-"))
		if inline && strings.HasPrefix(name, "-") && match(strings.ReplaceAll(key, "-", "_")) {
			args[i] = RedactFlagValue(arg)
		} else {
			args[i] = types.JoinCommandWords([]string{arg})
		}
	}
	return plugin + " " + strings.Join(args, " ")
}

// olderThan reports whether the installed plugin release is older than the one
// a step requires. An unreadable version on either side counts as older, so a
// schema that may not be the right one is never used to refuse a command.
func olderThan(installed, required string) bool {
	if required == "" {
		return false
	}
	want, err := semver.NewVersion(required)
	if err != nil {
		return false
	}
	have, err := semver.NewVersion(installed)
	if err != nil {
		return true
	}
	return have.LessThan(want)
}

func (c *Checker) load(ctx context.Context, plugin string) (*Doc, error) {
	if c == nil || c.store == nil {
		return nil, fmt.Errorf("%w: no plugin schemas are available", ErrUnavailable)
	}
	return c.store.Load(ctx, plugin)
}

// SecretsOf returns a copy of a plugin block with its secret values replaced.
// A block whose schema cannot be read is redacted whole, because the CLI
// cannot tell which of its values are secret.
func (c *Checker) SecretsOf(ctx context.Context, plugin string, block map[string]any) any {
	doc, err := c.load(ctx, plugin)
	if err != nil || doc.Settings == nil {
		return RedactAll(toAny(block))
	}
	return Redact(doc.Settings, toAny(block))
}

// HasSources reports whether item or settings carries any value annotated
// x-devex-source in plugin's schema. checked is false when the plugin's schema
// cannot be loaded, so callers can fall back to generic heuristics.
func (c *Checker) HasSources(ctx context.Context, plugin string, item, settings map[string]any) (hasSources, checked bool) {
	doc, err := c.load(ctx, plugin)
	if err != nil || doc == nil {
		return false, false
	}
	checkedAny := false
	if doc.Item != nil {
		checkedAny = true
		if len(item) > 0 && len(Sources(doc.Item, normalizeSchemaValue(item))) > 0 {
			return true, true
		}
	}
	if doc.Settings != nil {
		checkedAny = true
		if len(settings) > 0 && len(Sources(doc.Settings, normalizeSchemaValue(settings))) > 0 {
			return true, true
		}
	}
	return false, checkedAny
}

func normalizeSchemaValue(block map[string]any) any {
	if len(block) == 0 {
		return nil
	}
	raw, err := json.Marshal(block)
	if err != nil {
		return block
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return block
	}
	return decoded
}

func unvalidated(plugin, file, app, field string, err error) Finding {
	message := fmt.Sprintf("not checked: %s", strings.TrimPrefix(err.Error(), ErrUnavailable.Error()+": "))
	if !errors.Is(err, ErrUnavailable) {
		message = err.Error()
	}
	return Finding{Plugin: plugin, File: file, App: app, Field: field, Message: message, Unvalidated: true}
}

func sortedBlockNames(blocks map[string]map[string]any) []string {
	names := make([]string, 0, len(blocks))
	for name := range blocks {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// toAny widens a decoded YAML mapping so the validator sees one value shape.
// A nil mapping must arrive as a nil any, not as a typed nil, so the validator
// treats an absent section as absent.
func toAny(block map[string]any) any {
	if block == nil {
		return nil
	}
	return block
}

func decodeSettings(raw []byte) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil
	}
	return settings
}
