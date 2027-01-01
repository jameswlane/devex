package pluginschema

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Issue is one schema violation, located by a JSON pointer into the section
// that was validated.
type Issue struct {
	// Pointer is a JSON pointer relative to the validated section, such as
	// "/tap" or "/sources/0/url". It is empty for the section itself.
	Pointer string
	// Message says what is wrong, in the words a user can act on.
	Message string
}

// String renders an issue as "<pointer>: <message>".
func (i Issue) String() string {
	if i.Pointer == "" {
		return i.Message
	}
	return i.Pointer + ": " + i.Message
}

// Validate checks value against a plugin-owned schema and returns every
// violation. It implements the subset of JSON Schema the SDK generates: type,
// properties, additionalProperties, propertyNames (pattern only), required,
// items, enum and oneOf. An empty
// schema accepts any value, which is how a plugin says a field is free-form.
func Validate(schema map[string]any, value any) []Issue {
	issues := validate(schema, value, "", 0, false)
	sort.SliceStable(issues, func(a, b int) bool { return issues[a].Pointer < issues[b].Pointer })
	return issues
}

// maxValidationDepth matches the generator's nesting limit.
const maxValidationDepth = 64

// validate reports every violation under pointer. A field the plugin marked
// x-devex-secret is checked at the field itself and never descended into, so
// neither a message nor a pointer can disclose anything the value holds.
func validate(schema map[string]any, value any, pointer string, depth int, secret bool) []Issue {
	if len(schema) == 0 || depth > maxValidationDepth {
		return nil
	}
	secret = secret || isSecret(schema)
	if options, ok := schema["oneOf"].([]any); ok {
		return validateOneOf(options, value, pointer, depth, secret)
	}
	var issues []Issue
	if want, ok := schema["type"].(string); ok {
		if message := checkType(want, value, secret); message != "" {
			return []Issue{{Pointer: pointer, Message: message}}
		}
	}
	if allowed, ok := schema["enum"].([]any); ok {
		if message := checkEnum(allowed, value); message != "" {
			issues = append(issues, Issue{Pointer: pointer, Message: message})
		}
	}
	var inside []Issue
	switch typed := value.(type) {
	case map[string]any:
		inside = validateObject(schema, typed, pointer, depth, secret)
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, element := range typed {
				inside = append(inside, validate(items, element, fmt.Sprintf("%s/%d", pointer, i), depth+1, secret)...)
			}
		}
	}
	if !secret {
		return append(issues, inside...)
	}
	// What is wrong inside a secret value is reported at the value itself: a
	// pointer or a message from within it could name what it holds.
	if len(inside) > 0 {
		issues = append(issues, Issue{Pointer: pointer, Message: "does not match what this plugin accepts here"})
	}
	return issues
}

// ValidateShape checks value against a schema without applying the schema's
// top-level `required`. Settings reach a provider from two places, the
// `plugins.<name>` block and the flags of a catalog command, so neither one
// alone has to carry every required setting; what each must get right is the
// names and the types.
func ValidateShape(schema map[string]any, value any) []Issue {
	return Validate(withoutRequired(schema), value)
}

// withoutRequired copies a schema without its top-level required list. Nested
// objects keep theirs: a mapping given at all is given whole.
func withoutRequired(schema map[string]any) map[string]any {
	if _, present := schema["required"]; !present {
		return schema
	}
	copied := make(map[string]any, len(schema))
	for key, value := range schema {
		if key == "required" {
			continue
		}
		copied[key] = value
	}
	return copied
}

// isSecret reports whether a schema node carries the x-devex-secret
// annotation.
func isSecret(schema map[string]any) bool {
	flag, ok := schema[sdk.AnnotationSecret].(bool)
	return ok && flag
}

func validateObject(schema map[string]any, value map[string]any, pointer string, depth int, secret bool) []Issue {
	var issues []Issue
	properties, _ := schema["properties"].(map[string]any)
	keyPattern := propertyNamesPattern(schema)
	for _, key := range sortedKeys(value) {
		if keyPattern != nil && !keyPattern.MatchString(key) {
			issues = append(issues, Issue{
				Pointer: pointer + "/" + escapePointer(key),
				Message: fmt.Sprintf("key %q does not match the pattern %s", key, keyPattern.String()),
			})
			continue
		}
		declaration, known := propertyFor(properties, key)
		if child, ok := declaration.(map[string]any); ok {
			issues = append(issues, validate(child, value[key], pointer+"/"+escapePointer(key), depth+1, secret)...)
			continue
		}
		if known {
			// Declared with a non-object schema (true/{}): anything goes.
			continue
		}
		switch additional := schema["additionalProperties"].(type) {
		case bool:
			if !additional {
				issues = append(issues, Issue{
					Pointer: pointer + "/" + escapePointer(key),
					Message: unknownFieldMessage(key, properties),
				})
			}
		case map[string]any:
			issues = append(issues, validate(additional, value[key], pointer+"/"+escapePointer(key), depth+1, secret)...)
		}
	}
	if required, ok := schema["required"].([]any); ok {
		for _, entry := range required {
			name, ok := entry.(string)
			if !ok {
				continue
			}
			if !hasProperty(value, name) {
				issues = append(issues, Issue{
					Pointer: pointer + "/" + escapePointer(name),
					Message: "is required",
				})
			}
		}
	}
	return issues
}

// propertyNamesPattern compiles the propertyNames pattern a schema constrains
// its keys with. A missing or uncompilable pattern constrains nothing: the
// plugin still checks its own keys before it uses them.
func propertyNamesPattern(schema map[string]any) *regexp.Regexp {
	names, ok := schema["propertyNames"].(map[string]any)
	if !ok {
		return nil
	}
	pattern, ok := names["pattern"].(string)
	if !ok || pattern == "" {
		return nil
	}
	compiled, err := regexp.Compile(pattern)
	if err != nil {
		return nil
	}
	return compiled
}

// validateOneOf accepts the value when any branch accepts it, and otherwise
// reports the branch types it could have matched.
func validateOneOf(options []any, value any, pointer string, depth int, secret bool) []Issue {
	var types []string
	for _, option := range options {
		branch, ok := option.(map[string]any)
		if !ok {
			continue
		}
		if len(validate(branch, value, pointer, depth+1, secret)) == 0 {
			return nil
		}
		if want, ok := branch["type"].(string); ok {
			types = append(types, want)
		}
	}
	if len(types) == 0 {
		return []Issue{{Pointer: pointer, Message: "is not an accepted value"}}
	}
	return []Issue{{Pointer: pointer, Message: fmt.Sprintf("expected %s, got %s", strings.Join(types, " or "), describeValue(value, secret))}}
}

func checkType(want string, value any, secret bool) string {
	if value == nil {
		// An absent or empty YAML value does not contradict a type.
		return ""
	}
	switch want {
	case "object":
		if _, ok := value.(map[string]any); ok {
			return ""
		}
	case "array":
		if _, ok := value.([]any); ok {
			return ""
		}
	case "string":
		if _, ok := value.(string); ok {
			return ""
		}
	case "boolean":
		if _, ok := value.(bool); ok {
			return ""
		}
	case "integer":
		switch typed := value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return ""
		case float64:
			if typed == math.Trunc(typed) {
				return ""
			}
			return fmt.Sprintf("expected integer, got %s", describeValue(value, secret))
		}
	case "number":
		switch value.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			return ""
		}
	default:
		return ""
	}
	return fmt.Sprintf("expected %s, got %s", want, describeValue(value, secret))
}

func checkEnum(allowed []any, value any) string {
	if value == nil {
		return ""
	}
	options := make([]string, 0, len(allowed))
	for _, option := range allowed {
		if fmt.Sprint(option) == fmt.Sprint(value) {
			return ""
		}
		options = append(options, fmt.Sprint(option))
	}
	return fmt.Sprintf("must be one of %s", strings.Join(options, ", "))
}

// unknownFieldMessage names the closest declared field, because a misspelled
// key is the common case.
func unknownFieldMessage(key string, properties map[string]any) string {
	message := fmt.Sprintf("unknown field %q", key)
	if nearest := NearestKey(key, properties); nearest != "" {
		return message + fmt.Sprintf("; did you mean %q?", nearest)
	}
	if len(properties) == 0 {
		return message
	}
	return message + "; this provider accepts " + strings.Join(sortedKeys(properties), ", ")
}

// NearestKey returns a declared field within one edit of key.
func NearestKey(key string, properties map[string]any) string {
	for _, candidate := range sortedKeys(properties) {
		if strings.EqualFold(candidate, key) || withinOneEdit(strings.ToLower(key), strings.ToLower(candidate)) {
			return candidate
		}
	}
	return ""
}

// withinOneEdit reports whether a and b differ by one insertion, deletion, substitution
// or swap of adjacent letters.
func withinOneEdit(a, b string) bool {
	if len(a) < len(b) {
		a, b = b, a
	}
	if len(a)-len(b) > 1 {
		return false
	}
	for i := 0; i < len(b); i++ {
		if a[i] == b[i] {
			continue
		}
		if len(a) == len(b) {
			return a[i+1:] == b[i+1:] || (i+1 < len(b) && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:])
		}
		return a[i+1:] == b[i:]
	}
	return len(a) != len(b)
}

// describeValue names a value for a message, and names only its shape when a
// plugin marked the field secret.
func describeValue(value any, secret bool) string {
	if !secret || value == nil {
		return describe(value)
	}
	switch value.(type) {
	case map[string]any:
		return "a mapping"
	case []any:
		return "a list"
	default:
		return RedactedValue
	}
}

func describe(value any) string {
	switch typed := value.(type) {
	case nil:
		return "nothing"
	case map[string]any:
		return "a mapping"
	case []any:
		return "a list"
	case string:
		return strconv.Quote(typed)
	case bool:
		return strconv.FormatBool(typed)
	default:
		return fmt.Sprint(typed)
	}
}

// propertyFor finds a declared property for a configured key. The match is
// case-insensitive after an exact one fails, because that is how the plugin's
// own decoder reads the key: a configuration loader that lowercases keys must
// not turn a plugin's `apiToken` into an unknown field.
func propertyFor(properties map[string]any, key string) (any, bool) {
	if declaration, ok := properties[key]; ok {
		return declaration, true
	}
	for name, declaration := range properties {
		if strings.EqualFold(name, key) {
			return declaration, true
		}
	}
	return nil, false
}

// hasProperty reports whether value carries the named property, matching the
// name the way propertyFor does: a setting written in another case reaches the
// plugin, so it satisfies what the plugin requires.
func hasProperty(value map[string]any, name string) bool {
	if _, present := value[name]; present {
		return true
	}
	for key := range value {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// escapePointer encodes a key for a JSON pointer segment (RFC 6901).
func escapePointer(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

// Source is a value a plugin will trust, found through the x-devex-source
// annotation. Organization policy decides whether it is allowed.
type Source struct {
	// Kind is the annotation's value, such as url, repository, tap or key.
	Kind string
	// Value is the configured source.
	Value string
	// Pointer locates it inside the validated section.
	Pointer string
}

// Sources returns every annotated source value in a section.
func Sources(schema map[string]any, value any) []Source {
	var sources []Source
	// Alternative branches can annotate the same value, so each source is
	// listed once.
	seen := map[Source]bool{}
	add := func(source Source) {
		if seen[source] {
			return
		}
		seen[source] = true
		sources = append(sources, source)
	}
	walk(schema, value, "", func(node map[string]any, pointer string, leaf any) {
		if fields, ok := leaf.(map[string]any); ok {
			for _, source := range sourcesInParts(node, fields, pointer) {
				add(source)
			}
		}
		kind, ok := node[sdk.AnnotationSource].(string)
		if !ok || kind == "" || node[sdk.AnnotationSourceParts] != nil {
			return
		}
		eachText(leaf, pointer, func(text, pointer string) {
			if kind != KindTool || ToolNamesRepository(text) {
				add(Source{Kind: kind, Value: text, Pointer: pointer})
			}
		})
	})
	sort.SliceStable(sources, func(a, b int) bool { return sources[a].Pointer < sources[b].Pointer })
	return sources
}

// eachText calls visit for every non-empty string in value, with the pointer to
// it: value itself, or what a list or a map such as mise's settings holds.
func eachText(value any, pointer string, visit func(text, pointer string)) {
	switch typed := value.(type) {
	case string:
		if typed != "" {
			visit(typed, pointer)
		}
	case []any:
		for i, element := range typed {
			eachText(element, fmt.Sprintf("%s/%d", pointer, i), visit)
		}
	case map[string]any:
		for key, element := range typed {
			eachText(element, pointer+"/"+escapePointer(key), visit)
		}
	}
}

// sourcesInParts returns the sources among fields that schema marks
// x-devex-source-parts, each joined with the sibling fields that complete it:
// prefix:value[key=value,...].
func sourcesInParts(schema, fields map[string]any, pointer string) []Source {
	properties, _ := schema["properties"].(map[string]any)
	var sources []Source
	for key, value := range fields {
		declaration, _ := propertyFor(properties, key)
		node, _ := declaration.(map[string]any)
		kind, _ := node[sdk.AnnotationSource].(string)
		parts, _ := node[sdk.AnnotationSourceParts].(map[string]any)
		text, _ := value.(string)
		if kind == "" || parts == nil || text == "" {
			continue
		}
		for _, prefix := range siblings(fields, parts["prefix"]) {
			for _, options := range siblings(fields, parts["options"]) {
				source := text
				if prefix, ok := prefix.(string); ok && prefix != "" {
					source = prefix + ":" + text
				}
				if options, ok := options.(map[string]any); ok && len(options) > 0 {
					pairs := make([]string, 0, len(options))
					for _, name := range sortedKeys(options) {
						pairs = append(pairs, fmt.Sprintf("%s=%v", name, options[name]))
					}
					source += "[" + strings.Join(pairs, ",") + "]"
				}
				if kind != KindTool || ToolNamesRepository(source) {
					sources = append(sources, Source{Kind: kind, Value: source, Pointer: pointer + "/" + escapePointer(key)})
				}
			}
		}
	}
	return sources
}

// siblings returns the values of the field called name: a single nil when there
// is none, and each of them when keys differ only in case, because the plugin's
// decoder keeps one and the CLI can't tell which.
func siblings(fields map[string]any, name any) []any {
	var values []any
	if wanted, _ := name.(string); wanted != "" {
		for key, value := range fields {
			if strings.EqualFold(key, wanted) {
				values = append(values, value)
			}
		}
	}
	if len(values) == 0 {
		return []any{nil}
	}
	return values
}

// KindTool is the source kind of a mise tool, written
// backend:id[options]@version. Only a tool that names a repository is a source.
const KindTool = "tool"

// SplitTool splits a tool into its backend, its id without a version, and its
// options. The backend is empty for a plain tool such as node.
func SplitTool(tool string) (backend, id string, options map[string]string) {
	backend, id, prefixed := strings.Cut(tool, ":")
	if !prefixed {
		backend, id = "", tool
	}
	options = map[string]string{}
	if name, rest, ok := strings.Cut(id, "["); ok {
		id = name
		list, _, _ := strings.Cut(rest, "]")
		for _, pair := range strings.Split(list, ",") {
			key, value, _ := strings.Cut(pair, "=")
			options[key] = value
		}
	}
	// An @ at the start is the scope of an npm package, not a version.
	if at := strings.LastIndex(id, "@"); at > 0 && !strings.Contains(id, "://") {
		id = id[:at]
	}
	return strings.ToLower(backend), id, options
}

// ToolNamesRepository reports whether a tool names the repository it comes
// from. A plain tool and a package of a registry are names, but npm and pipx
// read owner/repo as a GitHub repository. A backend not known here counts as a
// repository, so policy checks it.
func ToolNamesRepository(tool string) bool {
	backend, id, _ := SplitTool(tool)
	switch backend {
	case "":
		return false
	case "npm", "pipx", "cargo":
		return strings.Contains(id, "/") && !strings.HasPrefix(id, "@")
	default:
		return true
	}
}

// SecretFields names the top-level properties of a schema that the plugin
// marked x-devex-secret, lowercased so a flag matches the declaration however
// it was spelled. A flag sets a top-level property, so this is what a command
// needs to redact.
func SecretFields(schema map[string]any) map[string]bool {
	secrets := map[string]bool{}
	collectSecretFields(schema, secrets, 0)
	if len(secrets) == 0 {
		return nil
	}
	return secrets
}

// collectSecretFields records the secret property names schema declares,
// including the ones its alternative branches declare: a plugin that publishes
// its own schema may put a property in a oneOf branch, and a value is redacted
// whenever any branch calls it secret.
func collectSecretFields(schema map[string]any, secrets map[string]bool, depth int) {
	if len(schema) == 0 || depth > maxValidationDepth {
		return
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for name, property := range properties {
			if node, ok := property.(map[string]any); ok && isSecret(node) {
				secrets[strings.ToLower(name)] = true
			}
		}
	}
	for _, branch := range alternatives(schema) {
		collectSecretFields(branch, secrets, depth+1)
	}
}

// alternatives returns the branch schemas a node offers instead of, or
// alongside, its own properties.
func alternatives(schema map[string]any) []map[string]any {
	var branches []map[string]any
	for _, keyword := range [...]string{"oneOf", "anyOf", "allOf"} {
		options, _ := schema[keyword].([]any)
		for _, option := range options {
			if branch, ok := option.(map[string]any); ok {
				branches = append(branches, branch)
			}
		}
	}
	return branches
}

// RedactedValue replaces every x-devex-secret value in plan output, logs and
// `devex config show`.
const RedactedValue = "[redacted]"

// minGuessedSecret is the length in bytes from which a value counts as secret
// because of its setting's name alone.
const minGuessedSecret = 6

// SecretValues returns the trimmed string and number leaf values in value that
// schema marks x-devex-secret (including leaves nested inside secret lists and
// maps). Booleans and empty values are ignored. When schema is nil (for example
// because the plugin's schema could not be read), it falls back to top-level
// map entries whose key name suggests a secret. A name is only a hint, so the
// fallback skips values too short to hide without blanking ordinary text, such
// as the 1 in --token-storage=1.
func SecretValues(schema map[string]any, value any) []string {
	var secrets []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		secrets = append(secrets, s)
	}
	if schema == nil {
		if m, ok := value.(map[string]any); ok {
			for key, element := range m {
				if isLikelySecretFlag(strings.ReplaceAll(key, "-", "_")) {
					collectSecretLeaves(element, func(s string) {
						if len(strings.TrimSpace(s)) >= minGuessedSecret {
							add(s)
						}
					})
				}
			}
		}
		return secrets
	}
	walk(schema, value, "", func(node map[string]any, _ string, v any) {
		if isSecret(node) {
			collectSecretLeaves(v, add)
		}
	})
	return secrets
}

// SecretValues returns the values in one plugin request that the plugin's
// schema marks x-devex-secret, or that a setting's name suggests are secret
// when the schema cannot be read.
func (s *Store) SecretValues(ctx context.Context, plugin string, settings json.RawMessage, items []json.RawMessage) []string {
	settingsVal, hasSettings := decodeJSONWithNumbers(settings)
	if !hasSettings && len(items) == 0 {
		return nil
	}
	doc, err := s.Load(ctx, plugin)
	if err != nil {
		doc = &Doc{}
	}
	values := SecretValues(doc.Settings, settingsVal)
	if doc.Item == nil {
		return values
	}
	for _, raw := range items {
		if item, ok := decodeJSONWithNumbers(raw); ok {
			values = append(values, SecretValues(doc.Item, item)...)
		}
	}
	return values
}

func decodeJSONWithNumbers(raw json.RawMessage) (any, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, false
	}
	return value, true
}

// collectSecretLeaves expects JSON decoded with UseNumber, so a number keeps
// the digits the plugin receives.
func collectSecretLeaves(v any, add func(string)) {
	switch typed := v.(type) {
	case string:
		add(typed)
	case json.Number:
		add(typed.String())
	case []any:
		for _, element := range typed {
			collectSecretLeaves(element, add)
		}
	case map[string]any:
		for _, element := range typed {
			collectSecretLeaves(element, add)
		}
	}
}

// Redact returns a copy of value with every value a plugin marked
// x-devex-secret replaced, so a secret never reaches a plan, a log or the
// terminal. Callers without a schema cannot tell which values are secret, so
// they redact the whole section with RedactAll instead.
func Redact(schema map[string]any, value any) any {
	secrets := map[string]bool{}
	walk(schema, value, "", func(node map[string]any, pointer string, _ any) {
		if secret, ok := node[sdk.AnnotationSecret].(bool); ok && secret {
			secrets[pointer] = true
		}
	})
	if len(secrets) == 0 {
		return value
	}
	return redact(value, "", secrets)
}

// RedactAll replaces every value in a section whose schema is unknown, so an
// unvalidated plugin block cannot leak a secret the CLI has no way to spot.
func RedactAll(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		copied := make(map[string]any, len(typed))
		for key := range typed {
			copied[key] = RedactedValue
		}
		return copied
	case nil:
		return nil
	default:
		return RedactedValue
	}
}

func redact(value any, pointer string, secrets map[string]bool) any {
	if secrets[pointer] {
		return RedactedValue
	}
	switch typed := value.(type) {
	case map[string]any:
		copied := make(map[string]any, len(typed))
		for key, element := range typed {
			copied[key] = redact(element, pointer+"/"+escapePointer(key), secrets)
		}
		return copied
	case []any:
		copied := make([]any, len(typed))
		for i, element := range typed {
			copied[i] = redact(element, fmt.Sprintf("%s/%d", pointer, i), secrets)
		}
		return copied
	default:
		return value
	}
}

// walk visits every schema node that has a value, with the pointer to it.
func walk(schema map[string]any, value any, pointer string, visit func(node map[string]any, pointer string, value any)) {
	walkAt(schema, value, pointer, visit, 0)
}

func walkAt(schema map[string]any, value any, pointer string, visit func(map[string]any, string, any), depth int) {
	if len(schema) == 0 || depth > maxValidationDepth {
		return
	}
	visit(schema, pointer, value)
	// A plugin that publishes its own schema may describe this value in
	// alternative branches, and a secret declared in any of them is a secret
	// here.
	for _, branch := range alternatives(schema) {
		walkAt(branch, value, pointer, visit, depth+1)
	}
	switch typed := value.(type) {
	case map[string]any:
		properties, _ := schema["properties"].(map[string]any)
		for key, element := range typed {
			declaration, _ := propertyFor(properties, key)
			child, ok := declaration.(map[string]any)
			if !ok {
				child, ok = schema["additionalProperties"].(map[string]any)
				if !ok {
					continue
				}
			}
			walkAt(child, element, pointer+"/"+escapePointer(key), visit, depth+1)
		}
	case []any:
		items, ok := schema["items"].(map[string]any)
		if !ok {
			return
		}
		for i, element := range typed {
			walkAt(items, element, fmt.Sprintf("%s/%d", pointer, i), visit, depth+1)
		}
	}
}
