package sdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// RequestHandler is the non-generic runtime interface implemented by Provider[Item, Settings].
type RequestHandler interface {
	Info() PluginInfo
	ExecuteRequest(ctx context.Context, req Request, emitter *EventEmitter) ([]Result, error)
}

// SchemaHandler is implemented by a handler that can describe its own config.
// Provider[Item, Settings] implements it, so `--schema` works for every
// provider built on the SDK.
type SchemaHandler interface {
	Schema() map[string]any
}

// EventEmitter writes NDJSON events to the plugin response stream.
type EventEmitter struct {
	mu      sync.Mutex
	writer  io.Writer
	stderr  io.Writer
	emitted map[string]bool
	failed  bool
}

// NewEventEmitter creates an EventEmitter writing NDJSON lines to writer.
// When stderr is non-nil, progress messages are also mirrored to stderr for live display.
func NewEventEmitter(writer, stderr io.Writer) *EventEmitter {
	return &EventEmitter{
		writer:  writer,
		stderr:  stderr,
		emitted: make(map[string]bool),
	}
}

// Emit writes a single event as one NDJSON line.
func (e *EventEmitter) Emit(event Event) error {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if event.Type == EventResult {
		e.emitted[event.Item] = true
		if event.Status == StatusFailed {
			e.failed = true
		}
	}
	if e.writer == nil {
		return nil
	}
	data, err := json.Marshal(event)
	if err != nil {
		return fmt.Errorf("marshal plugin event: %w", err)
	}
	data = append(data, '\n')
	if _, err := e.writer.Write(data); err != nil {
		return fmt.Errorf("write plugin event: %w", err)
	}
	return nil
}

// Progress emits a progress event and mirrors non-empty messages to stderr.
func (e *EventEmitter) Progress(item, message string, percent int) {
	if e == nil {
		return
	}
	_ = e.Emit(Event{
		Type:    EventProgress,
		Item:    item,
		Message: message,
		Percent: percent,
	})
	if e.stderr != nil && strings.TrimSpace(message) != "" {
		e.mu.Lock()
		_, _ = fmt.Fprintln(e.stderr, message)
		e.mu.Unlock()
	}
}

// Result emits a per-item result event.
func (e *EventEmitter) Result(res Result) error {
	return e.Emit(Event{
		Type:    EventResult,
		Item:    res.Item,
		Status:  res.Status,
		Version: res.Version,
		Changes: res.Changes,
		Data:    res.Data,
		Error:   res.Error,
	})
}

func (e *EventEmitter) hasResult(item string) bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.emitted[item]
}

func (e *EventEmitter) hasFailure() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.failed
}

// CommandContext carries request metadata and progress emission for a command handler.
type CommandContext struct {
	Request     Request
	Environment Environment
	Options     RequestOptions
	emitter     *EventEmitter
}

// ItemResults copies result once per request item, under each item's ID, so a
// command that acts on its items as a whole still reports every one of them.
// Without items it reports a single result under fallback.
func (c *CommandContext) ItemResults(fallback string, result Result) []Result {
	var ids []string
	if c != nil {
		for _, raw := range c.Request.Items {
			if id := requestItemID(raw); id != "" {
				ids = append(ids, ShownOperand(id))
			}
		}
	}
	if len(ids) == 0 {
		ids = []string{ShownOperand(fallback)}
	}
	results := make([]Result, 0, len(ids))
	for _, id := range ids {
		r := result
		r.Item = id
		results = append(results, r)
	}
	return results
}

// Progress reports progress for item (or "" for overall progress).
func (c *CommandContext) Progress(item, message string, percent int) {
	if c != nil && c.emitter != nil {
		c.emitter.Progress(item, message, percent)
	}
}

// Emit writes a custom event to the response stream.
func (c *CommandContext) Emit(event Event) error {
	if c == nil || c.emitter == nil {
		return nil
	}
	return c.emitter.Emit(event)
}

// CommandHandler handles one command with decoded typed items and provider settings.
type CommandHandler[Item any, Settings any] func(ctx context.Context, cc *CommandContext, items []Item, settings Settings) ([]Result, error)

// DescribeHandler describes what targetCommand would change without executing it.
type DescribeHandler[Item any, Settings any] func(ctx context.Context, cc *CommandContext, targetCommand string, items []Item, settings Settings) (Description, error)

// Provider decodes v2 requests, validates protocol version and command names,
// dispatches to registered handlers, and produces structured results.
type Provider[Item any, Settings any] struct {
	info       PluginInfo
	handlers   map[string]CommandHandler[Item, Settings]
	describer  DescribeHandler[Item, Settings]
	schemaFn   func() map[string]any
	apiVersion int
}

// NewProvider constructs a v2 Provider for typed Item and Settings payloads.
func NewProvider[Item any, Settings any](info PluginInfo) *Provider[Item, Settings] {
	if info.APIVersion == 0 {
		info.APIVersion = APIVersion
	}
	return &Provider[Item, Settings]{
		info:       info,
		handlers:   make(map[string]CommandHandler[Item, Settings]),
		apiVersion: info.APIVersion,
	}
}

// Handle registers a handler for command and returns the provider for chaining.
func (p *Provider[Item, Settings]) Handle(command string, handler CommandHandler[Item, Settings]) *Provider[Item, Settings] {
	p.handlers[command] = handler
	return p
}

// HandleItemFromOperand registers a pure conversion from a single CLI
// operand to the provider-owned fields of a catalog item.
func (p *Provider[Item, Settings]) HandleItemFromOperand(convert func(string) (any, error)) *Provider[Item, Settings] {
	return p.Handle(CommandItemFromOperand, func(_ context.Context, cc *CommandContext, _ []Item, _ Settings) ([]Result, error) {
		if len(cc.Request.Items) != 1 {
			return nil, errors.New("item-from-operand requires exactly one operand")
		}
		operand := requestItemID(cc.Request.Items[0])
		if operand == "" {
			return nil, errors.New("item-from-operand requires a non-empty operand")
		}
		if convert == nil {
			return nil, errors.New("item-from-operand requires a converter")
		}
		item, err := convert(operand)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(item)
		if err != nil {
			return nil, fmt.Errorf("marshal provider item: %w", err)
		}
		return []Result{{Item: operand, Status: StatusPlanned, Data: data}}, nil
	})
}

// HandleDescribe registers the provider's describe handler and advertises describe support.
func (p *Provider[Item, Settings]) HandleDescribe(handler DescribeHandler[Item, Settings]) *Provider[Item, Settings] {
	p.describer = handler
	return p
}

// HandleSchema registers a custom JSON Schema generator for the standard schema command.
func (p *Provider[Item, Settings]) HandleSchema(fn func() map[string]any) *Provider[Item, Settings] {
	p.schemaFn = fn
	return p
}

// Schema returns the plugin's config schema: the provider section allowed
// inside a catalog install option ("item") and the plugin-wide block allowed
// under plugins.<name> in the user's configuration ("settings"). It is
// generated from the provider's Item and Settings types unless HandleSchema
// registered a generator of its own.
func (p *Provider[Item, Settings]) Schema() map[string]any {
	if p.schemaFn != nil {
		return p.schemaFn()
	}
	return SchemaDocument(
		p.info.Name,
		p.info.Version,
		reflect.TypeOf((*Item)(nil)).Elem(),
		reflect.TypeOf((*Settings)(nil)).Elem(),
	)
}

// Info returns the plugin manifest advertised by --plugin-info.
func (p *Provider[Item, Settings]) Info() PluginInfo {
	info := p.info
	if info.APIVersion == 0 {
		info.APIVersion = APIVersion
	}
	info.SupportsDescribe = p.describer != nil
	return info
}

// ExecuteRequest validates req, decodes items and settings, and dispatches to the registered handler.
func (p *Provider[Item, Settings]) ExecuteRequest(ctx context.Context, req Request, emitter *EventEmitter) ([]Result, error) {
	expectedVersion := p.apiVersion
	if expectedVersion == 0 {
		expectedVersion = APIVersion
	}
	if req.APIVersion != expectedVersion {
		return nil, fmt.Errorf("plugin %s requires request api_version %d, got %d", p.info.Name, expectedVersion, req.APIVersion)
	}
	if strings.TrimSpace(req.Command) == "" {
		return nil, errors.New("request is missing command")
	}

	if req.Options.Unattended {
		ctx = WithUnattended(ctx)
	}
	cc := &CommandContext{
		Request:     req,
		Environment: req.Environment,
		Options:     req.Options,
		emitter:     emitter,
	}

	switch req.Command {
	case CommandSchema:
		return p.executeSchema()
	case CommandDescribe:
		return p.executeDescribe(ctx, cc, req)
	}

	handler, ok := p.handlers[req.Command]
	if !ok {
		return nil, fmt.Errorf("unknown command %q for plugin %s", req.Command, p.info.Name)
	}
	items, settings, err := p.decodePayload(req)
	if err != nil {
		return nil, err
	}
	return handler(ctx, cc, items, settings)
}

func (p *Provider[Item, Settings]) decodePayload(req Request) ([]Item, Settings, error) {
	var settings Settings
	if len(req.Settings) > 0 && string(req.Settings) != "null" {
		if err := decodeSettings(req.Settings, &settings, req.Options.StrictSettings); err != nil {
			return nil, settings, fmt.Errorf("decode settings for %s %s: %w", p.info.Name, req.Command, err)
		}
	}
	if err := p.checkRequiredSettings(req.Settings); err != nil {
		return nil, settings, err
	}
	// For a provider whose items run no command, words after -- only ended the
	// flags: they are more operands (install git -- curl installs both).
	raws := make([]json.RawMessage, 0, len(req.Items))
	for _, raw := range req.Items {
		command, ok := jsonKey(raw, "command")
		if !ok || decodesKey[Item]("command", command) {
			raws = append(raws, raw)
			continue
		}
		var words []string
		if err := json.Unmarshal(command, &words); err != nil {
			return nil, settings, fmt.Errorf("%s %s does not run a command", p.info.Name, req.Command)
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &fields)
		delete(fields, "command")
		stripped, err := json.Marshal(fields)
		if err != nil {
			return nil, settings, err
		}
		raws = append(raws, stripped)
		for _, word := range words {
			extra, err := MarshalItem(PackagesItem{ID: word, Packages: []string{word}})
			if err != nil {
				return nil, settings, err
			}
			raws = append(raws, extra)
		}
	}
	items := make([]Item, 0, len(raws))
	for i, raw := range raws {
		var item Item
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &item); err != nil {
				return nil, settings, fmt.Errorf("decode item %d for %s %s: %w", i, p.info.Name, req.Command, err)
			}
		}
		items = append(items, item)
	}
	return items, settings, nil
}

// checkRequiredSettings refuses a request whose settings leave out one the
// provider's schema requires. The CLI cannot check this itself: settings come
// from the plugins.<name> block and from flags, and only the request holds both.
func (p *Provider[Item, Settings]) checkRequiredSettings(raw json.RawMessage) error {
	// A round trip gives a generated schema and a HandleSchema one the same types.
	encoded, err := json.Marshal(p.Schema())
	if err != nil {
		return fmt.Errorf("marshal schema: %w", err)
	}
	var schema ConfigSchema
	if err := json.Unmarshal(encoded, &schema); err != nil {
		return fmt.Errorf("decode schema: %w", err)
	}
	var settings any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &settings); err != nil {
			return fmt.Errorf("decode settings: %w", err)
		}
	}
	if settings == nil {
		settings = map[string]any{}
	}
	missing := missingRequired(schema.Properties.Settings, settings, reflect.TypeFor[Settings](), "")
	if missing == "" {
		return nil
	}
	hint := fmt.Sprintf("set plugins.%s.%s in your configuration", p.info.Name, missing)
	properties, _ := schema.Properties.Settings["properties"].(map[string]any)
	if property, ok := properties[missing].(map[string]any); ok &&
		property["type"] != "object" && property["type"] != "array" {
		hint += fmt.Sprintf(" or pass --%s", strings.ReplaceAll(missing, "_", "-"))
	}
	return fmt.Errorf("plugin %s is missing required setting %q: %s", p.info.Name, missing, hint)
}

// missingRequired returns the path of the first property schema requires and
// value leaves out or sets to null, or "" when there is none. target is the
// type value is decoded into, or nil when it is not known.
func missingRequired(schema map[string]any, value any, target reflect.Type, path string) string {
	if target != nil {
		target = pointedType(target)
	}
	switch typed := value.(type) {
	case map[string]any:
		// A struct field also reads a key in another case, as long as no field
		// has that exact name. A map keeps every key as it is written.
		var fields map[string]reflect.Type
		if target != nil && target.Kind() == reflect.Struct {
			fields = map[string]reflect.Type{}
			visitFields(target, func(name string, field reflect.StructField) { fields[name] = field.Type })
		}
		reads := func(name, key string) bool {
			if name == key || fields == nil {
				return name == key
			}
			_, exact := fields[key]
			return !exact && strings.EqualFold(name, key)
		}
		// values returns every value the request gives name. A key that several
		// fields could read counts as null, because only one of them gets it.
		values := func(name string) []any {
			var found []any
			for _, key := range slices.Sorted(maps.Keys(typed)) {
				if !reads(name, key) {
					continue
				}
				readers := 0
				for field := range fields {
					if reads(field, key) {
						readers++
					}
				}
				if readers > 1 {
					found = append(found, nil)
				} else {
					found = append(found, typed[key])
				}
			}
			return found
		}
		join := func(name string) string {
			if path == "" {
				return name
			}
			return path + "." + name
		}
		required, _ := schema["required"].([]any)
		for _, entry := range required {
			name, ok := entry.(string)
			if !ok {
				continue
			}
			if found := values(name); len(found) == 0 || slices.Contains(found, nil) {
				return join(name)
			}
		}
		properties, _ := schema["properties"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			property, _ := properties[name].(map[string]any)
			for _, found := range values(name) {
				if missing := missingRequired(property, found, fields[name], join(name)); missing != "" {
					return missing
				}
			}
		}
		additional, _ := schema["additionalProperties"].(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			declared := false
			for name := range properties {
				declared = declared || reads(name, key)
			}
			if declared {
				continue
			}
			if missing := missingRequired(additional, entryValue(additional, typed[key]), elementType(target), join(key)); missing != "" {
				return missing
			}
		}
	case []any:
		items, _ := schema["items"].(map[string]any)
		for i, element := range typed {
			if missing := missingRequired(items, entryValue(items, element), elementType(target), fmt.Sprintf("%s[%d]", path, i)); missing != "" {
				return missing
			}
		}
	}
	return ""
}

// elementType returns the type of the entries in a map or list type, or nil
// for any other type.
func elementType(t reflect.Type) reflect.Type {
	if t == nil {
		return nil
	}
	switch t.Kind() {
	case reflect.Map, reflect.Slice, reflect.Array:
		return t.Elem()
	default:
		return nil
	}
}

// entryValue returns a list or map entry as the handler gets it: a null entry
// of an object type is an object with every field left out.
func entryValue(schema map[string]any, value any) any {
	if value == nil && schema["type"] == "object" {
		return map[string]any{}
	}
	return value
}

func (p *Provider[Item, Settings]) executeSchema() ([]Result, error) {
	data, err := json.Marshal(p.Schema())
	if err != nil {
		return nil, fmt.Errorf("marshal schema: %w", err)
	}
	return []Result{{
		Item:   CommandSchema,
		Status: StatusPlanned,
		Data:   data,
	}}, nil
}

func (p *Provider[Item, Settings]) executeDescribe(ctx context.Context, cc *CommandContext, req Request) ([]Result, error) {
	if p.describer == nil {
		return nil, ErrDescribeUnsupported
	}
	target := strings.TrimSpace(req.TargetCommand)
	if target == "" {
		return nil, errors.New("describe request is missing target_command")
	}
	items, settings, err := p.decodePayload(req)
	if err != nil {
		return nil, err
	}
	desc, err := p.describer(WithUnattended(ctx), cc, target, items, settings)
	if err != nil {
		return nil, err
	}
	if desc.SchemaVersion == 0 {
		desc.SchemaVersion = DescriptionSchemaVersion
	}
	if desc.Plugin == "" {
		desc.Plugin = p.info.Name
	}
	if desc.Command == "" {
		desc.Command = target
	}
	if desc.Actions == nil {
		desc.Actions = []PlannedAction{}
	}
	if err := desc.Validate(); err != nil {
		return nil, fmt.Errorf("invalid description: %w", err)
	}
	data, err := json.Marshal(desc)
	if err != nil {
		return nil, fmt.Errorf("marshal description: %w", err)
	}
	status := StatusPlanned
	if desc.AlreadySatisfied {
		status = StatusAlreadyInstalled
	}
	return []Result{{
		Item:   target,
		Status: status,
		Data:   data,
	}}, nil
}

// Serve runs handler for a plugin's main() using os.Args[1:] and exits with the resulting code.
func Serve(handler RequestHandler) {
	os.Exit(Run(handler, os.Args[1:], os.Stdout, os.Stderr))
}

// Run executes handler for CLI argv (--plugin-info or --request/--response) with signal handling.
func Run(handler RequestHandler, args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return RunWithContext(ctx, handler, args, stdout, stderr)
}

// RunWithContext executes handler for CLI argv using the caller's context.
func RunWithContext(ctx context.Context, handler RequestHandler, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintf(stderr, "Usage: %s --plugin-info | --schema | --request <file> --response <file>\n", handler.Info().Name)
		return 1
	}

	if len(args) == 1 && args[0] == "--schema" {
		return printSchema(ctx, handler, stdout, stderr)
	}

	if len(args) == 1 && args[0] == "--plugin-info" {
		info := handler.Info()
		if info.APIVersion == 0 {
			info.APIVersion = APIVersion
		}
		output, err := json.MarshalIndent(info, "", "  ")
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Failed to marshal plugin info: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprint(stdout, string(output))
		return 0
	}

	reqPath, respPath, err := parseTransportArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: %v\n", err)
		return 1
	}

	reqBytes, err := os.ReadFile(reqPath) // #nosec G703 -- the CLI that starts the plugin names its own transport file
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: read request %s: %v\n", reqPath, err)
		return 1
	}
	var req Request
	if err := json.Unmarshal(reqBytes, &req); err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: decode request JSON: %v\n", err)
		return 1
	}

	expectedVersion := handler.Info().APIVersion
	if expectedVersion == 0 {
		expectedVersion = APIVersion
	}
	if req.APIVersion != expectedVersion {
		_, _ = fmt.Fprintf(stderr, "Error: plugin %s requires protocol API version %d, got request API version %d\n", handler.Info().Name, expectedVersion, req.APIVersion)
		return 1
	}

	// Open the pre-created response file for append WITHOUT O_CREATE so under sudo
	// it preserves the invoking user's ownership and never creates a root-owned file.
	respFile, err := os.OpenFile(respPath, os.O_WRONLY|os.O_APPEND, 0) // #nosec G703 -- the CLI that starts the plugin names its own transport file
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: open response file %s: %v\n", respPath, err)
		return 1
	}
	defer func() { _ = respFile.Close() }()

	emitter := NewEventEmitter(respFile, stderr)
	return dispatchRequest(ctx, handler, req, emitter, stderr)
}

// printSchema writes the plugin's config schema to stdout. A plugin that
// wraps its provider in a type of its own still answers the standard schema
// command, so every provider built on the SDK has a --schema.
func printSchema(ctx context.Context, handler RequestHandler, stdout, stderr io.Writer) int {
	if schemas, ok := handler.(SchemaHandler); ok {
		output, err := json.MarshalIndent(schemas.Schema(), "", "  ")
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "Failed to marshal plugin schema: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintln(stdout, string(output))
		return 0
	}
	results, err := handler.ExecuteRequest(ctx, NewRequest(CommandSchema), nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "Error: plugin %s cannot describe its configuration: %v\n", handler.Info().Name, err)
		return 1
	}
	for _, result := range results {
		if len(result.Data) == 0 {
			continue
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, result.Data, "", "  "); err != nil {
			_, _ = fmt.Fprintln(stdout, string(result.Data))
			return 0
		}
		_, _ = fmt.Fprintln(stdout, indented.String())
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "Error: plugin %s does not describe its configuration\n", handler.Info().Name)
	return 1
}

func dispatchRequest(ctx context.Context, handler RequestHandler, req Request, emitter *EventEmitter, stderr io.Writer) (exitCode int) {
	defer func() {
		if r := recover(); r != nil {
			msg := fmt.Sprintf("plugin %s panicked: %v", handler.Info().Name, r)
			_, _ = fmt.Fprintf(stderr, "Error: %s\n", msg)
			emitMissingFailures(emitter, req, msg)
			exitCode = 1
		}
	}()

	results, err := handler.ExecuteRequest(ctx, req, emitter)
	for _, res := range results {
		if writeErr := emitter.Result(res); writeErr != nil {
			_, _ = fmt.Fprintf(stderr, "Error: %v\n", writeErr)
			return 1
		}
	}

	if errors.Is(err, ErrDescribeUnsupported) {
		_, _ = fmt.Fprintf(stderr, "Error: %s cannot describe %q\n", handler.Info().Name, req.TargetCommand)
		return DescribeUnsupportedExitCode
	}
	if err != nil {
		emitMissingFailures(emitter, req, err.Error())
		writeExecutionError(stderr, err)
		status := ExitStatus(err)
		if status <= 0 {
			status = 1
		}
		return status
	}
	if emitter.hasFailure() {
		return 1
	}
	return 0
}

func emitMissingFailures(emitter *EventEmitter, req Request, errMsg string) {
	if len(req.Items) == 0 {
		if !emitter.hasResult("") {
			_ = emitter.Result(Result{
				Item:   "",
				Status: StatusFailed,
				Error:  errMsg,
			})
		}
		return
	}
	for _, raw := range req.Items {
		id := requestItemID(raw)
		shown := ShownOperand(id)
		if !emitter.hasResult(shown) && !emitter.hasResult(id) {
			_ = emitter.Result(Result{
				Item:   shown,
				Status: StatusFailed,
				Error:  errMsg,
			})
		}
	}
}

func parseTransportArgs(args []string) (reqPath, respPath string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--request":
			if i+1 >= len(args) {
				return "", "", errors.New("--request requires a file path")
			}
			i++
			reqPath = args[i]
		case strings.HasPrefix(arg, "--request="):
			reqPath = strings.TrimPrefix(arg, "--request=")
		case arg == "--response":
			if i+1 >= len(args) {
				return "", "", errors.New("--response requires a file path")
			}
			i++
			respPath = args[i]
		case strings.HasPrefix(arg, "--response="):
			respPath = strings.TrimPrefix(arg, "--response=")
		default:
			return "", "", fmt.Errorf("unexpected argument %q; expected --plugin-info or --request <file> --response <file>", arg)
		}
	}
	if strings.TrimSpace(reqPath) == "" || strings.TrimSpace(respPath) == "" {
		return "", "", errors.New("both --request and --response file paths are required")
	}
	return reqPath, respPath, nil
}

// jsonKey returns the value of a key in a raw JSON object.
func jsonKey(raw json.RawMessage, key string) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	value, ok := fields[key]
	return value, ok
}

// decodesKey reports whether decoding T uses the given key, as encoding/json
// itself decides: it is false only when T rejects the key as unknown.
func decodesKey[T any](key string, value json.RawMessage) bool {
	probe, err := json.Marshal(map[string]json.RawMessage{key: value})
	if err != nil {
		return true
	}
	dec := json.NewDecoder(bytes.NewReader(probe))
	dec.DisallowUnknownFields()
	var target T
	err = dec.Decode(&target)
	return err == nil || !strings.Contains(err.Error(), "unknown field")
}

// CoerceBoolSetting converts the exact CLI flag strings "true" and "false" to
// booleans. It is the single boolean coercion rule shared between provider
// settings decoding and CLI pre-dispatch schema validation.
func CoerceBoolSetting(value string) (bool, bool) {
	switch value {
	case "true":
		return true, true
	case "false":
		return false, true
	default:
		return false, false
	}
}

// NormalizeBooleanSettings returns a shallow copy of settings with string
// "true"/"false" values coerced to booleans wherever schema declares a
// top-level boolean property (exact or case-insensitive key match, mirroring
// encoding/json and decodeSettings).
func NormalizeBooleanSettings(schema map[string]any, settings map[string]any) map[string]any {
	if len(settings) == 0 {
		return settings
	}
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
		declaration, found := properties[key]
		if !found {
			for name, prop := range properties {
				if strings.EqualFold(name, key) {
					declaration = prop
					found = true
					break
				}
			}
		}
		if !found {
			continue
		}
		property, ok := declaration.(map[string]any)
		if !ok {
			continue
		}
		if want, ok := property["type"].(string); !ok || want != "boolean" {
			continue
		}
		if b, ok := CoerceBoolSetting(text); ok {
			converted[key] = b
		}
	}
	return converted
}

// decodeSettings decodes settings, turning the strings "true" and "false"
// into booleans where encoding/json reports a bool field, so --detach=false
// from a command line decodes. Any other mismatch is returned as is.
func decodeSettings(raw json.RawMessage, target any, strict bool) error {
	for range 64 {
		err := unmarshalSettings(raw, target, strict)
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) || typeErr.Value != "string" || typeErr.Type == nil || typeErr.Type.Kind() != reflect.Bool {
			return err
		}
		// Field is a path through embedded structs; settings keys are its last part.
		field := typeErr.Field[strings.LastIndex(typeErr.Field, ".")+1:]
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil {
			return err
		}
		// encoding/json prefers an exact key match, then case-insensitive ones;
		// convert the first of those still holding "true" or "false".
		keys := []string{field}
		for k := range values {
			if k != field && strings.EqualFold(k, field) {
				keys = append(keys, k)
			}
		}
		fixed := false
		for _, key := range keys {
			var text string
			if json.Unmarshal(values[key], &text) != nil {
				continue
			}
			if b, ok := CoerceBoolSetting(text); ok {
				if b {
					values[key] = json.RawMessage("true")
				} else {
					values[key] = json.RawMessage("false")
				}
				fixed = true
				break
			}
		}
		if !fixed {
			return err
		}
		if raw, err = json.Marshal(values); err != nil {
			return err
		}
	}
	return fmt.Errorf("too many boolean settings to convert")
}

// unmarshalSettings decodes settings. When strict, it refuses keys the
// settings type does not define, so a mistyped or unsupported command-line
// flag (such as --help) is reported instead of ignored while the command runs.
// That includes --user for providers without a user setting.
func unmarshalSettings(raw json.RawMessage, target any, strict bool) error {
	if err := json.Unmarshal(raw, target); err != nil || !strict {
		return err
	}
	probe := reflect.New(reflect.TypeOf(target).Elem()).Interface()
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	err := dec.Decode(probe)
	if err != nil && strings.HasPrefix(err.Error(), "json: unknown field ") {
		name := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
		return fmt.Errorf("unsupported flag --%s", strings.ReplaceAll(name, "_", "-"))
	}
	return nil
}
