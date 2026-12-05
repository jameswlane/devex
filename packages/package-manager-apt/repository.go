package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// APTSource represents an APT repository source configuration.
type APTSource struct {
	ID             string `json:"id,omitempty"`
	KeyURL         string `json:"key_url"`
	KeyPath        string `json:"key_path"`
	SourceLine     string `json:"source_line"`
	SourceFile     string `json:"source_file"`
	RequireDearmor bool   `json:"require_dearmor"`
}

func extractAPTSources(items []APTItem, settings APTSettings) ([]APTSource, error) {
	var sources []APTSource
	for _, item := range items {
		src := APTSource{
			ID:             item.itemID(),
			KeyURL:         firstNonEmpty(item.KeyURL, settings.KeyURL),
			KeyPath:        firstNonEmpty(item.KeyPath, settings.KeyPath),
			SourceLine:     firstNonEmpty(item.SourceLine, settings.SourceLine),
			SourceFile:     firstNonEmpty(item.SourceFile, settings.SourceFile),
			RequireDearmor: item.RequireDearmor || settings.RequireDearmor,
		}
		if src.KeyURL == "" || src.KeyPath == "" || src.SourceLine == "" || src.SourceFile == "" {
			return nil, fmt.Errorf("add-repository requires: key_url, key_path, source_line, source_file")
		}
		if src.ID == "" {
			src.ID = src.SourceFile
		}
		sources = append(sources, src)
	}
	if len(sources) == 0 {
		if settings.KeyURL == "" || settings.KeyPath == "" || settings.SourceLine == "" || settings.SourceFile == "" {
			return nil, fmt.Errorf("add-repository requires: key_url, key_path, source_line, source_file")
		}
		sources = append(sources, APTSource{
			ID:             settings.SourceFile,
			KeyURL:         settings.KeyURL,
			KeyPath:        settings.KeyPath,
			SourceLine:     settings.SourceLine,
			SourceFile:     settings.SourceFile,
			RequireDearmor: settings.RequireDearmor,
		})
	}
	return sources, nil
}

func extractRemoveSources(items []APTItem, settings APTSettings) ([]APTSource, error) {
	var sources []APTSource
	for _, item := range items {
		src := APTSource{
			ID:         item.itemID(),
			SourceFile: firstNonEmpty(item.SourceFile, settings.SourceFile),
			KeyPath:    firstNonEmpty(item.KeyPath, settings.KeyPath),
		}
		if src.SourceFile == "" || src.KeyPath == "" {
			return nil, fmt.Errorf("remove-repository requires: source_file, key_path")
		}
		if src.ID == "" {
			src.ID = src.SourceFile
		}
		sources = append(sources, src)
	}
	if len(sources) == 0 {
		if settings.SourceFile == "" || settings.KeyPath == "" {
			return nil, fmt.Errorf("remove-repository requires: source_file, key_path")
		}
		sources = append(sources, APTSource{
			ID:         settings.SourceFile,
			SourceFile: settings.SourceFile,
			KeyPath:    settings.KeyPath,
		})
	}
	return sources, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// handleAddRepository adds one or more APT repositories with GPG key management.
func (a *APTInstaller) handleAddRepository(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sources, err := extractAPTSources(items, settings)
	if err != nil {
		return nil, err
	}

	// Validate all repository strings before any network or disk mutations.
	for _, source := range sources {
		if err := a.validateAptRepo(source.SourceLine); err != nil {
			return nil, fmt.Errorf("repository validation failed: %w", err)
		}
	}

	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(sources))
		for _, source := range sources {
			results = append(results, sdk.Result{
				Item:   source.ID,
				Status: sdk.StatusPlanned,
				Changes: []sdk.Change{
					{Kind: "file", Action: "create", Name: source.KeyPath},
					{Kind: "file", Action: "create", Name: source.SourceFile},
				},
			})
		}
		return results, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(sources))
	for _, source := range sources {
		a.getLogger().Printf("Adding APT repository...\n")
		if err := a.downloadAndInstallGPGKey(ctx, source); err != nil {
			return results, fmt.Errorf("failed to install GPG key: %w", err)
		}
		if err := a.addRepositorySource(ctx, source); err != nil {
			return results, fmt.Errorf("failed to add repository source: %w", err)
		}
		if _, err := a.handleUpdate(ctx, cc, nil, settings); err != nil {
			a.getLogger().Warning("Failed to update package lists after adding repository: %v", err)
		}
		if err := a.validateRepositorySource(ctx, source); err != nil {
			a.getLogger().Warning("Repository validation failed: %v", err)
			return results, fmt.Errorf("repository added but validation failed: %w", err)
		}
		a.getLogger().Success("Successfully added repository: %s", source.SourceLine)
		results = append(results, sdk.Result{
			Item:   source.ID,
			Status: sdk.StatusInstalled,
			Changes: []sdk.Change{
				{Kind: "file", Action: "created", Name: source.KeyPath},
				{Kind: "file", Action: "created", Name: source.SourceFile},
			},
		})
	}
	return results, nil
}

// addRepositorySource adds the repository source line to the system.
func (a *APTInstaller) addRepositorySource(ctx context.Context, source APTSource) error {
	a.getLogger().Printf("Adding repository source to %s\n", source.SourceFile)

	if err := a.validateFilePath(source.SourceFile); err != nil {
		return fmt.Errorf("invalid destination file path: %w", err)
	}

	if _, err := os.Stat(source.SourceFile); err == nil {
		a.getLogger().Printf("Source file already exists at %s, checking content\n", source.SourceFile)

		content, err := os.ReadFile(source.SourceFile)
		if err != nil {
			return fmt.Errorf("failed to read existing source file: %w", err)
		}

		if strings.Contains(string(content), source.SourceLine) {
			a.getLogger().Printf("Repository already configured in %s, skipping\n", source.SourceFile)
			return nil
		}
	}

	tempFile, err := os.CreateTemp("", "apt_source_*.list")
	if err != nil {
		return fmt.Errorf("failed to create temporary source file: %w", err)
	}
	tempPath := tempFile.Name()
	defer func() {
		if err := os.Remove(tempPath); err != nil && !os.IsNotExist(err) {
			a.getLogger().Warning("Failed to remove temporary file: %v", err)
		}
	}()

	_, writeErr := tempFile.WriteString(source.SourceLine + "\n")
	closeErr := tempFile.Close()
	if writeErr != nil {
		if closeErr != nil {
			a.getLogger().Warning("Failed to close temporary source file after write error: %v", closeErr)
		}
		return fmt.Errorf("failed to write temporary source file: %w", writeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("failed to close temporary source file: %w", closeErr)
	}

	if err := sdk.ExecCommandWithContext(ctx, NeedsElevation(source.SourceFile), "install", "-D", "-m", "0644", tempPath, source.SourceFile); err != nil {
		return fmt.Errorf("failed to install repository source from '%s' to '%s': %w", tempPath, source.SourceFile, err)
	}

	a.getLogger().Success("Repository source added to %s", source.SourceFile)
	return nil
}

// validateRepositorySource validates that the repository and key are properly configured.
func (a *APTInstaller) validateRepositorySource(ctx context.Context, source APTSource) error {
	a.getLogger().Printf("Validating repository configuration\n")

	if _, err := os.Stat(source.KeyPath); err != nil {
		return fmt.Errorf("GPG key file not found: %s", source.KeyPath)
	}

	if _, err := os.Stat(source.SourceFile); err != nil {
		return fmt.Errorf("source file not found: %s", source.SourceFile)
	}

	if err := a.validateGPGKeyFormat(source.KeyPath, source.RequireDearmor); err != nil {
		return fmt.Errorf("GPG key validation failed: %w", err)
	}

	a.getLogger().Debug("Testing APT configuration validity")
	if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "update", "--no-list-cleanup", "-o", "Dir::Etc::sourcelist=/dev/null", "-o", fmt.Sprintf("Dir::Etc::sourceparts=%s", filepath.Dir(source.SourceFile))); err != nil {
		return fmt.Errorf("repository configuration test failed: %w", err)
	}

	a.getLogger().Success("Repository validation completed successfully")
	return nil
}

// handleRemoveRepository removes repositories and their associated GPG keys.
func (a *APTInstaller) handleRemoveRepository(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sources, err := extractRemoveSources(items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(sources))
		for _, source := range sources {
			results = append(results, sdk.Result{
				Item:   source.ID,
				Status: sdk.StatusPlanned,
				Changes: []sdk.Change{
					{Kind: "file", Action: "remove", Name: source.SourceFile},
					{Kind: "file", Action: "remove", Name: source.KeyPath},
				},
			})
		}
		return results, nil
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(sources))
	for _, source := range sources {
		a.getLogger().Printf("Removing repository: %s\n", source.SourceFile)

		var errs []string
		var changes []sdk.Change

		if err := a.validateFilePath(source.SourceFile); err != nil {
			errMsg := fmt.Sprintf("Invalid source file path, skipping removal: %v", err)
			a.getLogger().ErrorMsg(errMsg)
			fmt.Fprintf(os.Stderr, "%s\n", errMsg)
			errs = append(errs, errMsg)
		} else {
			if err := sdk.ExecCommandWithContext(ctx, true, "rm", "-f", source.SourceFile); err != nil {
				a.getLogger().Warning("Failed to remove source file: %v", err)
				errs = append(errs, fmt.Sprintf("Failed to remove source file: %v", err))
			} else {
				a.getLogger().Success("Removed source file: %s", source.SourceFile)
				changes = append(changes, sdk.Change{Kind: "file", Action: "removed", Name: source.SourceFile})
			}
		}

		if err := a.validateFilePath(source.KeyPath); err != nil {
			errMsg := fmt.Sprintf("Invalid key file path, skipping removal: %v", err)
			a.getLogger().ErrorMsg(errMsg)
			fmt.Fprintf(os.Stderr, "%s\n", errMsg)
			errs = append(errs, errMsg)
		} else {
			if err := sdk.ExecCommandWithContext(ctx, true, "rm", "-f", source.KeyPath); err != nil {
				a.getLogger().Warning("Failed to remove key file: %v", err)
				errs = append(errs, fmt.Sprintf("Failed to remove key file: %v", err))
			} else {
				a.getLogger().Success("Removed key file: %s", source.KeyPath)
				changes = append(changes, sdk.Change{Kind: "file", Action: "removed", Name: source.KeyPath})
			}
		}

		if _, err := a.handleUpdate(ctx, cc, nil, settings); err != nil {
			a.getLogger().Warning("Failed to update package lists after removing repository: %v", err)
		}

		if len(errs) > 0 {
			a.getLogger().Warning("Repository removal completed with validation warnings: %s", strings.Join(errs, "; "))
		}

		a.getLogger().Success("Repository removal completed")
		results = append(results, sdk.Result{
			Item:    source.ID,
			Status:  sdk.StatusRemoved,
			Changes: changes,
		})
	}
	return results, nil
}

// handleValidateRepository validates existing repository configurations.
func (a *APTInstaller) handleValidateRepository(ctx context.Context, _ *sdk.CommandContext, _ []APTItem, _ APTSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := a.checkAvailable(); err != nil {
		return nil, err
	}

	a.getLogger().Printf("Validating repository configurations\n")

	if err := sdk.ExecCommandWithContext(ctx, false, "apt-get", "check"); err != nil {
		return nil, fmt.Errorf("APT configuration validation failed: %w", err)
	}

	output, err := sdk.ExecCommandOutputWithContext(ctx, "apt-get", "update")
	if err != nil {
		a.getLogger().Warning("Some repositories may have issues: %v", err)
		if strings.Contains(output, "NO_PUBKEY") {
			return nil, fmt.Errorf("missing GPG keys detected - some repositories cannot be validated")
		}
		if strings.Contains(output, "404") {
			return nil, fmt.Errorf("repository not found errors detected")
		}
		return nil, fmt.Errorf("repository validation failed: %w", err)
	}

	a.getLogger().Printf("Configured repositories:\n")
	if err := sdk.ExecCommandWithContext(ctx, false, "apt-cache", "policy"); err != nil {
		a.getLogger().Warning("Failed to list repository policies: %v", err)
	}

	a.getLogger().Success("All repositories validated successfully")
	return []sdk.Result{{Item: "apt", Status: sdk.StatusInstalled}}, nil
}
