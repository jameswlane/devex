package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

const (
	sectionItem     = "item"
	sectionSettings = "settings"
)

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
	sources := pluginschema.Sources(schema, decoded)
	if section == sectionItem {
		sources = append(sources, operandSources(schema, command, decoded)...)
	}
	for _, source := range sources {
		if local(source) {
			continue
		}
		var aliases []string
		switch source.Kind {
		case "image":
			aliases = imageNames(source.Value)
		case "flake":
			// git+https://host/repo is fetched from https://host/repo.
			scheme, _, _ := strings.Cut(source.Value, ":")
			if transport, _, ok := strings.Cut(scheme, "+"); ok {
				aliases = []string{normalizePolicyURL(source.Value[len(transport)+1:])}
			}
		}
		if err := p.checkSourceNames(source.Value, aliases); err != nil {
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

// operandSources returns the sources an item's operands name when the schema
// marks them as sources for command. The operands are the package names, or the
// id of an item without packages, as a plugin reads them.
func operandSources(schema map[string]any, command string, item any) []pluginschema.Source {
	kinds, _ := schema[sdk.AnnotationOperandSources].(map[string]any)
	kind, _ := kinds[command].(string)
	if kind == "" {
		return nil
	}
	fields, _ := item.(map[string]any)
	field := func(name string) any {
		if value, ok := fields[name]; ok {
			return value
		}
		// The plugin's decoder ignores case in field names.
		for key, value := range fields {
			if strings.EqualFold(key, name) {
				return value
			}
		}
		return nil
	}
	operands := texts(field("packages"))
	if len(operands) == 0 {
		operands = texts(field("id"))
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
		}
		sources = append(sources, pluginschema.Source{Kind: kind, Value: operand})
	}
	return sources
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

// imageNames returns the names Docker resolves an image reference to, so a
// rule matches however the image was written: postgres:16 is also
// library/postgres:16 and docker.io/library/postgres:16.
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
// provider reads in place of a URL.
func local(source pluginschema.Source) bool {
	return (source.Kind == "url" || source.Kind == "key") && !strings.Contains(source.Value, "://")
}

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
