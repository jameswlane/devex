package sdk

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// SchemaDialect is the JSON Schema dialect plugin config schemas are written in.
const SchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// Annotations the CLI acts on without knowing anything about the plugin.
const (
	// AnnotationSource marks a field whose value names something the plugin
	// will trust: a URL, repository, tap, remote or signing key. Its value is
	// the kind of source ("url", "repository", "tap", "remote", "key"), and
	// organization policy decides whether that source is allowed.
	AnnotationSource = "x-devex-source"
	// AnnotationOperandSources marks an item schema whose operands (packages,
	// or the id of an item without packages) are sources for some commands
	// only. It maps each such command to the kind of source: Docker's
	// {"pull": "image"} leaves the container name `restart` takes unmarked.
	AnnotationOperandSources = "x-devex-operand-sources"
	// AnnotationSourceParts marks a source that is written over several fields
	// of one section. It names the sibling fields that hold the prefix and the
	// options, so {"tool": "owner/repo", "backend": "github"} is the source
	// github:owner/repo.
	AnnotationSourceParts = "x-devex-source-parts"
	// AnnotationCommandSources marks an item schema whose plugin fetches URLs
	// that no request names. It maps each such command to the URLs built into
	// the plugin for it: Flatpak's add-flathub always adds the same remote.
	// Leave out a URL that only some uses of a command need, because
	// organization policy refuses the command when it refuses one of its URLs:
	// name such a command in AnnotationDescribedSources instead.
	AnnotationCommandSources = "x-devex-command-sources"
	// AnnotationDescribedSources marks an item schema whose plugin fetches a
	// built-in URL for some requests only. It lists the commands that can, and
	// for each of them describe reports every such URL the request would fetch
	// in Description.Downloads, without fetching one itself. Organization
	// policy asks describe before the command runs, and refuses the command
	// when it refuses a URL or when describe fails.
	AnnotationDescribedSources = "x-devex-described-sources"
	// AnnotationSecret marks a field whose value must be redacted in logs,
	// plans, errors and `devex config show`.
	AnnotationSecret = "x-devex-secret" // #nosec G101 -- the name of a schema annotation, not a credential
	// AnnotationCLIOwned marks a settings property the CLI consumes itself
	// and never forwards to the provider, so it is valid under
	// `plugins.<name>` but is not a flag the provider accepts.
	AnnotationCLIOwned = "x-devex-cli"
)

// SchemaTag is the struct tag that annotates a field for schema generation.
// Its parts are comma-separated, so a description cannot contain a comma:
//
//	Token string `json:"token,omitempty" devex:"secret,description=API token"`
//	Tap   string `json:"tap,omitempty" devex:"source=tap"`
//	Scope string `json:"scope,omitempty" devex:"enum=user|system"`
//	Name  string `json:"name" devex:"required"`
//	Env   map[string]string `json:"env,omitempty" devex:"keys=^[a-z_]+$"`
//
// A source that is written over several fields names its siblings:
//
//	Tool string `json:"tool" devex:"source=tool,prefix=backend,options=backend_options"`
//
// On an embedded ItemBase, or on the id of an item type without one, operands
// lists the commands whose operands are sources, each with the kind of source,
// fetches lists the commands that always fetch a URL built into the plugin, and
// describes lists those that fetch one for some requests only, which describe
// then reports:
//
//	sdk.ItemBase `devex:"operands=pull:image|install:image"`
//	sdk.ItemBase `devex:"fetches=add-example:https://example.com/example.repo"`
//	sdk.ItemBase `devex:"describes=install|ensure-installed"`
const SchemaTag = "devex"

// ItemBase carries the fields the CLI fills on every provider item: a
// provider's item type embeds it, directly or through PackagesItem. Only the
// fields a plugin adds belong in a catalog provider section; id, packages and
// options come from the catalog entry the CLI is acting on.
type ItemBase struct {
	ID       string         `json:"id" devex:"description=Identifier the plugin reports results under"`
	Packages []string       `json:"packages,omitempty" devex:"description=Package names or arguments this item installs"`
	Options  map[string]any `json:"options,omitempty" devex:"description=Per-item provider options"`
}

// DownloadItemBase is ItemBase for providers that download what an item
// names. An item without its own url is fetched from its packages, or its id,
// so both are marked as url sources and organization policy checks them; a
// value that is not a URL, such as a package name, names nothing remote and
// is not checked.
type DownloadItemBase struct {
	ID       string         `json:"id" devex:"source=url,description=Identifier the plugin reports results under; downloaded when the item has no url or packages"`
	Packages []string       `json:"packages,omitempty" devex:"source=url,description=Package names or URLs this item installs; downloaded when the item has no url"`
	Options  map[string]any `json:"options,omitempty" devex:"description=Per-item provider options"`
}

// PackagesItem is the default item type for simple package manager providers,
// and the shape every provider item decodes: it is ItemBase under its original
// name.
type PackagesItem = ItemBase

// SettingsBase carries the plugin-wide settings the CLI reads itself from
// `plugins.<name>` in the user's configuration. A provider's settings type
// embeds it to accept them; the generated settings schema always includes
// them, because the CLI consumes them and never forwards them to the plugin.
type SettingsBase struct {
	// Enabled set to false stops the CLI from running this plugin at all.
	Enabled *bool `json:"enabled,omitempty" devex:"description=Set to false to stop DevEx from running this plugin"`
}

// ConfigSchema is the decoded form of a plugin's config schema document, as
// `<plugin> --schema` prints it and the standard schema command returns it.
type ConfigSchema struct {
	Dialect    string             `json:"$schema,omitempty"`
	Title      string             `json:"title,omitempty"`
	Version    string             `json:"version,omitempty"`
	Type       string             `json:"type,omitempty"`
	Properties ConfigSchemaBodies `json:"properties"`
}

// ConfigSchemaBodies holds the two sections of a plugin's config schema.
type ConfigSchemaBodies struct {
	// Item is the provider section inside a catalog install option.
	Item map[string]any `json:"item,omitempty"`
	// Settings is the plugin-wide block under plugins.<name>.
	Settings map[string]any `json:"settings,omitempty"`
}

// SchemaDocument builds the config schema document for a provider whose
// request payloads decode into item and settings.
func SchemaDocument(name, version string, item, settings reflect.Type) map[string]any {
	doc := map[string]any{
		"$schema": SchemaDialect,
		"type":    "object",
		"properties": map[string]any{
			"item":     SchemaOf(item),
			"settings": withSettingsBase(SchemaOf(settings)),
		},
		"additionalProperties": false,
	}
	if name != "" {
		doc["title"] = name
	}
	if version != "" {
		doc["version"] = version
	}
	return doc
}

// withSettingsBase merges the settings every plugin accepts into a generated
// settings schema, so `plugins.<name>.enabled` validates whether or not the
// provider's own settings type embeds SettingsBase.
func withSettingsBase(schema map[string]any) map[string]any {
	base := SchemaOf(reflect.TypeOf(SettingsBase{}))
	baseProps, ok := base["properties"].(map[string]any)
	if !ok {
		return schema
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		// A settings type that is not an object cannot carry the base keys.
		return schema
	}
	for key, value := range baseProps {
		property, declared := props[key].(map[string]any)
		if !declared {
			if property, declared = value.(map[string]any); !declared {
				props[key] = value
				continue
			}
		}
		// The CLI consumes this key and never forwards it, whether or not the
		// provider's own settings type declares it, so a command-line flag of
		// the same name is not a provider setting.
		property[AnnotationCLIOwned] = true
		props[key] = property
	}
	return schema
}

// SchemaOf generates a JSON Schema for a Go type, following the json tags the
// plugin protocol decodes with and the devex tag's annotations.
func SchemaOf(t reflect.Type) map[string]any {
	return schemaFor(t, map[reflect.Type]bool{}, 0)
}

// maxSchemaDepth stops a pathological type graph from generating forever;
// nothing in a provider payload nests nearly this deep.
const maxSchemaDepth = 32

var (
	rawMessageType = reflect.TypeOf(json.RawMessage(nil))
	stringListType = reflect.TypeOf(StringList(nil))
)

func schemaFor(t reflect.Type, path map[reflect.Type]bool, depth int) map[string]any {
	if t == nil || depth > maxSchemaDepth {
		return map[string]any{}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t {
	case rawMessageType:
		// Raw JSON the plugin interprets itself.
		return map[string]any{}
	case stringListType:
		// StringList accepts one string or a list of them.
		return map[string]any{"oneOf": []any{
			map[string]any{"type": "string"},
			map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}}
	}
	if path[t] {
		// A recursive type: describe the recursion point as a plain object.
		return map[string]any{"type": "object"}
	}
	switch t.Kind() {
	case reflect.Struct:
		path[t] = true
		defer delete(path, t)
		return structSchema(t, path, depth)
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return map[string]any{"type": "object"}
		}
		return map[string]any{"type": "object", "additionalProperties": schemaFor(t.Elem(), path, depth+1)}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			// encoding/json writes a byte slice as a base64 string.
			return map[string]any{"type": "string"}
		}
		return map[string]any{"type": "array", "items": schemaFor(t.Elem(), path, depth+1)}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	default:
		// Interfaces and anything else accept any JSON value.
		return map[string]any{}
	}
}

func structSchema(t reflect.Type, path map[reflect.Type]bool, depth int) map[string]any {
	properties := map[string]any{}
	var required []string
	collectFields(t, path, depth, properties, &required)
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		sort.Strings(required)
		schema["required"] = required
	}
	operands, fetches, describes := commandSources(t)
	if len(operands) > 0 {
		schema[AnnotationOperandSources] = operands
	}
	if len(fetches) > 0 {
		schema[AnnotationCommandSources] = fetches
	}
	if len(describes) > 0 {
		schema[AnnotationDescribedSources] = describes
	}
	return schema
}

// commandSources returns what the fields of t declare per command: the kind of
// source its operands are, the URLs it fetches without being given them, and
// the commands whose URLs only describe can tell.
func commandSources(t reflect.Type) (operands, fetches map[string]any, describes []string) {
	operands, fetches = map[string]any{}, map[string]any{}
	for i := 0; i < t.NumField(); i++ {
		annotations := parseSchemaTag(t.Field(i).Tag.Get(SchemaTag))
		for command, kind := range annotations.operands {
			operands[command] = kind
		}
		for command, urls := range annotations.fetches {
			fetches[command] = urls
		}
		describes = append(describes, annotations.describes...)
	}
	return operands, fetches, describes
}

// schemaField is one struct field that encoding/json may read a name from.
type schemaField struct {
	reflect.StructField
	tagged bool
}

// collectFields fills properties from the fields of t.
func collectFields(t reflect.Type, path map[reflect.Type]bool, depth int, properties map[string]any, required *[]string) {
	visitFields(t, func(name string, field reflect.StructField) {
		property, annotations := fieldSchema(field, path, depth)
		if annotations.required {
			*required = append(*required, name)
		}
		properties[name] = property
	})
}

// visitFields calls visit for each field of t, flattening embedded structs the
// same way encoding/json promotes their fields: the least nested field of a
// name wins, then the one a json tag names, and a name still shared by two
// fields has none. A struct that embeds itself adds no fields the second time.
func visitFields(t reflect.Type, visit func(name string, field reflect.StructField)) {
	level, count := []reflect.Type{t}, map[reflect.Type]int{t: 1}
	visited, named := map[reflect.Type]bool{t: true}, map[string]bool{}
	for len(level) > 0 {
		var next []reflect.Type
		nextCount := map[reflect.Type]int{}
		found := map[string][]schemaField{}
		for _, embedded := range level {
			for i := 0; i < embedded.NumField(); i++ {
				field := embedded.Field(i)
				fieldType := pointedType(field.Type)
				// The exported fields of an unexported embedded struct count.
				if !field.IsExported() && (!field.Anonymous || fieldType.Kind() != reflect.Struct) {
					continue
				}
				name, tagged := jsonFieldName(field)
				if name == "-" {
					continue
				}
				if field.Anonymous && !tagged && fieldType.Kind() == reflect.Struct {
					if nextCount[fieldType]++; nextCount[fieldType] == 1 && !visited[fieldType] {
						next = append(next, fieldType)
					}
					continue
				}
				found[name] = append(found[name], schemaField{field, tagged})
				if count[embedded] > 1 {
					// A struct embedded twice at one depth hides its own fields.
					found[name] = append(found[name], schemaField{field, tagged})
				}
			}
		}
		for name, fields := range found {
			if named[name] {
				continue
			}
			named[name] = true
			if field, ok := dominantField(fields); ok {
				visit(name, field.StructField)
			}
		}
		for _, embedded := range next {
			visited[embedded] = true
		}
		level, count = next, nextCount
	}
}

// dominantField returns the field encoding/json reads among equally nested
// fields of one name: the only one, or the only one a json tag names.
func dominantField(fields []schemaField) (schemaField, bool) {
	if len(fields) > 1 {
		fields = slices.DeleteFunc(fields, func(field schemaField) bool { return !field.tagged })
	}
	if len(fields) != 1 {
		return schemaField{}, false
	}
	return fields[0], true
}

func pointedType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// fieldSchema describes one field with what its devex tag adds.
func fieldSchema(field reflect.StructField, path map[reflect.Type]bool, depth int) (map[string]any, schemaAnnotations) {
	fieldType := pointedType(field.Type)
	property := schemaFor(field.Type, path, depth+1)
	annotations := parseSchemaTag(field.Tag.Get(SchemaTag))
	if annotations.description != "" {
		property["description"] = annotations.description
	}
	if len(annotations.enum) > 0 {
		property["enum"] = annotations.enum
	}
	if annotations.keys != "" && fieldType.Kind() == reflect.Map && fieldType.Key().Kind() == reflect.String {
		property["propertyNames"] = map[string]any{"pattern": annotations.keys}
	}
	if annotations.secret {
		property[AnnotationSecret] = true
	}
	if annotations.source != "" {
		property[AnnotationSource] = annotations.source
		parts := map[string]any{}
		if annotations.prefix != "" {
			parts["prefix"] = annotations.prefix
		}
		if annotations.options != "" {
			parts["options"] = annotations.options
		}
		if len(parts) > 0 {
			property[AnnotationSourceParts] = parts
		}
	}
	return property, annotations
}

// jsonFieldName returns the name encoding/json uses for a field and whether a
// json tag named it.
func jsonFieldName(field reflect.StructField) (string, bool) {
	tag := field.Tag.Get("json")
	if tag == "-" {
		return "-", true
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "" {
		return field.Name, false
	}
	return name, true
}

type schemaAnnotations struct {
	required    bool
	secret      bool
	source      string
	description string
	enum        []string
	keys        string
	operands    map[string]string
	fetches     map[string][]string
	describes   []string
	prefix      string
	options     string
}

func parseSchemaTag(tag string) schemaAnnotations {
	var annotations schemaAnnotations
	for _, raw := range strings.Split(tag, ",") {
		part := strings.TrimSpace(raw)
		if part == "" {
			continue
		}
		key, value, hasValue := strings.Cut(part, "=")
		switch strings.TrimSpace(key) {
		case "required":
			annotations.required = true
		case "secret":
			annotations.secret = true
		case "source":
			// A bare `source` does not say what kind of source it is.
			annotations.source = "url"
			if hasValue && strings.TrimSpace(value) != "" {
				annotations.source = strings.TrimSpace(value)
			}
		case "description":
			annotations.description = strings.TrimSpace(value)
		case "operands":
			annotations.operands = map[string]string{}
			for _, entry := range strings.Split(value, "|") {
				if command, kind, ok := strings.Cut(strings.TrimSpace(entry), ":"); ok && command != "" && kind != "" {
					annotations.operands[command] = kind
				}
			}
		case "fetches":
			annotations.fetches = map[string][]string{}
			for _, entry := range strings.Split(value, "|") {
				if command, url, ok := strings.Cut(strings.TrimSpace(entry), ":"); ok && command != "" && url != "" {
					annotations.fetches[command] = append(annotations.fetches[command], url)
				}
			}
		case "describes":
			annotations.describes = splitOptions(value)
		case "prefix":
			annotations.prefix = strings.TrimSpace(value)
		case "options":
			annotations.options = strings.TrimSpace(value)
		case "keys":
			// A pattern keeps its spaces: one at either end can be meant.
			_, annotations.keys, _ = strings.Cut(raw, "=")
		case "enum":
			annotations.enum = splitOptions(value)
		}
	}
	return annotations
}

// splitOptions returns the non-empty values in a|b|c.
func splitOptions(value string) []string {
	var options []string
	for _, option := range strings.Split(value, "|") {
		if option = strings.TrimSpace(option); option != "" {
			options = append(options, option)
		}
	}
	return options
}
