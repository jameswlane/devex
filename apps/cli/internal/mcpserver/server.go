// Package mcpserver exposes DevEx operations to Model Context Protocol clients
// over stdio.
//
// By default every tool is backed by internal/agentapi and is read-only: no
// tool installs, removes or configures anything, runs package managers,
// plugins or hooks, or writes files. With Options.Mutations, install and
// uninstall tools are added; they execute only a plan the server issued
// earlier, identified by its plan_id and digest (see mutations.go).
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	// DefaultRequestTimeout bounds each tool call and resource read.
	DefaultRequestTimeout = 30 * time.Second
	// DefaultMutationTimeout bounds a confirmed install or uninstall.
	DefaultMutationTimeout = 30 * time.Minute
	// DefaultListLimit and MaxListLimit bound list_apps results.
	DefaultListLimit = 50
	MaxListLimit     = 200
	// MaxNames bounds the application names a status or plan request may name.
	MaxNames = 100
	// MaxTextLength bounds free-text request fields.
	MaxTextLength = 200
	// EffectiveConfigURI is the only resource the server exposes.
	EffectiveConfigURI = "devex://config/effective"
	// uncheckedPluginSectionMessage explains why validate_config does not check
	// plugin-owned sections against plugin schemas.
	uncheckedPluginSectionMessage = `not checked: validate_config does not run plugins; run "devex config validate" to check plugin sections`
)

// Options configures a read-only DevEx MCP server.
type Options struct {
	Version        string
	Settings       config.CrossPlatformSettings
	Repo           types.Repository
	RequestTimeout time.Duration
	withTimeout    func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	// ConfigError is why the configuration could not be loaded, if it could
	// not. Settings are then incomplete, so every tool that depends on them
	// returns this error; detect_platform and validate_config still work.
	ConfigError error
	// DetectPlatform replaces platform detection in tests.
	DetectPlatform func(context.Context) (*platform.Platform, error)
	// Mutations registers the install and uninstall tools; Executor runs them.
	Mutations bool
	Executor  Executor
	// PlanTTL is how long a prepared plan can be confirmed.
	PlanTTL time.Duration
	// MutationTimeout bounds a confirmed install or uninstall.
	MutationTimeout time.Duration
	// Clock replaces time.Now in tests.
	Clock func() time.Time
}

// ReadOnlyTools lists every tool the server registers.
var ReadOnlyTools = []string{"list_apps", "detect_platform", "get_status", "validate_config", "plan_install"}

type server struct {
	opts Options
	// slot serializes requests: agentapi reads process-global Viper state, so
	// concurrent requests must not observe each other's configuration access.
	// It is a one-slot semaphore rather than a mutex so a queued request
	// stops waiting when it is cancelled or its deadline passes. It also
	// serializes package-manager mutations and guards plans.
	slot  chan struct{}
	plans map[string]*storedPlan
}

// New returns an MCP server with the read-only DevEx tools and the redacted
// effective-configuration resource.
func New(opts Options) *mcp.Server {
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = DefaultRequestTimeout
	}
	if opts.withTimeout == nil {
		opts.withTimeout = context.WithTimeout
	}
	if opts.DetectPlatform == nil {
		opts.DetectPlatform = agentapi.DetectPlatform
	}
	if opts.MutationTimeout <= 0 {
		opts.MutationTimeout = DefaultMutationTimeout
	}
	if opts.PlanTTL <= 0 {
		opts.PlanTTL = DefaultPlanTTL
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	s := &server{opts: opts, slot: make(chan struct{}, 1), plans: map[string]*storedPlan{}}

	impl := &mcp.Implementation{Name: "devex", Title: "DevEx", Version: opts.Version}
	srv := mcp.NewServer(impl, &mcp.ServerOptions{
		Instructions: "Read-only DevEx tools. They inspect the application catalog, platform, tracked installation records, configuration and install plans. None of them installs, removes or changes anything.",
	})

	readOnly := func(title string) *mcp.ToolAnnotations {
		closed := false
		return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed}
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "list_apps",
		Description: "List applications DevEx can install, applications DevEx has recorded as installed, or application categories. Results are capped; truncated reports whether more matched.",
		Annotations: readOnly("List applications"),
	}, s.listApps)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "detect_platform",
		Description: "Detect the operating system, distribution, desktop environment, architecture and available package managers.",
		Annotations: readOnly("Detect platform"),
	}, s.detectPlatform)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "get_status",
		Description: "Report applications from DevEx's installation records. It does not run package managers or plugins, so it reports installation status as unknown rather than probing the system.",
		Annotations: readOnly("Get status"),
	}, s.getStatus)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "validate_config",
		Description: "Validate the DevEx configuration and return structured diagnostics without fixing anything. It does not run plugins, so user-written plugin sections are reported as plugin_unvalidated (warnings normally, errors with strict); run `devex config validate` to check them.",
		Annotations: readOnly("Validate configuration"),
	}, s.validateConfig)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "plan_install",
		Description: "Build the install plan for the named applications or categories (the configured defaults when none are named) without executing anything.",
		Annotations: readOnly("Plan install"),
	}, s.planInstall)

	if opts.Mutations && opts.Executor != nil {
		s.registerMutations(srv)
	}

	srv.AddResource(&mcp.Resource{
		URI:         EffectiveConfigURI,
		Name:        "effective-config",
		Title:       "Effective DevEx configuration",
		Description: "Allowlisted effective application settings and their precedence. Scripts, URLs, environment values and paths are never included.",
		MIMEType:    "application/json",
	}, s.effectiveConfig)
	return srv
}

// begin applies the request deadline and then serializes the request.
func (s *server) begin(ctx context.Context) (context.Context, func(), error) {
	return s.beginWithin(ctx, s.opts.RequestTimeout)
}

// beginWithin applies timeout and then serializes the request. The deadline
// covers time spent queued behind other requests, and a request that is
// cancelled or times out while queued returns a categorized error without
// running its operation.
func (s *server) beginWithin(ctx context.Context, timeout time.Duration) (context.Context, func(), error) {
	ctx, cancel := s.opts.withTimeout(ctx, timeout)
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		cancel()
		return nil, nil, s.toolError(ctx.Err())
	}
	// select picks randomly when both are ready; never start expired work.
	if err := ctx.Err(); err != nil {
		<-s.slot
		cancel()
		return nil, nil, s.toolError(err)
	}
	// The first provider lookup may fetch the registry index: keep that
	// fetch within this request's deadline, not one of its own. Requests
	// are serialized, so no other request's lookups share it.
	restore := providers.UseContext(ctx)
	return ctx, func() {
		restore()
		cancel()
		<-s.slot
	}, nil
}

// toolError converts an error into a sanitized, categorized tool error.
func (s *server) toolError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("timeout: the request exceeded its deadline")
	}
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("cancelled: the request was cancelled")
	}
	apiErr := agentapi.APIError(err)
	if apiErr.Message == apiErr.Category {
		return errors.New(apiErr.Category)
	}
	return fmt.Errorf("%s: %s", apiErr.Category, redact(s.fileNamesOnly(apiErr.Message)))
}

// requireConfig fails a request that needs the configuration when it could not
// be loaded, rather than answer from the defaults.
func (s *server) requireConfig() error {
	if s.opts.ConfigError == nil {
		return nil
	}
	return fmt.Errorf("%w; fix the configuration and restart the DevEx MCP server", s.toolError(agentapi.ConfigError(s.opts.ConfigError)))
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("invalid_request: "+format, args...)
}

func checkText(field, value string) error {
	if len(value) > MaxTextLength {
		return invalid("%s must be at most %d characters", field, MaxTextLength)
	}
	return nil
}

func checkNames(field string, values []string) error {
	if len(values) > MaxNames {
		return invalid("%s may name at most %d entries", field, MaxNames)
	}
	for _, value := range values {
		if err := checkText(field, value); err != nil {
			return err
		}
	}
	return nil
}

// ListAppsInput selects what list_apps returns.
type ListAppsInput struct {
	Kind        string `json:"kind,omitempty" jsonschema:"available (default), installed or categories"`
	Category    string `json:"category,omitempty" jsonschema:"only applications in this category"`
	Search      string `json:"search,omitempty" jsonschema:"only applications whose name or description contains this text"`
	Method      string `json:"method,omitempty" jsonschema:"only applications using this install method"`
	Recommended bool   `json:"recommended,omitempty" jsonschema:"only recommended applications"`
	Limit       int    `json:"limit,omitempty" jsonschema:"maximum results to return (default 50, at most 200)"`
}

// ListAppsOutput is the list_apps result.
type ListAppsOutput struct {
	Warnings   []string                `json:"warnings,omitempty"`
	Kind       string                  `json:"kind"`
	Installed  []agentapi.InstalledApp `json:"installed"`
	Available  []agentapi.AvailableApp `json:"available"`
	Categories []agentapi.CategoryInfo `json:"categories"`
	Total      int                     `json:"total"`
	Truncated  bool                    `json:"truncated"`
}

func (s *server) listApps(ctx context.Context, _ *mcp.CallToolRequest, in ListAppsInput) (*mcp.CallToolResult, ListAppsOutput, error) {
	out := ListAppsOutput{Installed: []agentapi.InstalledApp{}, Available: []agentapi.AvailableApp{}, Categories: []agentapi.CategoryInfo{}}
	kind := in.Kind
	if kind == "" {
		kind = "available"
	}
	if kind != "available" && kind != "installed" && kind != "categories" {
		return nil, out, invalid("kind must be available, installed or categories")
	}
	for field, value := range map[string]string{"category": in.Category, "search": in.Search, "method": in.Method} {
		if err := checkText(field, value); err != nil {
			return nil, out, err
		}
	}
	limit := in.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	if limit < 1 || limit > MaxListLimit {
		return nil, out, invalid("limit must be between 1 and %d", MaxListLimit)
	}
	out.Kind = kind

	ctx, done, err := s.begin(ctx)
	if err != nil {
		return nil, out, err
	}
	defer done()
	if err := s.requireConfig(); err != nil {
		return nil, out, err
	}
	result, err := agentapi.List(ctx, s.opts.Repo, s.opts.Settings, agentapi.ListRequest{Kind: kind, Options: agentapi.ListCommandOptions{
		Format: "json", Category: in.Category, Search: in.Search, Method: in.Method, Recommended: in.Recommended,
	}})
	if err != nil {
		return nil, out, s.toolError(err)
	}
	// A provider lookup's fetch that hit the deadline leaves no providers;
	// report the timeout rather than that partial result.
	if err := ctx.Err(); err != nil {
		return nil, out, s.toolError(err)
	}
	out.Installed, out.Total, out.Truncated = capped(result.Installed, limit)
	if kind == "available" {
		out.Warnings = result.Warnings
		out.Available, out.Total, out.Truncated = capped(result.Available, limit)
	}
	if kind == "categories" {
		out.Categories, out.Total, out.Truncated = capped(result.Categories, limit)
	}
	return nil, out, nil
}

func capped[T any](items []T, limit int) ([]T, int, bool) {
	if items == nil {
		items = []T{}
	}
	if len(items) > limit {
		return items[:limit], len(items), true
	}
	return items, len(items), false
}

// Empty is the input of tools that take no arguments.
type Empty struct{}

func (s *server) detectPlatform(ctx context.Context, _ *mcp.CallToolRequest, _ Empty) (*mcp.CallToolResult, platform.Platform, error) {
	ctx, done, err := s.begin(ctx)
	if err != nil {
		return nil, platform.Platform{}, err
	}
	defer done()
	result, err := s.opts.DetectPlatform(ctx)
	if err != nil {
		return nil, platform.Platform{}, s.toolError(err)
	}
	if result == nil {
		return nil, platform.Platform{}, errors.New("unavailable: platform detection returned no result")
	}
	return nil, *result, nil
}

// StatusInput selects the applications get_status reports.
type StatusInput struct {
	Apps     []string `json:"apps,omitempty" jsonschema:"application names; all recorded applications when empty"`
	Category string   `json:"category,omitempty" jsonschema:"only applications in this category"`
}

// StatusOutput is the get_status result.
type StatusOutput struct {
	Apps []status.AppStatus `json:"apps"`
}

func (s *server) getStatus(ctx context.Context, _ *mcp.CallToolRequest, in StatusInput) (*mcp.CallToolResult, StatusOutput, error) {
	out := StatusOutput{Apps: []status.AppStatus{}}
	if err := checkNames("apps", in.Apps); err != nil {
		return nil, out, err
	}
	if err := checkText("category", in.Category); err != nil {
		return nil, out, err
	}
	ctx, done, err := s.begin(ctx)
	if err != nil {
		return nil, out, err
	}
	defer done()
	if err := s.requireConfig(); err != nil {
		return nil, out, err
	}
	var reader agentapi.StatusReader
	if s.opts.Repo != nil {
		reader = s.opts.Repo
	}
	// A nil probe never runs package managers or plugins.
	results, err := agentapi.Status(ctx, s.opts.Settings, reader, agentapi.StatusRequest{Names: in.Apps, Category: in.Category}, nil)
	if err != nil {
		return nil, out, s.toolError(err)
	}
	// A provider lookup's fetch that hit the deadline leaves no providers;
	// report the timeout rather than that partial result.
	if err := ctx.Err(); err != nil {
		return nil, out, s.toolError(err)
	}
	out.Apps = results
	return nil, out, nil
}

// ValidateInput configures validate_config.
type ValidateInput struct {
	Strict bool `json:"strict,omitempty" jsonschema:"treat warnings as failures"`
}

// ValidateOutput is the validate_config result.
type ValidateOutput struct {
	Valid                bool                  `json:"valid" jsonschema:"whether validation produced no errors"`
	Errors               int                   `json:"errors" jsonschema:"number of error diagnostics"`
	Warnings             int                   `json:"warnings" jsonschema:"number of warning diagnostics"`
	Infos                int                   `json:"infos" jsonschema:"number of informational diagnostics"`
	Diagnostics          []agentapi.Diagnostic `json:"diagnostics" jsonschema:"structured validation findings; user-written plugin sections are reported as plugin_unvalidated because validate_config does not run plugins"`
	PluginSchemasChecked bool                  `json:"plugin_schemas_checked" jsonschema:"always false because validate_config does not run plugins; run devex config validate to check plugin-owned sections"`
}

func (s *server) validateConfig(ctx context.Context, _ *mcp.CallToolRequest, in ValidateInput) (*mcp.CallToolResult, ValidateOutput, error) {
	ctx, done, err := s.begin(ctx)
	if err != nil {
		return nil, ValidateOutput{}, err
	}
	defer done()
	restoreInstalled := providers.SkipInstalled()
	defer restoreInstalled()
	settings := s.opts.Settings
	settings.PluginSchemas = pluginschema.NewUncheckedChecker(uncheckedPluginSectionMessage)
	result, err := agentapi.ValidateConfig(ctx, settings, in.Strict)
	if err != nil {
		return nil, ValidateOutput{}, s.toolError(err)
	}
	// Validation sees only what loaded, so a config.yaml that failed to load is
	// reported here.
	if s.opts.ConfigError != nil && result.Valid {
		result.Add(agentapi.Diagnostic{Severity: agentapi.SeverityError, Category: agentapi.CategorySchema, Message: redact(s.fileNamesOnly(agentapi.APIError(agentapi.ConfigError(s.opts.ConfigError)).Message))})
	}
	for i := range result.Diagnostics {
		result.Diagnostics[i].File = s.homeAsTilde(result.Diagnostics[i].File)
		result.Diagnostics[i].Message = s.homeAsTilde(sanitizeDiagnosticMessage(result.Diagnostics[i].Message))
	}
	return nil, ValidateOutput{
		Valid:                result.Valid,
		Errors:               result.Errors,
		Warnings:             result.Warnings,
		Infos:                result.Infos,
		Diagnostics:          result.Diagnostics,
		PluginSchemasChecked: false,
	}, nil
}

// PlanInput selects what plan_install plans.
type PlanInput struct {
	Apps       []string `json:"apps,omitempty" jsonschema:"application names to plan"`
	Categories []string `json:"categories,omitempty" jsonschema:"categories to plan"`
	Channel    string   `json:"channel,omitempty" jsonschema:"install channel to use (for example official, mise, brew)"`
}

func (s *server) planInstall(ctx context.Context, _ *mcp.CallToolRequest, in PlanInput) (*mcp.CallToolResult, agentapi.Plan, error) {
	if err := checkNames("apps", in.Apps); err != nil {
		return nil, agentapi.Plan{}, err
	}
	if err := checkNames("categories", in.Categories); err != nil {
		return nil, agentapi.Plan{}, err
	}
	if err := checkText("channel", in.Channel); err != nil {
		return nil, agentapi.Plan{}, err
	}
	ctx, done, err := s.begin(ctx)
	if err != nil {
		return nil, agentapi.Plan{}, err
	}
	defer done()
	if err := s.requireConfig(); err != nil {
		return nil, agentapi.Plan{}, err
	}
	plan, err := agentapi.PlanInstall(ctx, s.opts.Settings, agentapi.PlanRequest{
		Names:               in.Apps,
		Categories:          in.Categories,
		Channel:             in.Channel,
		Repo:                s.opts.Repo,
		RefuseChannelSwitch: true,
	})
	if err != nil {
		return nil, agentapi.Plan{}, s.toolError(err)
	}
	return nil, plan, nil
}

func (s *server) effectiveConfig(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	if req.Params.URI != EffectiveConfigURI {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	ctx, done, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	if err := s.requireConfig(); err != nil {
		return nil, err
	}
	effective, err := agentapi.Effective(ctx, s.opts.Settings)
	if err != nil {
		return nil, s.toolError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, s.toolError(err)
	}
	data, err := json.Marshal(effective)
	if err != nil {
		return nil, fmt.Errorf("internal: encode effective configuration: %w", err)
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: EffectiveConfigURI, MIMEType: "application/json", Text: string(data)}}}, nil
}
