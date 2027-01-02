package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	desktopID      = "Docker.DockerDesktop"
	defaultBackend = "wsl-2"
)

// desktopBackends are the values of --backend that Docker's installer takes. It
// fails without a reason for any other.
var desktopBackends = []string{"docker-vmm", defaultBackend, "hyper-v"}

// WingetItem is the per-item payload accepted by the winget plugin.
type WingetItem struct {
	sdk.PackagesItem
	LeaveTerms   bool          `json:"leave_terms,omitempty"`
	Backend      string        `json:"backend,omitempty" devex:"enum=docker-vmm|wsl-2|hyper-v,description=How a new Docker Desktop runs Linux containers; an upgrade keeps the one it uses"`
	Scope        string        `json:"scope,omitempty"`
	Query        string        `json:"query,omitempty"`
	VisualStudio *VisualStudio `json:"visual_studio,omitempty" devex:"description=Required workloads and components for one Visual Studio product at system scope"`
}

func (i WingetItem) effectivePackages() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i WingetItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// WingetSettings holds provider-wide settings for winget commands.
type WingetSettings struct {
	Scope string `json:"scope,omitempty"`
	Query string `json:"query,omitempty"`
}

// request is a validated list of package identifiers and an optional scope.
type request struct {
	offline bool
	ids     []string
	backend string // for a new Docker Desktop
	scope   string // "", "user" or "machine"
}

// parseRequest validates package identifiers and resolves an optional scope
// ("user" or "machine") from request options, settings, or per-item fields.
// Any unsupported item option is rejected so callers cannot smuggle native
// winget flags through.
func parseRequest(cc *sdk.CommandContext, items []WingetItem, settings WingetSettings) (request, error) {
	var req request
	scopeSet := false
	applyScope := func(value string) error {
		if value == "system" {
			value = "machine"
		}
		if value != "user" && value != "machine" {
			return fmt.Errorf("option --scope must be user or machine, not %q", value)
		}
		if scopeSet && value != req.scope {
			return fmt.Errorf("conflicting --scope values %q and %q", req.scope, value)
		}
		req.scope, scopeSet = value, true
		return nil
	}

	if cc != nil {
		req.offline = cc.Options.Offline
	}
	if cc != nil && cc.Options.Scope != "" {
		if err := applyScope(cc.Options.Scope); err != nil {
			return req, err
		}
	}
	// A global default cannot opt a Visual Studio install into administrator
	// access. It still holds for the other items.
	declared := scopeSet
	others := len(items) == 0 || slices.ContainsFunc(items, func(item WingetItem) bool { return item.VisualStudio == nil })
	if settings.Scope != "" && others {
		if err := applyScope(settings.Scope); err != nil {
			return req, err
		}
	}

	seen := make(map[string]bool)
	for _, item := range items {
		if item.Scope != "" {
			if item.VisualStudio != nil {
				return req, fmt.Errorf("visual_studio requires scope: system on the install option, outside winget")
			}
			if err := applyScope(item.Scope); err != nil {
				return req, err
			}
			declared = true
		}
		for k, v := range item.Options {
			if item.VisualStudio != nil {
				return req, fmt.Errorf("visual_studio does not accept options.%s: use scope: system on the install option and let Visual Studio Installer remove the whole product", k)
			}
			if k == "source" {
				source, ok := v.(string)
				if !ok || strings.TrimSpace(source) == "" || strings.HasPrefix(source, "-") || strings.ContainsAny(source, "\x00\r\n") {
					return req, fmt.Errorf("option --source requires one source name")
				}
				continue
			}
			if k != "scope" {
				return req, fmt.Errorf("unsupported option %q: only --scope and --source are accepted", k)
			}
			s, ok := v.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return req, fmt.Errorf("option --scope requires user or machine")
			}
			if err := applyScope(s); err != nil {
				return req, err
			}
		}
		pkgs := item.effectivePackages()
		if item.VisualStudio != nil {
			if err := item.VisualStudio.validate(pkgs); err != nil {
				return req, err
			}
		}
		if item.Backend != "" {
			if !slices.Contains(desktopBackends, item.Backend) {
				return req, fmt.Errorf("backend must be %s, not %q", strings.Join(desktopBackends, ", "), item.Backend)
			}
			if req.backend != "" && req.backend != item.Backend {
				return req, fmt.Errorf("conflicting backend values %q and %q", req.backend, item.Backend)
			}
			req.backend = item.Backend
		}
		if len(pkgs) == 0 {
			return req, fmt.Errorf("invalid winget package identifier %q: use the exact Id column from winget search, such as Git.Git or 9NBLGGH4NNS1", item.ID)
		}
		for _, id := range pkgs {
			if item.LeaveTerms && !strings.EqualFold(id, desktopID) {
				return req, fmt.Errorf("leave_terms: no installer override for %s", id)
			}
			if item.Backend != "" && !strings.EqualFold(id, desktopID) {
				return req, fmt.Errorf("backend: only %s has one, not %s", desktopID, id)
			}
			if !seen[id] {
				seen[id] = true
				req.ids = append(req.ids, id)
			}
		}
	}

	if hasStudio(items) && cc != nil && !cc.Options.DryRun && nativeVerb[cc.Request.Command] != "" && (!declared || req.scope != "machine") {
		return req, sdk.NewAuthorizationRequiredError(visualStudioAdmin, nil)
	}
	if err := validateIDs(req.ids); err != nil {
		return req, err
	}
	return req, nil
}

func (r request) scopeArgs() []string {
	if r.scope == "" {
		return nil
	}
	return []string{"--scope", r.scope}
}

func (r request) changeArgs(command, id, source string) []string {
	verb := nativeVerb[command]
	argv := []string{verb, "--id", id, "--exact"}
	// Inventory and removal must also find applications without a source.
	if verb == "install" || verb == "upgrade" {
		if source == "" && storeID.MatchString(id) {
			source = "msstore"
		}
		argv = append(argv, "--source", cmp.Or(source, "winget"))
	}
	argv = append(argv, changeFlags(command, id, r.backend)...)
	if verb == "install" {
		argv = append(argv, "--no-upgrade")
	}
	return append(argv, r.scopeArgs()...)
}

// privilege is system scope only for an explicit machine-scope request. Without
// a scope winget runs as the current user and asks Windows to elevate any
// installer that needs it, so a declined prompt is reported by explain.
func (r request) privilege() sdk.OperationScope {
	if r.scope == "machine" {
		return sdk.ScopeSystem
	}
	return sdk.ScopeUser
}

var (
	// Community repository identifiers follow the manifest schema: 2-8
	// dot-separated segments of up to 32 characters, such as Git.Git or
	// Microsoft.VisualStudioCode.Insiders.
	communityID = regexp.MustCompile(`^[^.\s\\/:*?"<>|\x00-\x1f]{1,32}(\.[^.\s\\/:*?"<>|\x00-\x1f]{1,32}){1,7}$`)
	// Microsoft Store identifiers, such as 9NBLGGH4NNS1 or XP89DCGQ3K6VLD.
	storeID = regexp.MustCompile(`^(9[0-9A-Z]{11}|XP[0-9A-Z]{12})$`)
)

func validateIDs(ids []string) error {
	if len(ids) == 0 {
		return fmt.Errorf("no package identifiers specified")
	}
	for _, id := range ids {
		if strings.HasPrefix(id, "-") || len(id) > 128 || (!communityID.MatchString(id) && !storeID.MatchString(id)) {
			return fmt.Errorf("invalid winget package identifier %q: use the exact Id column from winget search, such as Git.Git or 9NBLGGH4NNS1", id)
		}
	}
	return nil
}
