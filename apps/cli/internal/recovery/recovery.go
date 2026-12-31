package recovery

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/cache"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

// RecoveryManager manages error recovery operations
type RecoveryManager struct {
	backupManager *backup.BackupManager
	undoManager   *undo.UndoManager
	baseDir       string
	logsDir       string
	// dirs is empty when baseDir is not DevEx's own configuration directory.
	dirs devexpaths.Dirs
}

// RecoveryOption represents a recovery option
type RecoveryOption struct {
	ID          string                 `json:"id"`
	Type        RecoveryType           `json:"type"`
	Title       string                 `json:"title"`
	Description string                 `json:"description"`
	Priority    RecoveryPriority       `json:"priority"`
	Automated   bool                   `json:"automated"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	Steps       []RecoveryStep         `json:"steps"`
	Risks       []string               `json:"risks,omitempty"`
}

// RecoveryStep represents a step in the recovery process
type RecoveryStep struct {
	ID          string                 `json:"id"`
	Title       string                 `json:"title"`
	Description string                 `json:"description"`
	Command     string                 `json:"command,omitempty"`
	Args        []string               `json:"args,omitempty"`
	Validation  string                 `json:"validation,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
}

// RecoveryType represents the type of recovery
type RecoveryType string

const (
	RecoveryTypeBackupRestore RecoveryType = "backup-restore"
	RecoveryTypeUndo          RecoveryType = "undo"
	RecoveryTypeConfigReset   RecoveryType = "config-reset"
	RecoveryTypeManual        RecoveryType = "manual"
	RecoveryTypeCacheCleanup  RecoveryType = "cache-cleanup"
	RecoveryTypeReinstall     RecoveryType = "reinstall"
)

// RecoveryPriority represents the priority of a recovery option
type RecoveryPriority string

const (
	PriorityCritical    RecoveryPriority = "critical"
	PriorityRecommended RecoveryPriority = "recommended"
	PriorityOptional    RecoveryPriority = "optional"
	PriorityLastResort  RecoveryPriority = "last-resort"
)

// RecoveryContext provides context about the error that occurred
type RecoveryContext struct {
	Operation   string                 `json:"operation"`
	Error       string                 `json:"error"`
	Timestamp   time.Time              `json:"timestamp"`
	Command     string                 `json:"command"`
	Args        []string               `json:"args"`
	WorkingDir  string                 `json:"working_dir"`
	Environment map[string]string      `json:"environment,omitempty"`
	SystemInfo  map[string]interface{} `json:"system_info,omitempty"`
	ConfigState map[string]interface{} `json:"config_state,omitempty"`
	// RunID and Target are set for a failure read from the run history.
	RunID  string `json:"run_id,omitempty"`
	Target string `json:"target,omitempty"`
}

// RecoveryResult represents the result of a recovery operation
type RecoveryResult struct {
	Success    bool                   `json:"success"`
	OptionUsed *RecoveryOption        `json:"option_used,omitempty"`
	StepsRun   []RecoveryStep         `json:"steps_run"`
	Error      string                 `json:"error,omitempty"`
	Duration   time.Duration          `json:"duration"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
}

// Strategy describes a recovery option AnalyzeError can suggest and when it does.
type Strategy struct {
	ID          string
	Title       string
	Automated   bool
	OfferedWhen string
}

// Strategies lists every option AnalyzeError can suggest. A spec keeps the two
// in step.
func Strategies() []Strategy {
	return []Strategy{
		{ID: "restore-recent-backup", Title: "Restore from Recent Backup", Automated: true, OfferedWhen: "a backup from before the failure differs from the current configuration"},
		{ID: "undo-recent-operation", Title: "Undo Recent Operation", Automated: true, OfferedWhen: "an undoable operation ran in the hour before the failure"},
		{ID: "fix-permissions", Title: "Fix File Permissions", OfferedWhen: "the error mentions a permission or denied access"},
		{ID: "update-package-cache", Title: "Update Package Manager Cache", OfferedWhen: "an install error mentions a package or repository"},
		{ID: "retry-with-fallback", Title: "Retry with Alternative Installer", OfferedWhen: "an install error mentions the network, a download or a timeout"},
		{ID: "cleanup-cache", Title: "Clean Up DevEx Cache", Automated: true, OfferedWhen: "the error mentions the cache, disk space or storage"},
		{ID: "choose-backup", Title: "Choose from Available Backups", OfferedWhen: "a config or backup operation failed and several backups exist"},
		{ID: "reset-config-defaults", Title: "Reset to Default Configuration", Automated: true, OfferedWhen: "the error mentions validation, parsing or invalid YAML"},
		{ID: "reinstall-application", Title: "Reinstall the Application", OfferedWhen: "an install error mentions a dependency or conflict"},
		{ID: "manual-recovery", Title: "Manual Recovery Steps", OfferedWhen: "always"},
	}
}

// NewRecoveryManager creates a new recovery manager
func NewRecoveryManager(baseDir string) *RecoveryManager {
	logsDir := filepath.Join(baseDir, "logs")
	dirs, err := devexpaths.Resolve()
	if err == nil && baseDir == dirs.Config {
		logsDir = dirs.Logs()
	} else {
		dirs = devexpaths.Dirs{}
	}
	return &RecoveryManager{
		backupManager: backup.NewBackupManager(baseDir),
		undoManager:   undo.NewUndoManager(baseDir),
		baseDir:       baseDir,
		logsDir:       logsDir,
		dirs:          dirs,
	}
}

// AnalyzeError analyzes an error and suggests recovery options
func (rm *RecoveryManager) AnalyzeError(ctx RecoveryContext) ([]RecoveryOption, error) {
	var options []RecoveryOption

	// Analyze error type and context to suggest appropriate recovery options
	errorLower := strings.ToLower(ctx.Error)
	operation := strings.ToLower(ctx.Operation)

	// Backup restore options (highest priority for most failures)
	if backupOptions := rm.generateBackupRecoveryOptions(ctx, errorLower, operation); len(backupOptions) > 0 {
		options = append(options, backupOptions...)
	}

	// Undo/rollback options
	if undoOptions := rm.generateUndoRecoveryOptions(ctx, errorLower, operation); len(undoOptions) > 0 {
		options = append(options, undoOptions...)
	}

	// Configuration-specific recovery options
	if configOptions := rm.generateConfigRecoveryOptions(ctx, errorLower, operation); len(configOptions) > 0 {
		options = append(options, configOptions...)
	}

	// Installation-specific recovery options
	if installOptions := rm.generateInstallationRecoveryOptions(ctx, errorLower, operation); len(installOptions) > 0 {
		options = append(options, installOptions...)
	}

	// Cache cleanup options
	if cacheOptions := rm.generateCacheRecoveryOptions(ctx, errorLower, operation); len(cacheOptions) > 0 {
		options = append(options, cacheOptions...)
	}

	// Manual recovery options (last resort)
	if manualOptions := rm.generateManualRecoveryOptions(ctx, errorLower, operation); len(manualOptions) > 0 {
		options = append(options, manualOptions...)
	}

	// Sort by priority
	rm.sortRecoveryOptions(options)

	return options, nil
}

// ExecuteRecovery executes a recovery option
func (rm *RecoveryManager) ExecuteRecovery(option RecoveryOption, ctx RecoveryContext) (*RecoveryResult, error) {
	startTime := time.Now()
	result := &RecoveryResult{
		OptionUsed: &option,
		StepsRun:   []RecoveryStep{},
		Metadata:   make(map[string]interface{}),
	}

	// Execute recovery steps
	for _, step := range option.Steps {
		if err := rm.executeRecoveryStep(step, ctx, result); err != nil {
			result.Success = false
			result.Error = fmt.Sprintf("failed at step '%s': %s", step.Title, err.Error())
			result.Duration = time.Since(startTime)
			return result, err
		}
		result.StepsRun = append(result.StepsRun, step)
	}

	result.Success = true
	result.Duration = time.Since(startTime)
	return result, nil
}

// executeRecoveryStep executes a single recovery step
func (rm *RecoveryManager) executeRecoveryStep(step RecoveryStep, ctx RecoveryContext, result *RecoveryResult) error {
	switch step.ID {
	case "backup-restore":
		return rm.executeBackupRestore(step, ctx, result)
	case "undo-last-operation":
		return rm.executeUndoOperation(step, ctx, result)
	case "config-reset":
		return rm.executeConfigReset(step, ctx, result)
	case "cache-cleanup":
		return rm.executeCacheCleanup(step, ctx, result)
	case "manual-intervention":
		// Manual steps require user action - just log and continue
		result.Metadata["manual_step"] = step.Description
		return nil
	default:
		return fmt.Errorf("unknown recovery step: %s", step.ID)
	}
}

// generateBackupRecoveryOptions generates backup-based recovery options
func (rm *RecoveryManager) generateBackupRecoveryOptions(ctx RecoveryContext, errorLower, operation string) []RecoveryOption {
	var options []RecoveryOption

	backups, err := rm.backupManager.ListBackups("", 0)
	if err != nil || len(backups) == 0 {
		return options
	}

	// Find the most recent backup before the error that would change something.
	// If the configuration can't be read, every readable backup would.
	current, _ := rm.backupManager.Checksums(backup.EveryPart())
	var suitableBackup *backup.BackupMetadata
	for _, b := range backups {
		if b.Timestamp.Before(ctx.Timestamp) && !slices.Contains(replacedStates, b.Type) && rm.differs(b.ID, current) {
			suitableBackup = b
			break
		}
	}

	if suitableBackup != nil {
		option := RecoveryOption{
			ID:          "restore-recent-backup",
			Type:        RecoveryTypeBackupRestore,
			Title:       "Restore from Recent Backup",
			Description: fmt.Sprintf("Restore configuration from backup created %s (%s)", formatTimeAgo(suitableBackup.Timestamp), suitableBackup.Description),
			Priority:    PriorityRecommended,
			Automated:   true,
			Steps: []RecoveryStep{
				{
					ID:          "backup-restore",
					Title:       "Restore Backup",
					Description: fmt.Sprintf("Restoring backup %s", suitableBackup.ID),
					Metadata:    map[string]interface{}{"backup_id": suitableBackup.ID},
				},
			},
			Risks: []string{"May lose recent changes made after backup was created"},
		}
		options = append(options, option)
	}

	// If operation was config-related, offer more backup options
	if strings.Contains(operation, "config") || strings.Contains(operation, "backup") {
		if len(backups) > 1 {
			option := RecoveryOption{
				ID:          "choose-backup",
				Type:        RecoveryTypeBackupRestore,
				Title:       "Choose from Available Backups",
				Description: fmt.Sprintf("Select from %d available backups", len(backups)),
				Priority:    PriorityOptional,
				Automated:   false,
				Steps: []RecoveryStep{
					{
						ID:          "manual-intervention",
						Title:       "Manual Backup Selection",
						Description: "Use 'devex config backup list' and 'devex config backup restore <id>' to manually select and restore a backup",
					},
				},
			}
			options = append(options, option)
		}
	}

	return options
}

// replacedStates are the types of the backups that a restore, an undo and a
// reset make first. They hold what the user just got away from, so restoring
// one would bring the failure back.
var replacedStates = []string{"pre-restore", "pre-undo", "emergency"}

// differs reports whether restoring a backup would change the configuration. A
// backup that can't be read can't be restored either.
func (rm *RecoveryManager) differs(id string, current map[backup.File]string) bool {
	stored, err := rm.backupManager.BackupChecksums(id)
	if err != nil {
		return false
	}
	for file, sum := range stored {
		if current[file] != sum {
			return true
		}
	}
	return false
}

// generateUndoRecoveryOptions generates undo-based recovery options
func (rm *RecoveryManager) generateUndoRecoveryOptions(ctx RecoveryContext, errorLower, operation string) []RecoveryOption {
	var options []RecoveryOption

	// Check if undo is available
	operations, err := rm.undoManager.GetUndoableOperations(10)
	if err != nil || len(operations) == 0 {
		return options
	}

	// Find recent operations that could be undone
	var recentOp *undo.UndoOperation
	for _, entry := range operations {
		if entry.Timestamp.Before(ctx.Timestamp) && entry.Timestamp.After(ctx.Timestamp.Add(-1*time.Hour)) {
			recentOp = entry
			break
		}
	}

	if recentOp != nil {
		description := fmt.Sprintf("Undo %s operation from %s", recentOp.Operation, formatTimeAgo(recentOp.Timestamp))
		if recentOp.Description != "" {
			description = fmt.Sprintf("%s (%s)", description, recentOp.Description)
		}
		risks := make([]string, 0, 1+len(recentOp.UndoRisks))
		risks = append(risks, "Will reverse the effects of the recent operation")
		risks = append(risks, recentOp.UndoRisks...)

		option := RecoveryOption{
			ID:          "undo-recent-operation",
			Type:        RecoveryTypeUndo,
			Title:       "Undo Recent Operation",
			Description: description,
			Priority:    PriorityRecommended,
			Automated:   true,
			Steps: []RecoveryStep{
				{
					ID:          "undo-last-operation",
					Title:       "Undo Operation",
					Description: fmt.Sprintf("Undoing %s", recentOp.Operation),
					Metadata:    map[string]interface{}{"undo_id": recentOp.ID},
				},
			},
			Risks: risks,
		}
		options = append(options, option)
	}

	return options
}

// generateConfigRecoveryOptions generates configuration-specific recovery options
func (rm *RecoveryManager) generateConfigRecoveryOptions(ctx RecoveryContext, errorLower, operation string) []RecoveryOption {
	var options []RecoveryOption

	// Configuration validation errors
	if strings.Contains(errorLower, "validation") || strings.Contains(errorLower, "invalid yaml") || strings.Contains(errorLower, "parse") {
		option := RecoveryOption{
			ID:          "reset-config-defaults",
			Type:        RecoveryTypeConfigReset,
			Title:       "Reset to Default Configuration",
			Description: "Reset corrupted configuration files to default values",
			Priority:    PriorityOptional,
			Automated:   true,
			Steps: []RecoveryStep{
				{
					ID:          "config-reset",
					Title:       "Reset Configuration",
					Description: "Resetting configuration files to defaults",
				},
			},
			Risks: []string{"Will lose all custom configuration", "Applications may need to be reconfigured"},
		}
		options = append(options, option)
	}

	// Permission errors
	if strings.Contains(errorLower, "permission") || strings.Contains(errorLower, "access denied") {
		option := RecoveryOption{
			ID:          "fix-permissions",
			Type:        RecoveryTypeManual,
			Title:       "Fix File Permissions",
			Description: "Fix file and directory permissions for DevEx configuration",
			Priority:    PriorityRecommended,
			Automated:   false,
			Steps: []RecoveryStep{
				{
					ID:          "manual-intervention",
					Title:       "Fix Permissions",
					Description: fmt.Sprintf("Make sure your user owns %[1]s and can write to it. On Linux and macOS, run: sudo chown -R \"$USER\" '%[1]s' && chmod -R u+rwX '%[1]s'", rm.baseDir),
				},
			},
		}
		options = append(options, option)
	}

	return options
}

// generateInstallationRecoveryOptions generates installation-specific recovery options
func (rm *RecoveryManager) generateInstallationRecoveryOptions(ctx RecoveryContext, errorLower, operation string) []RecoveryOption {
	var options []RecoveryOption

	// Installation failures
	if strings.Contains(operation, "install") || strings.Contains(errorLower, "install") {
		// Package manager issues
		if strings.Contains(errorLower, "package") || strings.Contains(errorLower, "repository") {
			option := RecoveryOption{
				ID:          "update-package-cache",
				Type:        RecoveryTypeManual,
				Title:       "Update Package Manager Cache",
				Description: "Update package manager repositories and cache",
				Priority:    PriorityRecommended,
				Automated:   false,
				Steps: []RecoveryStep{
					{
						ID:          "manual-intervention",
						Title:       "Update Package Cache",
						Description: "Run system package manager update (e.g., 'sudo apt update', 'brew update', 'sudo dnf update')",
					},
				},
			}
			options = append(options, option)
		}

		// Dependency issues
		if strings.Contains(errorLower, "dependency") || strings.Contains(errorLower, "conflict") {
			option := RecoveryOption{
				ID:          "reinstall-application",
				Type:        RecoveryTypeReinstall,
				Title:       "Reinstall the Application",
				Description: "Remove the application and install it again to resolve conflicts",
				Priority:    PriorityOptional,
				Automated:   false,
				Steps: []RecoveryStep{
					{
						ID:          "manual-intervention",
						Title:       "Reinstall",
						Description: "Run 'devex uninstall <app>', then 'devex install <app>'",
					},
				},
			}
			options = append(options, option)
		}

		// Network/download issues
		if strings.Contains(errorLower, "network") || strings.Contains(errorLower, "download") || strings.Contains(errorLower, "timeout") {
			option := RecoveryOption{
				ID:          "retry-with-fallback",
				Type:        RecoveryTypeReinstall,
				Title:       "Retry with Alternative Installer",
				Description: "Try installation using a different package manager or installation method",
				Priority:    PriorityRecommended,
				Automated:   false,
				Steps: []RecoveryStep{
					{
						ID:          "manual-intervention",
						Title:       "Try Alternative Installer",
						Description: "Run 'devex install <app> --channel <channel>' with another channel the application offers (for example official, mise or brew)",
					},
				},
			}
			options = append(options, option)
		}
	}

	return options
}

// generateCacheRecoveryOptions generates cache cleanup recovery options
func (rm *RecoveryManager) generateCacheRecoveryOptions(ctx RecoveryContext, errorLower, operation string) []RecoveryOption {
	var options []RecoveryOption

	// Cache-related issues
	if strings.Contains(errorLower, "cache") || strings.Contains(errorLower, "disk space") || strings.Contains(errorLower, "storage") {
		option := RecoveryOption{
			ID:          "cleanup-cache",
			Type:        RecoveryTypeCacheCleanup,
			Title:       "Clean Up DevEx Cache",
			Description: "Remove old cache files and temporary data to free up space",
			Priority:    PriorityRecommended,
			Automated:   true,
			Steps: []RecoveryStep{
				{
					ID:          "cache-cleanup",
					Title:       "Cache Cleanup",
					Description: "Cleaning up cache files",
				},
			},
		}
		options = append(options, option)
	}

	return options
}

// generateManualRecoveryOptions generates manual recovery options as last resort
func (rm *RecoveryManager) generateManualRecoveryOptions(ctx RecoveryContext, errorLower, operation string) []RecoveryOption {
	// Generic manual recovery
	option := RecoveryOption{
		ID:          "manual-recovery",
		Type:        RecoveryTypeManual,
		Title:       "Manual Recovery Steps",
		Description: "Step-by-step manual recovery guidance",
		Priority:    PriorityLastResort,
		Automated:   false,
		Steps: []RecoveryStep{
			{
				ID:          "manual-intervention",
				Title:       "Check DevEx Status",
				Description: "Run 'devex status --all' to check system state",
			},
			{
				ID:          "manual-intervention",
				Title:       "Validate Configuration",
				Description: "Run 'devex config validate' to check for configuration issues",
			},
			{
				ID:          "manual-intervention",
				Title:       "Check Logs",
				Description: "Check DevEx logs in $DEVEX_STATE_DIR/logs/ for detailed error information",
			},
			{
				ID:          "manual-intervention",
				Title:       "Get Help",
				Description: "Use 'devex help' for contextual guidance or visit the troubleshooting guide",
			},
		},
	}

	return []RecoveryOption{option}
}

// sortRecoveryOptions sorts recovery options by priority
func (rm *RecoveryManager) sortRecoveryOptions(options []RecoveryOption) {
	priorityOrder := map[RecoveryPriority]int{
		PriorityCritical:    0,
		PriorityRecommended: 1,
		PriorityOptional:    2,
		PriorityLastResort:  3,
	}

	sort.Slice(options, func(i, j int) bool {
		return priorityOrder[options[i].Priority] < priorityOrder[options[j].Priority]
	})
}

// executeBackupRestore executes a backup restore operation
func (rm *RecoveryManager) executeBackupRestore(step RecoveryStep, ctx RecoveryContext, result *RecoveryResult) error {
	backupID, ok := step.Metadata["backup_id"].(string)
	if !ok {
		return fmt.Errorf("backup_id not specified in metadata")
	}

	release, err := rm.undoManager.LockConfiguration()
	if err != nil {
		return err
	}
	defer release()
	return rm.backupManager.RestoreBackup(backupID, "")
}

// executeUndoOperation executes an undo operation
func (rm *RecoveryManager) executeUndoOperation(step RecoveryStep, ctx RecoveryContext, result *RecoveryResult) error {
	undoID, ok := step.Metadata["undo_id"].(string)
	if !ok {
		return fmt.Errorf("undo_id not specified in metadata")
	}

	undoResult, err := rm.undoManager.UndoOperation(undoID, true)
	if undoResult != nil {
		if undoResult.Message != "" {
			result.Metadata["undo_message"] = undoResult.Message
		}
		if undoResult.NewBackupID != "" {
			result.Metadata["undo_backup_id"] = undoResult.NewBackupID
		}
		if len(undoResult.Warnings) > 0 {
			result.Metadata["undo_warnings"] = undoResult.Warnings
		}
	}
	return err
}

// executeConfigReset resets configuration to defaults
func (rm *RecoveryManager) executeConfigReset(step RecoveryStep, ctx RecoveryContext, result *RecoveryResult) error {
	configDir := filepath.Join(rm.baseDir, "config")

	// The lock can be in here too, and Windows can't back up a locked file.
	if err := cache.CheckRecursiveDelete(rm.dirs.Home, configDir); err != nil {
		return err
	}
	release, err := rm.undoManager.LockConfiguration()
	if err != nil {
		return err
	}
	defer release()

	// Create backup before reset
	backupOptions := backup.BackupOptions{
		Description: "Pre-reset backup for recovery",
		Type:        "emergency",
		Tags:        []string{"recovery", "reset"},
		Compress:    true,
	}

	if _, err := rm.backupManager.CreateBackup(backupOptions); err != nil {
		return fmt.Errorf("failed to create backup before reset: %w", err)
	}

	// Remove existing config files. Check again after the backup: with the data
	// directory in here, the backup would be deleted too.
	if err := cache.CheckRecursiveDelete(rm.dirs.Home, configDir); err != nil {
		return err
	}
	if err := os.RemoveAll(configDir); err != nil {
		return fmt.Errorf("failed to remove config directory: %w", err)
	}

	// Create new config directory
	if err := os.MkdirAll(configDir, 0750); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	if err := config.WriteDefaultConfig(configDir); err != nil {
		return fmt.Errorf("restore default configuration tree: %w", err)
	}
	// The command policy doesn't read a security.yaml in this directory, unless
	// config and data are one folder and it also holds the shipped defaults.
	if !sameDir(configDir, rm.dirs.Defaults()) {
		if err := os.Remove(filepath.Join(configDir, "security.yaml")); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("restore default configuration tree: %w", err)
		}
	}
	files, err := config.ConfigurationFiles(configDir)
	if err != nil {
		return err
	}
	result.Metadata["reset_files"] = len(files)

	return nil
}

// executeCacheCleanup clears the cache the way `devex cache clear` does. The
// cache, state and data directories can be one folder (the Windows default), so
// it must never empty the cache directory itself.
func (rm *RecoveryManager) executeCacheCleanup(step RecoveryStep, ctx RecoveryContext, result *RecoveryResult) error {
	if rm.dirs.Home == "" {
		return fmt.Errorf("could not find the DevEx cache for %s", rm.baseDir)
	}
	cacheManager, err := cache.NewCacheManager(config.CrossPlatformSettings{HomeDir: rm.dirs.Home})
	if err != nil {
		return fmt.Errorf("failed to initialize cache manager: %w", err)
	}

	sizeBefore := dirSize(rm.dirs.Cache)
	if err := cacheManager.ClearCache(); err != nil {
		return fmt.Errorf("failed to clear cache: %w", err)
	}

	result.Metadata["cache_cleaned"] = max(0, sizeBefore-dirSize(rm.dirs.Cache))
	return nil
}

// sameDir compares directories, not names, which can differ in case or by a link.
func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// dirSize adds up the files below dir, leaving out what it can't read and the
// cache index, which clearing the cache writes again.
func dirSize(dir string) int64 {
	index := filepath.Join(dir, "index.json")
	var size int64
	_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path == index {
			return nil //nolint:nilerr // dirSize leaves out what it can't read
		}
		if info, err := entry.Info(); err == nil {
			size += info.Size()
		}
		return nil
	})
	return size
}

// formatTimeAgo formats a time duration in human-readable format
func formatTimeAgo(t time.Time) string {
	duration := time.Since(t)

	switch {
	case duration < time.Minute:
		return "just now"
	case duration < time.Hour:
		minutes := int(duration.Minutes())
		if minutes == 1 {
			return "1 minute ago"
		}
		return fmt.Sprintf("%d minutes ago", minutes)
	case duration < 24*time.Hour:
		hours := int(duration.Hours())
		if hours == 1 {
			return "1 hour ago"
		}
		return fmt.Sprintf("%d hours ago", hours)
	default:
		days := int(duration.Hours() / 24)
		if days == 1 {
			return "1 day ago"
		}
		return fmt.Sprintf("%d days ago", days)
	}
}

// SaveRecoveryLog saves a recovery session log
func (rm *RecoveryManager) SaveRecoveryLog(ctx RecoveryContext, options []RecoveryOption, result *RecoveryResult) error {
	logDir := filepath.Join(rm.logsDir, "recovery")
	if err := os.MkdirAll(logDir, 0750); err != nil {
		return fmt.Errorf("failed to create recovery log directory: %w", err)
	}

	timestamp := time.Now().Format("20060102-150405")
	logFile := filepath.Join(logDir, fmt.Sprintf("recovery-%s.json", timestamp))

	entry := struct {
		RecoveryContext
		Options []string        `json:"options"`
		Result  *RecoveryResult `json:"result,omitempty"`
	}{RecoveryContext: ctx, Options: []string{}, Result: result}
	for _, option := range options {
		entry.Options = append(entry.Options, option.ID)
	}
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to encode recovery log: %w", err)
	}

	if err := os.WriteFile(logFile, append(data, '\n'), 0600); err != nil {
		return fmt.Errorf("failed to write recovery log: %w", err)
	}

	return nil
}
