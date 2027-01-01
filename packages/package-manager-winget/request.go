package main

import (
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// WingetItem is the per-item payload accepted by the winget plugin.
type WingetItem struct {
	sdk.PackagesItem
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
	ids   []string
	scope string // "", "user" or "machine"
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

	if cc != nil && cc.Options.Scope != "" {
		if err := applyScope(cc.Options.Scope); err != nil {
			return req, err
		}
	}
	if settings.Scope != "" {
		if err := applyScope(settings.Scope); err != nil {
			return req, err
		}
	}

	seen := make(map[string]bool)
	hasVisualStudio := false
	for _, item := range items {
		if item.Scope != "" {
			if err := applyScope(item.Scope); err != nil {
				return req, err
			}
		}
		for k, v := range item.Options {
			// Structured catalog items retain options.flags. Accept the same
			// scope selector as the package-only path, never installer flags.
			if k == "flags" && item.VisualStudio != nil {
				scope, err := studioFlagScope(v)
				if err != nil {
					return req, err
				}
				if err := applyScope(scope); err != nil {
					return req, err
				}
				continue
			}
			if k != "scope" {
				return req, fmt.Errorf("unsupported option %q: only --scope=user or --scope=machine is accepted", k)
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
			hasVisualStudio = true
		}
		if len(pkgs) == 0 {
			return req, fmt.Errorf("invalid winget package identifier %q: use the exact Id column from winget search, such as Git.Git or 9NBLGGH4NNS1", item.ID)
		}
		for _, id := range pkgs {
			if !seen[id] {
				seen[id] = true
				req.ids = append(req.ids, id)
			}
		}
	}

	if hasVisualStudio && cc != nil && !cc.Options.DryRun && nativeVerb[cc.Request.Command] != "" && req.scope != "machine" {
		return req, sdk.NewAuthorizationRequiredError(visualStudioAdmin, nil)
	}
	if err := validateIDs(req.ids); err != nil {
		return req, err
	}
	return req, nil
}

func studioFlagScope(value any) (string, error) {
	flags, ok := value.([]any)
	if ok && len(flags) == 1 {
		if flag, ok := flags[0].(string); ok && strings.HasPrefix(flag, "--scope=") {
			return strings.TrimPrefix(flag, "--scope="), nil
		}
	}
	if ok && len(flags) == 2 && flags[0] == "--scope" {
		if scope, ok := flags[1].(string); ok {
			return scope, nil
		}
	}
	return "", fmt.Errorf("visual_studio accepts only a --scope flag")
}

func (r request) scopeArgs() []string {
	if r.scope == "" {
		return nil
	}
	return []string{"--scope", r.scope}
}

func (r request) changeArgs(command, id string) []string {
	verb := nativeVerb[command]
	argv := []string{verb, "--id", id, "--exact"}
	if command == sdk.CommandUninstall {
		argv = append(argv, "--silent", "--accept-source-agreements", "--disable-interactivity")
	} else {
		argv = append(argv, packageChange...)
	}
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
