package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
)

func validateBeforeMutation(ctx context.Context, settings config.CrossPlatformSettings) error {
	return config.RequireValidConfig(ctx, settings)
}

// validateBeforeInit is validateBeforeMutation for init. With force, a broken
// tree passes when replacing its shipped files repairs it.
func validateBeforeInit(ctx context.Context, settings config.CrossPlatformSettings, force bool) error {
	err := validateBeforeMutation(ctx, settings)
	if err == nil || !force {
		return err
	}
	_, err = config.LoadSettingsForOverwrite(ctx, settings.HomeDir)
	return err
}

// validateImportCandidate prepares an isolated precedence stream; no destination
// directory, backup, undo log or version is written until this check succeeds.
func validateImportCandidate(ctx context.Context, settings config.CrossPlatformSettings, data map[string]interface{}, overwriteShipped bool) error {
	if err := validateImportData(data); err != nil {
		return err
	}
	root, err := os.MkdirTemp("", "devex-validate-import-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	if machine := settings.Machine(); machine.Err != nil {
		return machine.Err
	}
	configurations, ok := data["configurations"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("configurations must be a map")
	}
	var dirs []string
	stagedUser := ""
	for i, tier := range config.ConfigTiers(settings) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if tier.Key == config.TierMachine {
			// The user tier holds it.
			continue
		}
		dst := filepath.Join(root, tier.Key)
		if err := config.StageConfigTier(ctx, tier.Dir, dst, overwriteShipped && i == 0); err != nil {
			return err
		}
		entries := map[string]interface{}{}
		if value, ok := configurations[tier.Key]; ok {
			if entries, ok = value.(map[string]interface{}); !ok {
				return fmt.Errorf("%s configurations must be a map", tier.Key)
			}
		}
		if tier.Key == config.TierUser {
			stagedUser = dst
			if err := stageMachineFolders(ctx, settings, dst, entries); err != nil {
				return err
			}
		}
		if err := clearImportedSections(dst, entries); err != nil {
			return err
		}
		for key, value := range entries {
			if err := writeImportedConfiguration(dst, key, value); err != nil {
				return err
			}
		}
		dirs = append(dirs, dst)
	}
	machine := config.MachineIn(stagedUser)
	if machine.Err != nil {
		return machine.Err
	}
	own := slices.Clone(dirs)
	if machine.Dir != "" {
		own = append(own, machine.Dir)
	}
	candidate, err := validateCandidateDirs(ctx, settings, own)
	if err != nil {
		return err
	}
	// Only for this machine: another one has its own config.yaml and platform.
	if err := agentapi.CheckConfiguredSelection(ctx, candidate); err != nil {
		return err
	}
	// The import has files for these machines, so they must work there.
	for _, folder := range machine.Others {
		other := append(slices.Clone(dirs), filepath.Join(stagedUser, config.MachinesDirectory, folder))
		if _, err := validateCandidateDirs(ctx, settings, other); err != nil {
			return fmt.Errorf("machine %s: %w", folder, err)
		}
	}
	return nil
}

// stageMachineFolders copies the folder for this machine, and those the import
// has files for, into the staged user tier. Other folders don't matter here.
func stageMachineFolders(ctx context.Context, settings config.CrossPlatformSettings, dst string, entries map[string]interface{}) error {
	userDir := settings.GetUserConfigDir()
	folders := map[string]bool{}
	if machine := settings.Machine(); machine.Found {
		folders[filepath.Base(machine.Dir)] = true
	}
	for key := range entries {
		if folder, _, ok := config.SplitMachinePath(key); ok {
			folders[folder] = true
		}
	}
	for folder := range folders {
		relative := filepath.Join(config.MachinesDirectory, folder)
		if err := config.StageConfigTier(ctx, filepath.Join(userDir, relative), filepath.Join(dst, relative), false); err != nil {
			return err
		}
	}
	return nil
}

func validateCandidateDirs(ctx context.Context, settings config.CrossPlatformSettings, dirs []string) (config.CrossPlatformSettings, error) {
	candidate, err := config.LoadConfigDirs(ctx, settings.HomeDir, dirs, config.FileApplicationLoader{})
	if err != nil {
		return candidate, err
	}
	result, err := config.ValidateConfigDirs(ctx, candidate, dirs, false)
	if err != nil {
		return candidate, err
	}
	if !result.Valid {
		return candidate, fmt.Errorf("invalid imported configuration: %v", result.Diagnostics)
	}
	return candidate, nil
}
