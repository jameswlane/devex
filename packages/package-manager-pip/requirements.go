package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type pipTargets struct {
	packages []string
	files    []string
}

func (t pipTargets) empty() bool {
	return len(t.packages) == 0 && len(t.files) == 0
}

// collectTargets returns the packages and requirements files a request names,
// each file once.
func (p *PipPlugin) collectTargets(items []PipItem, settings PipSettings, requirePerItem bool) (pipTargets, error) {
	var targets pipTargets
	seenFiles := make(map[string]struct{})
	addFile := func(path string) error {
		if path == "" {
			return nil
		}
		if err := p.validateFilePath(path); err != nil {
			return fmt.Errorf("invalid requirements file path: %w", err)
		}
		key := filepath.Clean(path)
		if _, dup := seenFiles[key]; dup {
			return nil
		}
		seenFiles[key] = struct{}{}
		targets.files = append(targets.files, path)
		return nil
	}

	if err := addFile(settings.requirementsFile()); err != nil {
		return pipTargets{}, err
	}

	for _, item := range items {
		pkgs := item.effectivePackages()
		reqFile := item.requirementsFile()
		if requirePerItem && len(pkgs) == 0 && reqFile == "" {
			return pipTargets{}, fmt.Errorf("no packages specified")
		}
		for _, pkg := range pkgs {
			if err := p.validatePackageName(pkg); err != nil {
				return pipTargets{}, fmt.Errorf("invalid package name: %w", err)
			}
			targets.packages = append(targets.packages, pkg)
		}
		if err := addFile(reqFile); err != nil {
			return pipTargets{}, err
		}
	}
	return targets, nil
}

func checkRequirementsFilesExist(files []string) error {
	for _, f := range files {
		info, err := os.Stat(f)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("requirements file not found: %s", f)
			}
			return fmt.Errorf("failed to access requirements file %s: %w", f, err)
		}
		if info.IsDir() {
			return fmt.Errorf("requirements path is a directory: %s", f)
		}
	}
	return nil
}

func pipInstallArgs(userMode, upgradeMode bool, pkgs, files []string) []string {
	args := []string{"install"}
	if userMode {
		args = append(args, "--user")
	}
	if upgradeMode {
		args = append(args, "--upgrade")
	}
	return appendPipTargets(args, pkgs, files)
}

func appendPipTargets(base, pkgs, files []string) []string {
	args := append(append([]string(nil), base...), pkgs...)
	for _, f := range files {
		args = append(args, "-r", f)
	}
	return args
}

func itemChanges(item PipItem, action string) []sdk.Change {
	pkgs := item.effectivePackages()
	reqFile := item.requirementsFile()
	targets := make([]string, 0, len(pkgs)+1)
	targets = append(targets, pkgs...)
	if reqFile != "" {
		targets = append(targets, reqFile)
	}
	return pipChanges(targets, action)
}

func pipResults(items []PipItem, files []string, status sdk.ResultStatus, action string) []sdk.Result {
	if len(items) == 0 {
		results := make([]sdk.Result, 0, len(files))
		for _, f := range files {
			results = append(results, sdk.Result{
				Item:    f,
				Status:  status,
				Changes: pipChanges([]string{f}, action),
			})
		}
		return results
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:    item.itemID(),
			Status:  status,
			Changes: itemChanges(item, action),
		})
	}
	return results
}

func appendDescribeActions(actions []sdk.PlannedAction, targets pipTargets, scope sdk.OperationScope, pkgDetail, fileDetail string) []sdk.PlannedAction {
	for _, pkg := range targets.packages {
		actions = append(actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: pkg,
			Scope:  scope,
			Detail: fmt.Sprintf(pkgDetail, pkg),
		})
	}
	for _, f := range targets.files {
		actions = append(actions, sdk.PlannedAction{
			Kind:   sdk.ActionPackage,
			Target: f,
			Scope:  scope,
			Detail: fmt.Sprintf(fileDetail, f),
		})
	}
	return actions
}

// listInstalledPackages queries pip in the same scope and interpreter as a
// mutation and returns a map of PEP 503 normalized package name to version.
func listInstalledPackages(ctx context.Context, useSudo, userMode bool) (map[string]string, error) {
	args := []string{"list", "--format=json"}
	if userMode && !useSudo && !isVirtualEnvActive() && !usesMise("pip") {
		args = []string{"list", "--user", "--format=json"}
	}
	output, err := pipOutput(ctx, useSudo, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list installed Python packages: %w", err)
	}
	var listed []struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(output), &listed); err != nil {
		return nil, fmt.Errorf("failed to parse installed Python packages: %w", err)
	}
	installed := make(map[string]string, len(listed))
	for _, pkg := range listed {
		if norm := normalizePackageName(pkg.Name); norm != "" {
			installed[norm] = pkg.Version
		}
	}
	return installed, nil
}

// specifierSatisfied reports whether specifier is already satisfied by the
// installed packages map (checking version clauses and, for extras, pip's
// dry-run report).
func specifierSatisfied(ctx context.Context, installed map[string]string, specifier string) (bool, error) {
	ver, ok := installed[normalizePackageName(specifier)]
	if !ok {
		return false, nil
	}
	if !satisfiesSpecifier(ver, specifier) {
		return false, nil
	}
	if !strings.Contains(specifier, "[") {
		return true, nil
	}
	satisfied, err := isSatisfied(ctx, specifier, specifier)
	if errors.Is(err, errOldPip) {
		return false, nil
	}
	return satisfied, err
}

// parseRequirementsFile extracts package requirement specifiers from a pip
// requirements file (following nested -r/--requirement directives). unresolved
// is true if any entry (such as a bare URL or local path without #egg=) cannot
// be reduced to a package name statically.
func (p *PipPlugin) parseRequirementsFile(path string) ([]string, bool, error) {
	return p.parseRequirementsRecursive(path, make(map[string]bool))
}

func (p *PipPlugin) parseRequirementsRecursive(path string, visited map[string]bool) ([]string, bool, error) {
	clean := filepath.Clean(path)
	if visited[clean] {
		return nil, false, nil
	}
	visited[clean] = true

	data, err := fs.ReadFile(os.DirFS(filepath.Dir(clean)), filepath.Base(clean))
	if err != nil {
		return nil, false, fmt.Errorf("failed to read requirements file %s: %w", path, err)
	}

	var specs []string
	unresolved := false
	for _, line := range joinRequirementsLines(string(data)) {
		trimmed := stripRequirementsComment(line)
		if trimmed == "" {
			continue
		}
		if nested, ok := extractNestedRequirementFlag(trimmed); ok {
			nestedPath := filepath.Join(filepath.Dir(clean), nested)
			if err := p.validateFilePath(nestedPath); err != nil {
				return nil, false, fmt.Errorf("invalid nested requirements file %s: %w", nested, err)
			}
			subSpecs, subUnresolved, err := p.parseRequirementsRecursive(nestedPath, visited)
			if err != nil {
				return nil, false, err
			}
			specs = append(specs, subSpecs...)
			unresolved = unresolved || subUnresolved
			continue
		}
		if editable, ok := extractEditableFlag(trimmed); ok {
			if egg := extractEggName(editable); egg != "" {
				specs = append(specs, egg)
			} else {
				unresolved = true
			}
			continue
		}
		if strings.HasPrefix(trimmed, "-") {
			// Pip options (--index-url, --extra-index-url, -c, -f, etc.) are not packages.
			continue
		}
		req := stripTrailingPipFlags(trimmed)
		if req == "" {
			continue
		}
		if isUnresolvableRequirement(req) {
			if egg := extractEggName(req); egg != "" {
				specs = append(specs, egg)
			} else {
				unresolved = true
			}
			continue
		}
		if extractPackageName(req) == "" {
			unresolved = true
			continue
		}
		specs = append(specs, req)
	}
	return specs, unresolved, nil
}

func joinRequirementsLines(content string) []string {
	raw := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var lines []string
	var buf strings.Builder
	for _, line := range raw {
		if strings.HasSuffix(line, `\`) {
			buf.WriteString(strings.TrimSuffix(line, `\`))
			continue
		}
		buf.WriteString(line)
		lines = append(lines, buf.String())
		buf.Reset()
	}
	if buf.Len() > 0 {
		lines = append(lines, buf.String())
	}
	return lines
}

func stripRequirementsComment(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return ""
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] == '#' && i > 0 && (trimmed[i-1] == ' ' || trimmed[i-1] == '\t') {
			return strings.TrimSpace(trimmed[:i])
		}
	}
	return trimmed
}

func extractNestedRequirementFlag(line string) (string, bool) {
	for _, prefix := range []string{"-r ", "--requirement ", "-r=", "--requirement="} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

func extractEditableFlag(line string) (string, bool) {
	for _, prefix := range []string{"-e ", "--editable ", "-e=", "--editable="} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

func stripTrailingPipFlags(line string) string {
	fields := strings.Fields(line)
	var kept []string
	for _, f := range fields {
		if strings.HasPrefix(f, "--") {
			break
		}
		kept = append(kept, f)
	}
	return strings.Join(kept, " ")
}

func isUnresolvableRequirement(req string) bool {
	if strings.Contains(req, " @ ") {
		return false
	}
	if strings.Contains(req, "://") || strings.HasPrefix(req, ".") || strings.HasPrefix(req, "/") || strings.HasPrefix(req, "~") {
		return true
	}
	lower := strings.ToLower(req)
	for _, ext := range []string{".whl", ".tar.gz", ".tgz", ".zip"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func extractEggName(target string) string {
	_, frag, ok := strings.Cut(target, "#")
	if !ok {
		return ""
	}
	for _, part := range strings.Split(frag, "&") {
		if val, ok := strings.CutPrefix(part, "egg="); ok {
			return extractPackageName(val)
		}
	}
	return ""
}

// isRequirementsInstalled asks pip whether a requirements file is satisfied,
// without an index: a dry run then has nothing to install.
func (p *PipPlugin) isRequirementsInstalled(ctx context.Context, reqFile string) (bool, error) {
	if err := checkRequirementsFilesExist([]string{reqFile}); err != nil {
		return false, err
	}
	return isSatisfied(ctx, "requirements file "+reqFile, "-r", reqFile)
}

// errOldPip means that pip cannot say what an install would do.
var errOldPip = errors.New("needs pip 22.2 or newer")

// isSatisfied asks pip whether installing target would change nothing.
func isSatisfied(ctx context.Context, what string, target ...string) (bool, error) {
	cmd := sdk.NewCommandContext(ctx, "pip", append([]string{"install", "--dry-run", "--quiet", "--no-index", "--report", "-"}, target...)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		switch {
		case strings.Contains(msg, "No matching distribution found"):
			return false, nil
		case strings.Contains(msg, "no such option: --dry-run"):
			return false, fmt.Errorf("checking %s %w", what, errOldPip)
		}
		return false, fmt.Errorf("failed to check %s: %w: %s", what, err, msg)
	}

	var report struct {
		Install *[]json.RawMessage `json:"install"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || report.Install == nil {
		return false, fmt.Errorf("failed to check %s: pip printed no install report", what)
	}
	return len(*report.Install) == 0, nil
}

// handleFreeze generates a requirements.txt file from installed packages.
func (p *PipPlugin) handleFreeze(ctx context.Context, cc *sdk.CommandContext, items []PipItem, settings PipSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if len(items) > 1 || len(items) == 1 && len(items[0].Packages) > 1 {
		return nil, fmt.Errorf("freeze takes at most one file")
	}
	// The setting can come from the plugins block in config.yaml.
	if len(items) == 1 && settings.File != "" {
		return nil, fmt.Errorf("freeze got a file as an argument and another from --file or your config; give only one")
	}
	filePath := "requirements.txt"
	if settings.File != "" {
		filePath = settings.File
	} else if len(items) > 0 {
		if items[0].File != "" {
			filePath = items[0].File
		} else if pkgs := items[0].effectivePackages(); len(pkgs) > 0 {
			filePath = pkgs[0]
		}
	}

	if err := p.validateFilePath(filePath); err != nil {
		return nil, fmt.Errorf("invalid file path: %w", err)
	}

	if cc != nil && cc.Options.DryRun {
		return cc.ItemResults(filePath, sdk.Result{Status: sdk.StatusPlanned}), nil
	}

	if err := p.checkAvailable(ctx); err != nil {
		return nil, err
	}

	p.logger.Printf("Generating %s...\n", filePath)
	output, err := sdk.ExecCommandOutputWithContext(ctx, "pip", "freeze")
	if err != nil {
		return nil, fmt.Errorf("failed to generate requirements: %w", err)
	}

	file, err := os.Create(filepath.Clean(filePath))
	if err != nil {
		return nil, fmt.Errorf("failed to create requirements file: %w", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			p.logger.Warning("Failed to close file: %v", err)
		}
	}()

	if _, err := file.WriteString(output); err != nil {
		return nil, fmt.Errorf("failed to write requirements: %w", err)
	}

	p.logger.Success("Requirements saved to %s", filePath)
	return cc.ItemResults(filePath, sdk.Result{Status: sdk.StatusInstalled}), nil
}
