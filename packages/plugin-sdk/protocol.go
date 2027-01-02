package sdk

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// APIVersion is the plugin protocol version implemented by this SDK.
const APIVersion = 2

// Standard protocol v2 commands shared across providers.
const (
	CommandEnsureInstalled = "ensure-installed"
	CommandInstall         = "install"
	CommandUninstall       = "uninstall"
	CommandIsInstalled     = "is-installed"
	CommandUpgrade         = "upgrade"
	CommandList            = "list"
	CommandDescribe        = "describe"
	CommandSchema          = "schema"
	// CommandAddRepository writes the package sources (repositories and
	// signing keys) of every request item before an install. A plugin with
	// the item schema that handles it and reports the package lists' state
	// lets the CLI prepare every app's sources in one call and send the
	// combined install skip_update: true.
	CommandAddRepository = "add-repository"
	// CommandItemFromOperand converts a single package operand (the request
	// item's ID) to a catalog provider section in the planned result's Data.
	CommandItemFromOperand = "item-from-operand"
)

// Capabilities a plugin can declare in PluginInfo.Capabilities.
const (
	// CapabilityBatchInstall declares that the install command takes several
	// items (or packages) in one request and reports a result for each, so
	// the CLI may combine several apps' installs into one call. A plugin
	// whose items each need their own request, such as one with a per-item
	// install scope, leaves it out.
	CapabilityBatchInstall = "batch-install"
	// CapabilityDownloadsArtifacts marks providers whose items need download
	// verification settings that a single package operand cannot express.
	CapabilityDownloadsArtifacts = "downloads-artifacts"
	// CapabilityRequiresInstalledBinary means is-installed can only check
	// items that supply a non-empty installed_binary.
	CapabilityRequiresInstalledBinary = "requires-installed-binary"
)

// HasCommand reports whether the plugin advertises a command in --plugin-info.
func (info PluginInfo) HasCommand(name string) bool {
	return slices.ContainsFunc(info.Commands, func(cmd PluginCommand) bool { return cmd.Name == name })
}

// Request is the structured JSON payload sent from the CLI to a plugin via --request.
type Request struct {
	APIVersion    int               `json:"api_version"`
	Command       string            `json:"command"`
	TargetCommand string            `json:"target_command,omitempty"`
	Items         []json.RawMessage `json:"items,omitempty"`
	Settings      json.RawMessage   `json:"settings,omitempty"`
	Environment   Environment       `json:"environment,omitempty"`
	Options       RequestOptions    `json:"options,omitempty"`
}

// Environment describes the host system passed to a plugin in each request.
type Environment struct {
	OS           string `json:"os,omitempty"`
	Distribution string `json:"distribution,omitempty"`
	Version      string `json:"version,omitempty"`
	Arch         string `json:"arch,omitempty"`
	Desktop      string `json:"desktop,omitempty"`
}

// RequestOptions holds per-call execution options.
type RequestOptions struct {
	// AllowPartial permits incomplete descriptions for display only. Source checks must leave it false.
	AllowPartial bool   `json:"allow_partial,omitempty"`
	DryRun       bool   `json:"dry_run,omitempty"`
	Unattended   bool   `json:"unattended,omitempty"`
	Scope        string `json:"scope,omitempty"`
	// Offline installs artifacts only from the artifact cache (--offline).
	Offline bool `json:"offline,omitempty"`
	// NoCache bypasses the artifact cache (--no-cache).
	NoCache bool `json:"no_cache,omitempty"`
	// StrictSettings marks settings typed on a command line: the provider
	// refuses a key it does not define instead of ignoring it.
	StrictSettings bool `json:"strict_settings,omitempty"`
}

// StringList is a list setting that also accepts a single string, because a
// flag given once (--env=A=1) arrives as a string and given twice as a list.
type StringList []string

// UnmarshalJSON accepts a JSON string or an array of strings.
func (l *StringList) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		*l = nil
		return nil
	}
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*l = StringList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*l = many
	return nil
}

// EventType classifies one NDJSON line in the plugin response stream.
type EventType string

const (
	EventProgress EventType = "progress"
	EventResult   EventType = "result"
)

// ResultStatus is the outcome of a single item in a plugin response.
type ResultStatus string

const (
	StatusInstalled        ResultStatus = "installed"
	StatusAlreadyInstalled ResultStatus = "already_installed"
	StatusRemoved          ResultStatus = "removed"
	StatusNotInstalled     ResultStatus = "not_installed"
	StatusUpgraded         ResultStatus = "upgraded"
	StatusPlanned          ResultStatus = "planned"
	StatusSkipped          ResultStatus = "skipped"
	StatusFailed           ResultStatus = "failed"
)

// Change is a structured audit/undo record of one mutation a plugin performed.
type Change struct {
	Kind    string         `json:"kind"`
	Action  string         `json:"action"`
	Name    string         `json:"name"`
	Version string         `json:"version,omitempty"`
	Detail  map[string]any `json:"detail,omitempty"`
}

// Event is one NDJSON line written to the plugin response file.
type Event struct {
	Type    EventType       `json:"type"`
	Item    string          `json:"item,omitempty"`
	Message string          `json:"message,omitempty"`
	Percent int             `json:"percent,omitempty"`
	Status  ResultStatus    `json:"status,omitempty"`
	Version string          `json:"version,omitempty"`
	Changes []Change        `json:"changes,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// ProgressEvent is a decoded progress update emitted by a plugin.
type ProgressEvent struct {
	Item    string `json:"item,omitempty"`
	Message string `json:"message"`
	Percent int    `json:"percent,omitempty"`
}

// Result is the per-item outcome decoded from an Event of type EventResult.
type Result struct {
	Item    string          `json:"item"`
	Status  ResultStatus    `json:"status"`
	Version string          `json:"version,omitempty"`
	Changes []Change        `json:"changes,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// Response aggregates all events, progress updates, and per-item results from a plugin run.
type Response struct {
	Events   []Event         `json:"events,omitempty"`
	Progress []ProgressEvent `json:"progress,omitempty"`
	Results  []Result        `json:"results,omitempty"`
}

// ResultFor returns the result for itemID, if present.
func (r Response) ResultFor(itemID string) (Result, bool) {
	for _, res := range r.Results {
		if res.Item == itemID {
			return res, true
		}
	}
	return Result{}, false
}

// FailedResults returns all results with StatusFailed.
func (r Response) FailedResults() []Result {
	var failed []Result
	for _, res := range r.Results {
		if res.Status == StatusFailed {
			failed = append(failed, res)
		}
	}
	return failed
}

// Err returns an error summarizing any failed results, or nil if none failed.
func (r Response) Err() error {
	failed := r.FailedResults()
	if len(failed) == 0 {
		return nil
	}
	errs := make([]error, 0, len(failed))
	for _, res := range failed {
		msg := strings.TrimSpace(res.Error)
		if msg == "" {
			msg = "operation failed"
		}
		if res.Item != "" {
			errs = append(errs, fmt.Errorf("%s: %s", res.Item, msg))
		} else {
			errs = append(errs, errors.New(msg))
		}
	}
	return errors.Join(errs...)
}

// MissingItems returns item IDs whose result status is StatusNotInstalled.
func (r Response) MissingItems() []string {
	var missing []string
	for _, res := range r.Results {
		if res.Status == StatusNotInstalled && res.Item != "" {
			missing = append(missing, res.Item)
		}
	}
	return missing
}

// PluginAPIVersionError reports an incompatible plugin protocol version.
type PluginAPIVersionError struct {
	Plugin              string
	PluginAPIVersion    int
	SupportedAPIVersion int
}

// IsTooNew reports whether the plugin requires a newer protocol version than the CLI supports.
func (e *PluginAPIVersionError) IsTooNew() bool {
	return e.PluginAPIVersion > e.SupportedAPIVersion
}

// IsOutdated reports whether the plugin speaks an older (or missing) protocol version.
func (e *PluginAPIVersionError) IsOutdated() bool {
	return e.PluginAPIVersion < e.SupportedAPIVersion
}

func (e *PluginAPIVersionError) Error() string {
	if e.IsTooNew() {
		return fmt.Sprintf("plugin %s requires protocol API version %d, but this version of devex only supports API version %d; upgrade devex to use this plugin", e.Plugin, e.PluginAPIVersion, e.SupportedAPIVersion)
	}
	return fmt.Sprintf("plugin %s uses outdated protocol API version %d (this devex requires API version %d); update it with 'devex plugin update %s'", e.Plugin, e.PluginAPIVersion, e.SupportedAPIVersion, e.Plugin)
}

// CheckAPIVersion verifies that pluginAPIVersion matches this SDK's APIVersion.
func CheckAPIVersion(pluginName string, pluginAPIVersion int) error {
	if pluginAPIVersion == APIVersion {
		return nil
	}
	return &PluginAPIVersionError{
		Plugin:              pluginName,
		PluginAPIVersion:    pluginAPIVersion,
		SupportedAPIVersion: APIVersion,
	}
}

// NewRequest creates a v2 Request for command.
func NewRequest(command string) Request {
	return Request{
		APIVersion: APIVersion,
		Command:    command,
	}
}

// MarshalItem encodes a single item as json.RawMessage for Request.Items.
func MarshalItem(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal request item: %w", err)
	}
	return json.RawMessage(data), nil
}

// MarshalSettings encodes provider settings as json.RawMessage for Request.Settings.
func MarshalSettings(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal request settings: %w", err)
	}
	return json.RawMessage(data), nil
}

// ParseFlagArgs converts CLI-style flag tokens (--flag, --flag=value, -f,
// -f=value) into a settings map (dash->underscore keys, bare flags -> true,
// repeated value flags -> a list), remaining positional arguments, and any
// extracted scope value. Values are only taken inline, because a bare flag
// followed by a word is ambiguous ("--cask docker").
func ParseFlagArgs(args []string) (settings map[string]any, positional []string, scope string) {
	set := func(key string, val any) {
		if settings == nil {
			settings = make(map[string]any)
		}
		if key == "scope" {
			if s, ok := val.(string); ok {
				scope = s
			}
		}
		// A bare --user selects the user scope, as the argv flag privilege did.
		if key == "user" && (val == true || val == "true") && scope == "" {
			scope = string(ScopeUser)
		}
		existing, seen := settings[key]
		if !seen {
			settings[key] = val
			return
		}
		// A repeated value flag (such as several -e or --env options) keeps
		// every value; a repeated bare flag stays true.
		if _, isBool := val.(bool); isBool {
			return
		}
		switch prev := existing.(type) {
		case []any:
			settings[key] = append(prev, val)
		case bool:
			settings[key] = val
		default:
			settings[key] = []any{prev, val}
		}
	}
	for i := 0; i < len(args); i++ {
		token := args[i]
		if token == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(token, "--") && len(token) > 2 {
			body := token[2:]
			if rawKey, val, hasEq := strings.Cut(body, "="); hasEq {
				set(normalizeFlagKey(rawKey), val)
				continue
			}
			// A value always travels inline (--file=compose.yml): a bare
			// --flag is true, so "--cask docker" keeps docker positional.
			set(normalizeFlagKey(body), true)
			continue
		}
		if strings.HasPrefix(token, "-") && len(token) > 1 {
			// Short flags take a value only inline (-p=8080:80); a separate
			// token stays positional because a bare short flag is ambiguous.
			if rawKey, val, hasEq := strings.Cut(token[1:], "="); hasEq {
				set(normalizeFlagKey(rawKey), val)
				continue
			}
			set(normalizeFlagKey(token[1:]), true)
			continue
		}
		positional = append(positional, token)
	}
	return settings, positional, scope
}

func normalizeFlagKey(key string) string {
	return strings.ReplaceAll(strings.TrimSpace(key), "-", "_")
}

// requestItemID extracts the "id" field from a raw JSON item, if present.
func requestItemID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var envelope struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return ""
	}
	return envelope.ID
}

// RequestFromArgs builds a v2 request from a command name and argv-style
// arguments, as template steps and "devex plugin run" give them. Flags become
// settings (values inline, as --key=value) and each operand becomes an item.
// After an operand, everything following "--" is the command that item runs
// (an image and its server command); before any operand, "--" only ends the
// flags, so the words after it are operands.
func RequestFromArgs(command string, args []string) (Request, error) {
	req := NewRequest(command)
	var tail []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, tail = args[:i], args[i+1:]
	}
	// Request options must be unambiguous: one --dry-run and one valid --scope.
	counts := map[string]int{}
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") || len(arg) < 2 {
			continue
		}
		// Match keys as ParseFlagArgs does, so -scope or --dry_run count too.
		rawKey, value, hasValue := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		switch name := normalizeFlagKey(rawKey); name {
		case "dry_run":
			counts["--dry-run"]++
		case "scope":
			counts["--scope"]++
			if !hasValue || !slices.Contains([]string{"user", "system", "machine"}, value) {
				return Request{}, fmt.Errorf("invalid --scope: use --scope=user, --scope=system or --scope=machine")
			}
		}
	}
	for name, n := range counts {
		if n > 1 {
			return Request{}, fmt.Errorf("%s given more than once", name)
		}
	}
	settings, positional, scope := ParseFlagArgs(args)
	if scope != "" {
		req.Options.Scope = scope
	}
	// --scope and --dry-run are request options, not provider settings.
	delete(settings, "scope")
	if dryRun, ok := settings["dry_run"]; ok {
		switch v := dryRun.(type) {
		case bool:
			req.Options.DryRun = v
		case string:
			parsed, err := strconv.ParseBool(v)
			if err != nil {
				// Omit the value: it may come from a template's sensitive answer.
				return Request{}, fmt.Errorf("invalid --dry-run value: use --dry-run or --dry-run=true|false")
			}
			req.Options.DryRun = parsed
		default:
			return Request{}, fmt.Errorf("--dry-run given more than once")
		}
		delete(settings, "dry_run")
	}
	req.Options.StrictSettings = true
	if len(settings) > 0 {
		raw, err := MarshalSettings(settings)
		if err != nil {
			return Request{}, err
		}
		req.Settings = raw
	}
	if len(positional) == 0 {
		positional, tail = tail, nil
	}
	for i, pos := range positional {
		item := struct {
			PackagesItem
			Command []string `json:"command,omitempty"`
		}{PackagesItem: PackagesItem{ID: pos, Packages: []string{pos}}}
		if i == len(positional)-1 {
			item.Command = tail
		}
		raw, err := MarshalItem(item)
		if err != nil {
			return Request{}, err
		}
		req.Items = append(req.Items, raw)
	}
	return req, nil
}
