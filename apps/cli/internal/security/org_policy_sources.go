package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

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
// one of its sections against the source rules. A section whose schema
// cannot be read is refused, because the CLI cannot tell which of its values
// the plugin will trust.
func (p *OrgPolicy) checkSection(ctx context.Context, plugin, section string, value any) error {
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
	for _, source := range pluginschema.Sources(schema, decoded) {
		if local(source) {
			continue
		}
		if err := p.checkSource(source.Value); err != nil {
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
