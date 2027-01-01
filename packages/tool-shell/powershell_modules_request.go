package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

func resolvePSModulesRequest(items []ShellItem, settings ShellSettings) (psModulesRequest, error) {
	action, targets, err := resolvePSModulesAction(items, settings)
	if err != nil {
		return psModulesRequest{}, err
	}
	repo := strings.TrimSpace(settings.PowerShellRepository)
	if repo == "" {
		repo = defaultPSRepository
	}
	if err := validatePSRepoName(repo); err != nil {
		return psModulesRequest{}, err
	}
	modules, err := parsePSModuleSpecs(settings.PowerShellModules)
	if err != nil {
		return psModulesRequest{}, err
	}
	return psModulesRequest{
		action:     action,
		targets:    targets,
		modules:    modules,
		repository: repo,
	}, nil
}

// collectPSModuleArgs returns no action for a blank argument: dropping it would
// turn the removal of one module into the removal of all.
func collectPSModuleArgs(items []ShellItem, initialAction string) (string, []string) {
	action := initialAction
	var rawArgs []string
	for _, item := range items {
		if action == "" && strings.TrimSpace(item.Action) != "" {
			action = strings.TrimSpace(item.Action)
		}
		tokens := itemTokens(item)
		if slices.Contains(tokens, "") {
			return "", nil
		}
		rawArgs = append(rawArgs, tokens...)
	}
	if action == "" && len(rawArgs) > 0 {
		action = rawArgs[0]
		rawArgs = rawArgs[1:]
	}
	return action, rawArgs
}

func itemTokens(item ShellItem) []string {
	if len(item.Packages) > 0 {
		tokens := make([]string, 0, len(item.Packages))
		for _, pkg := range item.Packages {
			tokens = append(tokens, strings.TrimSpace(pkg))
		}
		return tokens
	}
	if id := strings.TrimSpace(item.ID); id != "" {
		return []string{id}
	}
	return nil
}

func resolvePSModulesAction(items []ShellItem, settings ShellSettings) (string, []string, error) {
	action, rawArgs := collectPSModuleArgs(items, strings.TrimSpace(settings.Action))
	if action != psActionApply && action != psActionRemove {
		return "", nil, errors.New(psModulesUsageMessage)
	}
	if action == psActionApply && len(rawArgs) > 0 {
		return "", nil, errors.New(psModulesUsageMessage)
	}
	targets := make([]string, 0, len(rawArgs))
	for _, name := range rawArgs {
		if err := validatePSModuleName(name); err != nil {
			return "", nil, err
		}
		targets = append(targets, name)
	}
	return action, targets, nil
}

func parsePSModuleSpecs(raw json.RawMessage) ([]psModuleSpec, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, fmt.Errorf("decode powershell_modules: %w", err)
	}
	specs := make([]psModuleSpec, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for i, entry := range entries {
		spec, err := parseOnePSModuleSpec(entry)
		if err != nil {
			return nil, fmt.Errorf("powershell_modules[%d]: %w", i, err)
		}
		key := strings.ToLower(spec.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate PowerShell module %q in powershell_modules", spec.Name)
		}
		seen[key] = true
		specs = append(specs, spec)
	}
	return specs, nil
}

func parseOnePSModuleSpec(raw json.RawMessage) (psModuleSpec, error) {
	var asName string
	if err := json.Unmarshal(raw, &asName); err == nil {
		asName = strings.TrimSpace(asName)
		if err := validatePSModuleName(asName); err != nil {
			return psModuleSpec{}, err
		}
		return psModuleSpec{Name: asName}, nil
	}
	var spec psModuleSpec
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&spec); err != nil {
		return psModuleSpec{}, fmt.Errorf("expected module name string or {name, version} object: %w", err)
	}
	spec.Name = strings.TrimSpace(spec.Name)
	spec.Version = strings.TrimSpace(spec.Version)
	if err := validatePSModuleName(spec.Name); err != nil {
		return psModuleSpec{}, err
	}
	if spec.Version != "" {
		if err := validatePSVersion(spec.Version); err != nil {
			return psModuleSpec{}, err
		}
	}
	return spec, nil
}

func isBlockingModulePolicy(policy string) bool {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "", "restricted", "allsigned", "unreadable":
		return true
	default:
		return false
	}
}

func modulePolicyError(ed powershell.Edition) string {
	policy := strings.TrimSpace(ed.Policy)
	if policy == "" {
		policy = "unreadable"
	}
	if ed.Blocked != "" {
		return fmt.Sprintf("%s: %s", ed.Name, ed.Blocked)
	}
	return fmt.Sprintf("%s: PowerShell execution policy %s blocks module operations. Review Get-ExecutionPolicy -List before running Set-ExecutionPolicy -Scope CurrentUser RemoteSigned. DevEx does not change execution policy.", ed.Name, policy)
}

func untrustedRepoError(ed powershell.Edition, repo string, exists bool, policy string) string {
	if !exists {
		return fmt.Sprintf("%s: repository %s is not registered or trusted. Register it and run: Set-PSRepository -Name %s -InstallationPolicy Trusted. DevEx does not change repository trust.", ed.Name, repo, repo)
	}
	if policy == "" {
		policy = "Untrusted"
	}
	return fmt.Sprintf("%s: repository %s is not trusted (policy: %s). Run: Set-PSRepository -Name %s -InstallationPolicy Trusted. DevEx does not change repository trust.", ed.Name, repo, policy, repo)
}

func missingNuGetError(ed powershell.Edition) string {
	return fmt.Sprintf("%s: NuGet package provider (>= 2.8.5.201) is not installed. Run: Install-PackageProvider -Name NuGet -MinimumVersion 2.8.5.201 -Scope CurrentUser. DevEx does not install package providers automatically.", ed.Name)
}

func psVersionAtLeast(have, want string) (bool, error) {
	want = strings.TrimSpace(want)
	if want == "" {
		return true, nil
	}
	haveParts, err := parsePSVersionParts(have)
	if err != nil {
		return false, err
	}
	wantParts, err := parsePSVersionParts(want)
	if err != nil {
		return false, err
	}
	maxLen := max(len(haveParts), len(wantParts))
	for i := range maxLen {
		var h, w int
		if i < len(haveParts) {
			h = haveParts[i]
		}
		if i < len(wantParts) {
			w = wantParts[i]
		}
		if h != w {
			return h > w, nil
		}
	}
	return true, nil
}

func parsePSVersionParts(raw string) ([]int, error) {
	core, _, _ := strings.Cut(strings.TrimSpace(raw), "-")
	if core == "" {
		return nil, fmt.Errorf("empty PowerShell version")
	}
	segments := strings.Split(core, ".")
	parts := make([]int, 0, len(segments))
	for _, seg := range segments {
		n, err := strconv.Atoi(seg)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid PowerShell version %q", raw)
		}
		parts = append(parts, n)
	}
	return parts, nil
}
