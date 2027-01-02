package sdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DescriptionSchemaVersion is the Description JSON schema this SDK writes and
// reads. Readers reject newer versions instead of guessing at them.
const DescriptionSchemaVersion = 1

// DescribeUnsupportedExitCode is the exit status of `describe` when the plugin,
// or the requested command, cannot be described. Callers then fall back to a
// step that is marked as not previewed.
const DescribeUnsupportedExitCode = 3

// ErrDescribeUnsupported is returned by DescribeHandler for commands the
// plugin cannot describe.
var ErrDescribeUnsupported = errors.New("command does not support describe")

// ActionKind says what an action changes.
type ActionKind string

// Action kinds a Description can contain.
const (
	ActionPackage    ActionKind = "package"
	ActionRepository ActionKind = "repository"
	ActionService    ActionKind = "service"
	ActionGroup      ActionKind = "group"
	ActionFile       ActionKind = "file"
	ActionDownload   ActionKind = "download"
	ActionShell      ActionKind = "shell"
)

// PlannedAction is one change a command would make.
type PlannedAction struct {
	Kind   ActionKind `json:"kind"`
	Target string     `json:"target"`
	// Scope is ScopeUser for the user's account, or ScopeSystem when the
	// change needs sudo.
	Scope  OperationScope `json:"scope"`
	Detail string         `json:"detail,omitempty"`
}

// PlannedDownload is a file a command would download, with how it is verified
// before use.
type PlannedDownload struct {
	URL          string               `json:"url"`
	Verification ArtifactVerification `json:"verification"`
	// Detail says how a download is checked when Verification can't, such as
	// a Git clone at a pinned commit.
	Detail string `json:"detail,omitempty"`
}

// Description is what a command would change. AlreadySatisfied means the
// command would change nothing.
type Description struct {
	// Partial means some changes or downloads could not be determined.
	Partial          bool            `json:"partial,omitempty"`
	SchemaVersion    int             `json:"schema_version"`
	Plugin           string          `json:"plugin"`
	Command          string          `json:"command"`
	Args             []string        `json:"args,omitempty"`
	AlreadySatisfied bool            `json:"already_satisfied"`
	Actions          []PlannedAction `json:"actions"`
	// Downloads are the files the command would download. For a command the
	// schema lists in AnnotationDescribedSources, they include every URL built
	// into the plugin that this request would fetch.
	Downloads []PlannedDownload `json:"downloads,omitempty"`
	Notes     []string          `json:"notes,omitempty"`
}

// Validate checks a Description against the schema.
func (d Description) Validate() error {
	if d.SchemaVersion != DescriptionSchemaVersion {
		return fmt.Errorf("unsupported description schema_version %d (want %d)", d.SchemaVersion, DescriptionSchemaVersion)
	}
	if strings.TrimSpace(d.Plugin) == "" || strings.TrimSpace(d.Command) == "" {
		return errors.New("description needs plugin and command")
	}
	changes := len(d.Actions) > 0 || len(d.Downloads) > 0
	if d.AlreadySatisfied && changes {
		return errors.New("description is already_satisfied but lists changes")
	}
	if !d.AlreadySatisfied && !changes {
		return errors.New("description lists no changes but is not already_satisfied")
	}
	for i, action := range d.Actions {
		switch action.Kind {
		case ActionPackage, ActionRepository, ActionService, ActionGroup, ActionFile, ActionDownload, ActionShell:
		default:
			return fmt.Errorf("action %d: unknown kind %q", i, action.Kind)
		}
		if action.Scope != ScopeUser && action.Scope != ScopeSystem {
			return fmt.Errorf("action %d: unknown scope %q", i, action.Scope)
		}
		if strings.TrimSpace(action.Target) == "" {
			return fmt.Errorf("action %d: empty target", i)
		}
	}
	for i, download := range d.Downloads {
		parsed, err := url.Parse(download.URL)
		if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
			return fmt.Errorf("download %d: invalid URL %q", i, download.URL)
		}
	}
	return nil
}

// ParseDescription decodes and validates a plugin's describe output.
func ParseDescription(data []byte) (Description, error) {
	var description Description
	if err := json.Unmarshal(data, &description); err != nil {
		return Description{}, fmt.Errorf("invalid description JSON: %w", err)
	}
	if err := description.Validate(); err != nil {
		return Description{}, err
	}
	return description, nil
}

// Changes runs a command's changes, or only records them when describing.
// Write the command once against Changes, and Describe and Execute share it.
type Changes struct {
	describing bool
	actions    []PlannedAction
	downloads  []PlannedDownload
	notes      []string
}

// NewChanges returns Changes that run each change, or, when describing is
// true, only record it.
func NewChanges(describing bool) *Changes {
	return &Changes{describing: describing}
}

// Describing reports whether changes are only being recorded.
func (c *Changes) Describing() bool {
	return c.describing
}

// Do records action and, unless describing, runs it.
func (c *Changes) Do(action PlannedAction, run func() error) error {
	c.actions = append(c.actions, action)
	if c.describing || run == nil {
		return nil
	}
	return run()
}

// Download records a download the next change performs. Perform the download
// itself inside Do.
func (c *Changes) Download(download PlannedDownload) {
	c.downloads = append(c.downloads, download)
}

// Note records something the user should know, such as needing to log out.
func (c *Changes) Note(note string) {
	c.notes = append(c.notes, note)
}

// Description returns what was recorded. A command that recorded no actions or
// downloads is already satisfied.
func (c *Changes) Description(plugin, command string, args []string) Description {
	return Description{
		SchemaVersion:    DescriptionSchemaVersion,
		Plugin:           plugin,
		Command:          command,
		Args:             append([]string(nil), args...),
		AlreadySatisfied: len(c.actions) == 0 && len(c.downloads) == 0,
		Actions:          append([]PlannedAction{}, c.actions...),
		Downloads:        append([]PlannedDownload(nil), c.downloads...),
		Notes:            append([]string(nil), c.notes...),
	}
}

// DescribePlugin asks an installed v2 plugin what req would change. It never
// elevates, never reads stdin, and returns ErrDescribeUnsupported when the
// plugin does not advertise describe support or declines the command.
func (em *ExecutableManager) DescribePlugin(ctx context.Context, pluginName string, req Request) (Description, error) {
	return em.DescribePluginWithOptions(ctx, pluginName, req, PluginRunOptions{})
}

// DescribePluginWithOptions is DescribePlugin with the working directory and
// environment the request itself would run with, which can decide what it
// changes: a relative path, or where a tool is installed. The plugin's streams
// stay unconnected.
func (em *ExecutableManager) DescribePluginWithOptions(ctx context.Context, pluginName string, req Request, opts PluginRunOptions) (Description, error) {
	if err := ctx.Err(); err != nil {
		return Description{}, err
	}
	em.mu.RLock()
	filter := em.pluginFilter
	em.mu.RUnlock()
	if filter != nil {
		if err := filter(pluginName); err != nil {
			return Description{}, err
		}
	}
	plugin, exists := em.ListPluginsWithContext(ctx)[pluginName]
	if err := ctx.Err(); err != nil {
		return Description{}, err
	}
	if !exists {
		return Description{}, fmt.Errorf("plugin %s is not installed", pluginName)
	}
	if err := plugin.CheckAPIVersion(pluginName); err != nil {
		return Description{}, err
	}
	if !plugin.SupportsDescribe {
		return Description{}, ErrDescribeUnsupported
	}

	target := strings.TrimSpace(req.TargetCommand)
	if target == "" {
		target = strings.TrimSpace(req.Command)
	}
	if target == "" {
		return Description{}, fmt.Errorf("%s describe requires a target command", pluginName)
	}

	describeReq := req
	describeReq.APIVersion = APIVersion
	describeReq.Command = CommandDescribe
	describeReq.TargetCommand = target
	describeReq.Options.DryRun = true
	describeReq.Options.Unattended = true

	resp, err := RunBinary(WithUnattended(ctx), plugin.Path, describeReq, nil, PluginRunOptions{Env: opts.Env, Dir: opts.Dir})
	if err != nil {
		if ExitStatus(err) == DescribeUnsupportedExitCode {
			return Description{}, ErrDescribeUnsupported
		}
		return Description{}, fmt.Errorf("%s describe %s failed: %w", pluginName, target, err)
	}
	if ctx.Err() != nil {
		return Description{}, ctx.Err()
	}
	return ExtractDescription(pluginName, target, resp)
}

// ExtractDescription decodes and validates a Description from a describe response.
func ExtractDescription(pluginName, targetCommand string, resp Response) (Description, error) {
	for _, res := range resp.Results {
		if len(res.Data) == 0 {
			continue
		}
		description, err := ParseDescription(res.Data)
		if err != nil {
			return Description{}, fmt.Errorf("%s describe %s: %w", pluginName, targetCommand, err)
		}
		if description.Plugin != pluginName || description.Command != targetCommand {
			return Description{}, fmt.Errorf("%s describe %s returned a description of %s %s", pluginName, targetCommand, description.Plugin, description.Command)
		}
		return description, nil
	}
	return Description{}, fmt.Errorf("%s describe %s returned no description", pluginName, targetCommand)
}
