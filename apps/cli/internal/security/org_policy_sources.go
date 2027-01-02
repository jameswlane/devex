package security

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/redact"
)

// SchemaLoader reads the config schema a plugin publishes. Organization
// policy finds the sources in a provider section through it, because the CLI
// knows nothing about a plugin's own fields.
type SchemaLoader interface {
	Load(ctx context.Context, plugin string) (*pluginschema.Doc, error)
}

// RequestDescriber is a SchemaLoader that can also run plugins, to ask what one
// request would download.
type RequestDescriber interface {
	SchemaLoader
	// InstalledPlugins lists the plugins present on this machine.
	InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata
	// DescribePlugin asks an installed plugin what req would change when run
	// with opts, without running it.
	DescribePlugin(ctx context.Context, plugin string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Description, error)
}

var schemaLoader struct {
	sync.RWMutex
	loader SchemaLoader
}

// SetSchemaLoader installs the loader organization policy reads plugin
// schemas with. The plugin bootstrap sets it; nil removes it, and then every
// provider section is refused while the policy has source rules.
func SetSchemaLoader(loader SchemaLoader) {
	schemaLoader.Lock()
	defer schemaLoader.Unlock()
	schemaLoader.loader = loader
}

func currentSchemaLoader() SchemaLoader {
	schemaLoader.RLock()
	defer schemaLoader.RUnlock()
	return schemaLoader.loader
}

// PlanDescriber returns the installed schema loader when it can also describe
// requests, or nil. A read-only command such as MCP planning installs one that
// must not run plugins; the check before the request runs still applies then.
func PlanDescriber() RequestDescriber {
	describer, _ := currentSchemaLoader().(RequestDescriber)
	return describer
}

const (
	sectionItem     = "item"
	sectionSettings = "settings"
)

// operandProviders are the plugins that take a source as an operand. A build
// whose schema doesn't mark those operands predates the annotation, so policy
// can't check what it would fetch. A plugin added since then needs no entry.
var operandProviders = map[string]bool{
	"package-manager-brew":     true,
	"package-manager-dnf":      true,
	"package-manager-docker":   true,
	"package-manager-flatpak":  true,
	"package-manager-mise":     true,
	"package-manager-nixflake": true,
	"package-manager-yum":      true,
}

// fetchingCommands are the commands known to fetch a URL built into their
// plugin. A build whose schema doesn't publish that URL predates the
// annotation. A command added since then needs no entry.
var fetchingCommands = map[string]string{
	"package-manager-flatpak": "add-flathub",
}

// RemovesOrQueries reports whether command removes or looks up what it names,
// which policy never prevents.
func RemovesOrQueries(command string) bool {
	switch command {
	case sdk.CommandUninstall, "remove", sdk.CommandIsInstalled, "remove-repository":
		return true
	default:
		return false
	}
}

// fetchesNothing reports whether an operand provider's command can't fetch
// what it names, so a plugin too old to mark its operands can still run it.
func fetchesNothing(command string) bool {
	switch command {
	case "remote-remove", "rmi", "status":
		return true
	default:
		return RemovesOrQueries(command)
	}
}

// HasSourceRules reports whether the policy restricts sources at all. A
// policy without source rules allows every source, so it never needs a
// plugin's schema.
func (p *OrgPolicy) HasSourceRules() bool {
	return len(p.Sources.Allow) > 0 || len(p.Sources.Deny) > 0
}

// checkSection checks every value plugin's schema marks x-devex-source in
// its settings against the source rules.
func (p *OrgPolicy) checkSection(ctx context.Context, plugin, section string, value any) error {
	return p.checkSources(ctx, plugin, section, "", value)
}

// checkItem checks every source in an item command acts on: the values the
// plugin's schema marks x-devex-source, and the operands it marks as sources
// for this command.
func (p *OrgPolicy) checkItem(ctx context.Context, plugin, command string, item any) error {
	return p.checkSources(ctx, plugin, sectionItem, command, item)
}

// checkCommand checks the URLs that command fetches without the request naming
// them, as plugin's schema publishes them. When the schema can't be read, only
// a command known to fetch one is refused: most commands fetch none, and
// checkItem refuses the items itself.
func (p *OrgPolicy) checkCommand(ctx context.Context, plugin, command string) error {
	if !p.HasSourceRules() {
		return nil
	}
	known := fetchingCommands[plugin] == command
	doc, err := (*pluginschema.Doc)(nil), fmt.Errorf("%w: no plugin runner is available", pluginschema.ErrUnavailable)
	if loader := currentSchemaLoader(); loader != nil {
		doc, err = loader.Load(ctx, plugin)
	}
	if err != nil {
		if known {
			return p.unreadableSection(plugin, sectionItem, err)
		}
		return nil
	}
	var urls []string
	if doc != nil {
		fetches, _ := doc.Item[sdk.AnnotationCommandSources].(map[string]any)
		urls = texts(fetches[command])
	}
	if known && len(urls) == 0 {
		return fmt.Errorf("organization policy %s %s refuses to run %s %s: the installed plugin is too old to say what the command downloads; run 'devex plugin update %s' while online, then retry",
			p.DisplayName(), p.Version, plugin, command, plugin)
	}
	for _, url := range urls {
		if err := p.checkSource(url); err != nil {
			return err
		}
	}
	return nil
}

// CheckRequestDownloads checks the URLs built into plugin that it would fetch
// for this request only, such as an installer for a missing tool. It asks
// plugins to describe the request when the plugin's schema says that describe
// names them, and refuses the request when that fails. A plugin released before
// the annotation says nothing, so its requests run as they did.
func (p *OrgPolicy) CheckRequestDownloads(ctx context.Context, plugins RequestDescriber, plugin string, req sdk.Request, opts sdk.PluginRunOptions) error {
	if p == nil || !p.HasSourceRules() {
		return nil
	}
	doc, err := plugins.Load(ctx, plugin)
	if err != nil || doc == nil {
		// Only the schema says whether describe has an answer; a schema that
		// can't be read refuses the sources a request names in checkSources.
		return nil //nolint:nilerr // checkSources refuses the sources, see above
	}
	if !slices.Contains(texts(doc.Item[sdk.AnnotationDescribedSources]), req.Command) {
		return nil
	}
	req.Options.AllowPartial = false
	description, err := plugins.DescribePlugin(ctx, plugin, req, opts)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &undescribedError{fmt.Errorf("organization policy %s %s refuses to run %s %s: the plugin could not say what it would download: %w",
			p.DisplayName(), p.Version, plugin, req.Command, err)}
	}
	return p.CheckDescription(description)
}

// undescribedError marks a request refused because its plugin gave no answer,
// rather than because the policy denies one of its downloads.
type undescribedError struct{ error }

func (e *undescribedError) Unwrap() error { return e.error }

// CheckPlannedDownloads is CheckRequestDownloads for a plan, before anything
// runs. The run checks the request again, so a plugin that can't answer yet is
// left to that check. A module lookup that could not establish the gallery
// source must also block the plan.
func (p *OrgPolicy) CheckPlannedDownloads(ctx context.Context, plugin string, req sdk.Request, opts sdk.PluginRunOptions) error {
	plugins := PlanDescriber()
	if plugins == nil {
		return nil
	}
	err := p.CheckRequestDownloads(ctx, plugins, plugin, req, opts)
	var undescribed *undescribedError
	if errors.As(err, &undescribed) && (plugin != "tool-shell" || req.Command != "powershell-modules") {
		return nil
	}
	return err
}

// CheckDescription checks the URLs that a plugin's description says it would
// download, and those of their checksum files and signatures, against the source rules.
func (p *OrgPolicy) CheckDescription(description sdk.Description) error {
	if p == nil {
		return nil
	}
	if description.Partial && p.HasSourceRules() {
		return fmt.Errorf("organization policy %s cannot verify download sources from a partial preview", p.DisplayName())
	}
	for _, download := range description.Downloads {
		for _, url := range []string{download.URL, download.Verification.ChecksumURL, download.Verification.SignatureURL} {
			if url == "" {
				continue
			}
			if err := p.checkSource(url); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkSources refuses a section whose schema cannot be read, because the CLI
// cannot tell which of its values the plugin will trust.
func (p *OrgPolicy) checkSources(ctx context.Context, plugin, section, command string, value any) error {
	if p == nil || !p.HasSourceRules() {
		return nil
	}
	decoded, err := jsonValue(value)
	if err != nil {
		return p.unreadableSection(plugin, section, err)
	}
	if empty(decoded) {
		return nil
	}
	loader := currentSchemaLoader()
	if loader == nil {
		return p.unreadableSection(plugin, section, fmt.Errorf("%w: no plugin runner is available", pluginschema.ErrUnavailable))
	}
	doc, err := loader.Load(ctx, plugin)
	if err != nil {
		return p.unreadableSection(plugin, section, err)
	}
	var schema map[string]any
	if doc != nil {
		schema = doc.Item
		if section == sectionSettings {
			schema = doc.Settings
		}
	}
	if schema == nil {
		return p.unreadableSection(plugin, section, fmt.Errorf("%w: plugin %s publishes no %s schema", pluginschema.ErrUnavailable, plugin, section))
	}
	if section == sectionItem && operandProviders[plugin] && !fetchesNothing(command) && schema[sdk.AnnotationOperandSources] == nil {
		return fmt.Errorf("organization policy %s %s refuses to run %s %s: the installed plugin is too old to say which operands are sources; run 'devex plugin update %s' while online, then retry",
			p.DisplayName(), p.Version, plugin, command, plugin)
	}
	var sources []pluginschema.Source
	if section == sectionItem {
		if first, second, ok := sameField(decoded); ok {
			return fmt.Errorf("organization policy %s %s refuses the %s item: %q and %q name the same field, so its sources cannot be checked; keep one of them",
				p.DisplayName(), p.Version, plugin, first, second)
		}
		for _, item := range requestItems(schema, decoded) {
			marked := pluginschema.Sources(schema, item)
			sources = append(append(sources, marked...), operandSources(schema, command, item, marked)...)
		}
	} else {
		sources = pluginschema.Sources(schema, decoded)
	}
	for _, source := range sources {
		if local(source) {
			continue
		}
		if err := p.checkSourceNames(source.Value, source.Kind); err != nil {
			var denied *PolicyViolationError
			hidden := redact.Values(source.Value, pluginschema.SecretValues(schema, decoded))
			if hidden != source.Value && errors.As(err, &denied) {
				denied.Subject = hidden
			}
			return err
		}
	}
	return nil
}

// requestItems returns the items the plugin reads from item. A provider whose
// items run no command takes the words after -- as more operands, as the SDK
// does when it decodes the request.
func requestItems(schema map[string]any, item any) []any {
	items := []any{item}
	properties, _ := schema["properties"].(map[string]any)
	if field(properties, "command") != nil {
		return items
	}
	fields, _ := item.(map[string]any)
	for _, word := range texts(field(fields, "command")) {
		items = append(items, map[string]any{"id": word, "packages": []any{word}})
	}
	return items
}

// operandSources returns the sources an item's operands name when the schema
// marks them as sources for command. The operands are the package names. An
// item without packages has its id for an operand, unless the plugin reads one
// of its marked fields in place of the id.
func operandSources(schema map[string]any, command string, item any, marked []pluginschema.Source) []pluginschema.Source {
	kinds, _ := schema[sdk.AnnotationOperandSources].(map[string]any)
	kind, _ := kinds[command].(string)
	if kind == "" {
		return nil
	}
	fields, _ := item.(map[string]any)
	operands := texts(field(fields, "packages"))
	// Docker runs the image field in place of the id, and commands such as
	// add-repository read their url, project or key that way. An install of
	// any other kind still installs the id of an item that names a source.
	installs := command == sdk.CommandInstall || command == "ensure-installed" || command == "upgrade"
	replaced := (kind == "image" || !installs) &&
		slices.ContainsFunc(marked, func(source pluginschema.Source) bool { return source.Kind == kind })
	if len(operands) == 0 && !replaced {
		operands = texts(field(fields, "id"))
	}
	var sources []pluginschema.Source
	for _, operand := range operands {
		switch kind {
		case "tap":
			// user/repo/formula names a tap; a bare formula names none.
			parts := strings.Split(operand, "/")
			if len(parts) != 3 {
				continue
			}
			operand = parts[0] + "/" + parts[1]
		case "flake":
			// github:owner/repo names a source; git and nixpkgs#git come from
			// the user's flake registry.
			if !strings.Contains(operand, ":") {
				continue
			}
		case pluginschema.KindTool:
			if !pluginschema.ToolNamesRepository(operand) {
				continue
			}
		}
		sources = append(sources, pluginschema.Source{Kind: kind, Value: operand})
	}
	return sources
}

// sameField returns two keys of item that differ only in case. The plugin reads
// both into one field, so the value it keeps may not be the one checked here.
func sameField(item any) (first, second string, ok bool) {
	fields, _ := item.(map[string]any)
	keys := slices.Sorted(maps.Keys(fields))
	for i, key := range keys {
		for _, other := range keys[i+1:] {
			if strings.EqualFold(key, other) {
				return key, other, true
			}
		}
	}
	return "", "", false
}

// field returns the value of name in fields, matched without regard to case as
// the plugin's decoder matches it.
func field(fields map[string]any, name string) any {
	if value, ok := fields[name]; ok {
		return value
	}
	for key, value := range fields {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return nil
}

// texts returns the non-empty strings in a string or list of strings.
func texts(value any) []string {
	list, ok := value.([]any)
	if !ok {
		list = []any{value}
	}
	var out []string
	for _, element := range list {
		if text, ok := element.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return out
}

// sourceNames returns the other names of a source, in the form sourceRule
// gives a rule, so a rule matches however the source was written.
func sourceNames(source, kind string) []string {
	switch kind {
	case "image":
		names := imageNames(source)
		if last := source[strings.LastIndex(source, "/")+1:]; !strings.ContainsAny(last, ":@") {
			// Docker pulls :latest when a reference has no tag or digest.
			for _, name := range slices.Clone(names) {
				names = append(names, name+":latest")
			}
		}
		return names
	case "context":
		if strings.HasPrefix(source, githubContext) {
			return []string{"https://" + source}
		}
		return nil
	case "tap":
		return []string{strings.ToLower(source)}
	case "flake":
		names := []string{sourceRule(source, kind)}
		// git+https://host/repo is fetched from https://host/repo.
		scheme, _, _ := strings.Cut(source, ":")
		if transport, _, ok := strings.Cut(scheme, "+"); ok {
			names = append(names, normalizePolicyURL(source[len(transport)+1:]))
		}
		return names
	case pluginschema.KindTool:
		return toolNames(source)
	default:
		return nil
	}
}

// forges are the hosts whose repositories a tool names by owner/repo.
var forges = map[string]string{"github": "github.com", "gitlab": "gitlab.com", "forgejo": "codeberg.org"}

// toolNames returns the names of the repository a mise tool comes from, so one
// rule matches it whatever the backend. All of ubi:o/r, aqua:o/r and go:github.com/o/r
// are github:o/r and https://github.com/o/r.
func toolNames(tool string) []string {
	backend, id, options := pluginschema.SplitTool(tool)
	host, _, _ := strings.Cut(id, "/")
	var address string
	if scheme, rest, ok := strings.Cut(id, "://"); ok {
		// git+https://host/repo is fetched from https://host/repo.
		address = scheme[strings.LastIndex(scheme, "+")+1:] + "://" + rest
	} else if strings.Contains(host, ".") {
		address = "https://" + id
	} else {
		forge := backend
		switch backend {
		case "ubi":
			// ubi fetches from another forge when its provider option says so.
			forge = cmp.Or(strings.ToLower(options["provider"]), "github")
		case "aqua", "npm", "pipx":
			forge = "github"
		}
		if forges[forge] == "" {
			return nil
		}
		address = "https://" + forges[forge] + "/" + id
	}
	address = sourceRule(address, pluginschema.KindTool)
	names := []string{address}
	for forge, host := range forges {
		if repository, ok := strings.CutPrefix(address, "https://"+host+"/"); ok {
			names = append(names, forge+":"+repository)
		}
	}
	return names
}

// sourceRule returns a rule in the form sourceNames gives the names of a kind.
// Homebrew ignores the case of a tap, a Git host the case of an owner and
// repository, and Docker the case of a registry.
func sourceRule(rule, kind string) string {
	rule = strings.TrimSpace(rule)
	switch kind {
	case "image":
		registry, rest, qualified := strings.Cut(rule, "/")
		if !qualified {
			return rule
		}
		registry = strings.ToLower(registry)
		if registry == "index.docker.io" {
			registry = "docker.io"
		}
		return registry + "/" + rest
	case "tap":
		return strings.ToLower(rule)
	case "flake":
		scheme, rest, _ := strings.Cut(rule, ":")
		if strings.EqualFold(scheme, "github") || strings.EqualFold(scheme, "gitlab") {
			return strings.ToLower(scheme) + ":" + foldRepository(rest)
		}
	case pluginschema.KindTool:
		if forge, repository, ok := strings.Cut(rule, ":"); ok && forges[strings.ToLower(forge)] != "" {
			return strings.ToLower(forge) + ":" + foldRepository(repository)
		}
		address := normalizePolicyURL(rule)
		for _, host := range forges {
			if repository, ok := strings.CutPrefix(address, "https://"+host+"/"); ok {
				return "https://" + host + "/" + foldRepository(repository)
			}
		}
		return address
	}
	return normalizePolicyURL(rule)
}

// foldRepository lowercases the owner and repository that start a forge
// reference. A ref, query or fragment after them keeps its case, which can
// select something else.
func foldRepository(reference string) string {
	slashes := 0
	for i, char := range reference {
		if char == '/' {
			slashes++
		}
		if slashes == 2 || char == '?' || char == '#' {
			return strings.ToLower(reference[:i]) + reference[i:]
		}
	}
	return strings.ToLower(reference)
}

// imageNames returns the names Docker resolves an image reference to:
// postgres:16 is also library/postgres:16 and docker.io/library/postgres:16.
func imageNames(image string) []string {
	const hub = "docker.io/"
	registry, rest, qualified := strings.Cut(image, "/")
	// As Docker does, take the first part for a registry only when it looks
	// like a host.
	if !qualified || (!strings.ContainsAny(registry, ".:") && registry != "localhost") {
		registry, rest = "docker.io", image
	}
	registry = strings.ToLower(registry)
	if registry != "docker.io" && registry != "index.docker.io" {
		return []string{registry + "/" + rest}
	}
	short, official := strings.CutPrefix(rest, "library/")
	if !official && strings.Contains(rest, "/") {
		return []string{rest, hub + rest}
	}
	return []string{short, "library/" + short, hub + "library/" + short}
}

// local reports whether a url or key source names nothing remote: a value
// without a scheme, such as a package name or a local file, that a download
// provider reads in place of a URL. A Docker build context can also be a Git
// repository written github.com/owner/repo or git@host:owner/repo.
func local(source pluginschema.Source) bool {
	if strings.Contains(source.Value, "://") {
		return false
	}
	switch source.Kind {
	case "url", "key":
		return true
	case "context":
		return !strings.HasPrefix(source.Value, githubContext) && !strings.HasPrefix(source.Value, "git@")
	default:
		return false
	}
}

const githubContext = "github.com/"

func (p *OrgPolicy) unreadableSection(plugin, section string, cause error) error {
	if plugin == "" {
		return fmt.Errorf("organization policy %s %s refuses a provider %s section with no plugin: its sources cannot be checked (%w)",
			p.DisplayName(), p.Version, section, cause)
	}
	return fmt.Errorf("organization policy %s %s refuses the %s %s section: its sources cannot be checked (%w); install the plugin with 'devex plugin install %s' while online, or contact your administrator",
		p.DisplayName(), p.Version, plugin, section, cause, plugin)
}

// jsonValue widens a section to the shape the schema walker reads: the value
// as it would arrive in a plugin request.
func jsonValue(value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	var raw []byte
	switch typed := value.(type) {
	case json.RawMessage:
		raw = typed
	case []byte:
		raw = typed
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		raw = encoded
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, err
	}
	return decoded, nil
}

func empty(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case map[string]any:
		return len(typed) == 0
	case []any:
		return len(typed) == 0
	}
	return false
}
