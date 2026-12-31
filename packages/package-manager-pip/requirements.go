package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
