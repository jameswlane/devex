package undo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/templates/customundo"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

const (
	UndoHistoryFile    = ".undo-history.json"
	UndoLockFile       = ".undo-history.lock"
	MaxUndoHistory     = 20
	UndoTimeFormat     = "2006-01-02T15:04:05Z07:00"
	setupUndoHelperArg = "__devex-setup-undo"
	ageUndoRisk        = "Operation is more than 1 hour old"
)

var (
	lockTimeout = time.Minute
	now         = time.Now
	// writeHistoryData writes the new history into its temporary file. Tests
	// replace it to pause or fail a write.
	writeHistoryData = func(file *os.File, data []byte) error {
		_, err := file.Write(data)
		return err
	}
	// afterUndoRestore runs after UndoOperation finishes restoring and before
	// it locks and updates the history. Tests replace it to simulate a
	// concurrent writer during restore.
	afterUndoRestore = func() {}
)

type setupUndoRequest struct {
	Changes []setupundo.Change `json:"changes"`
}

type setupUndoResponse struct {
	Messages []string `json:"messages,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// UndoManager manages undo operations for configuration changes
type UndoManager struct {
	baseDir        string
	historyFile    string
	backupManager  *backup.BackupManager
	versionManager *version.VersionManager
}

// UndoOperation represents a single undoable operation
type UndoOperation struct {
	ID          string                 `json:"id" yaml:"id"`
	Timestamp   time.Time              `json:"timestamp" yaml:"timestamp"`
	Operation   string                 `json:"operation" yaml:"operation"`                       // add, remove, init, config-change
	Description string                 `json:"description" yaml:"description"`                   // Human-readable description
	Target      string                 `json:"target,omitempty" yaml:"target,omitempty"`         // App name, config type, etc.
	BackupID    string                 `json:"backup_id" yaml:"backup_id"`                       // Backup created before operation
	VersionFrom string                 `json:"version_from" yaml:"version_from"`                 // Version before operation
	VersionTo   string                 `json:"version_to" yaml:"version_to"`                     // Version after operation
	CanUndo     bool                   `json:"can_undo" yaml:"can_undo"`                         // Whether this operation can be undone
	UndoRisks   []string               `json:"undo_risks,omitempty" yaml:"undo_risks,omitempty"` // Potential risks of undoing
	Metadata    map[string]interface{} `json:"metadata,omitempty" yaml:"metadata,omitempty"`     // Additional operation data
	Changes     []FileChange           `json:"changes,omitempty" yaml:"changes,omitempty"`       // Files the operation changed
	CannotUndo  string                 `json:"cannot_undo,omitempty" yaml:"cannot_undo,omitempty"`
}

// undoable reports whether the operation wasn't undone yet and can be.
func (op *UndoOperation) undoable() bool {
	return op.CanUndo && op.blocker() == ""
}

// blocker says what undo is missing to undo the operation, or "".
func (op *UndoOperation) blocker() string {
	const older = "it was recorded by an older version of DevEx, which kept no copy of "
	switch {
	case op.CannotUndo != "":
		return op.CannotUndo
	case customundo.Handles(op.Operation) && op.Metadata[customundo.MetadataKey] == nil:
		return older + "the template"
	case changesFiles(op.Operation) && len(op.Changes) == 0:
		reason := older + "the files it changed"
		switch op.Operation {
		case "add":
			reason += fmt.Sprintf("; 'devex remove %s' removes the application", op.Target)
		case "remove":
			reason += fmt.Sprintf("; 'devex add %s' adds the application again", op.Target)
		}
		return reason
	}
	return ""
}

// UndoHistory tracks all undoable operations
type UndoHistory struct {
	Operations []*UndoOperation `json:"operations" yaml:"operations"`
	LastUndo   *time.Time       `json:"last_undo,omitempty" yaml:"last_undo,omitempty"`
}

// UndoResult represents the result of an undo operation
type UndoResult struct {
	Success      bool     `json:"success" yaml:"success"`
	OperationID  string   `json:"operation_id" yaml:"operation_id"`
	RestoredFrom string   `json:"restored_from" yaml:"restored_from"`                     // backup or version
	NewBackupID  string   `json:"new_backup_id,omitempty" yaml:"new_backup_id,omitempty"` // Backup created before undo
	Warnings     []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	Message      string   `json:"message" yaml:"message"`
}

// NewUndoManager creates a new undo manager
func NewUndoManager(baseDir string) *UndoManager {
	return &UndoManager{
		baseDir:        baseDir,
		historyFile:    filepath.Join(version.StateDir(baseDir), UndoHistoryFile),
		backupManager:  backup.NewBackupManager(baseDir),
		versionManager: version.NewVersionManager(baseDir),
	}
}

// RecordOperation records a new undoable operation
func (um *UndoManager) RecordOperation(operation, description, target string, metadata map[string]interface{}) (*UndoOperation, error) {
	// Get current version info
	currentVersion, err := um.versionManager.GetCurrentVersion()
	if err != nil {
		return nil, fmt.Errorf("failed to get current version: %w", err)
	}

	// A history that can't be read must not leave a backup behind.
	if _, err := um.getHistory(); err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	// Create backup before recording operation
	options := backup.BackupOptions{
		Description: fmt.Sprintf("Pre-%s backup: %s", operation, description),
		Type:        "pre-operation",
		Tags:        []string{"undo", operation},
		Compress:    true,
	}
	if changesFiles(operation) {
		options.Parts = backup.EveryPart()
	}
	backupMetadata, err := um.backupManager.CreateBackup(options)
	if err != nil {
		return nil, fmt.Errorf("failed to create pre-operation backup: %w", err)
	}

	// Assess undo risks
	risks := um.assessUndoRisks(operation, target, metadata)

	ts := now()
	undoOp := &UndoOperation{
		ID:          fmt.Sprintf("%s-%s", operation, ts.Format("20060102-150405")),
		Timestamp:   ts,
		Operation:   operation,
		Description: description,
		Target:      target,
		BackupID:    backupMetadata.ID,
		VersionFrom: currentVersion.Version,
		CanUndo:     true,
		UndoRisks:   risks,
		Metadata:    metadata,
	}
	if changesFiles(operation) {
		// UpdateOperation clears this.
		undoOp.CannotUndo = fmt.Sprintf("DevEx doesn't know which files it changed, because it did not finish; backup %s holds the configuration from before it", backupMetadata.ID)
	}

	// Save to history
	if err := um.saveToHistory(undoOp); err != nil {
		return nil, fmt.Errorf("failed to save operation to history: %w", err)
	}

	return undoOp, nil
}

// RecordWithoutUndo records an operation that can't be undone, for the given
// reason. Without a record, undoing the last operation would silently undo an
// earlier one instead.
func (um *UndoManager) RecordWithoutUndo(operation, description, target, reason string) error {
	ts := now()
	return um.saveToHistory(&UndoOperation{
		ID:          fmt.Sprintf("%s-%s", operation, ts.Format("20060102-150405")),
		Timestamp:   ts,
		Operation:   operation,
		Description: description,
		Target:      target,
		CanUndo:     true,
		CannotUndo:  reason,
	})
}

// UpdateOperation updates an operation after it ended, also when it failed: it
// adds the version and the files that it changed.
func (um *UndoManager) UpdateOperation(operationID string) error {
	recorded, err := um.GetOperationDetails(operationID)
	if err != nil {
		return err
	}
	var changes []FileChange
	if changesFiles(recorded.Operation) {
		if changes, err = um.changesSince(recorded.Operation, recorded.BackupID); err != nil {
			return fmt.Errorf("failed to find the changed files: %w", err)
		}
	}

	release, err := um.lockHistory()
	if err != nil {
		return err
	}
	defer release()

	history, err := um.getHistory()
	if err != nil {
		return fmt.Errorf("failed to get history: %w", err)
	}

	for _, op := range history.Operations {
		if op.ID == operationID {
			if changesFiles(op.Operation) {
				op.Changes, op.CannotUndo = changes, ""
				op.CanUndo = len(changes) > 0
			}
			// Get current version after operation
			currentVersion, err := um.versionManager.GetCurrentVersion()
			if err != nil {
				op.CanUndo = false
				op.UndoRisks = append(op.UndoRisks, "Cannot determine current version")
			} else {
				op.VersionTo = currentVersion.Version
			}
			break
		}
	}

	return um.saveHistory(history)
}

// selectUndoable returns recent undoable operations in newest-first order
// without computing dynamic risks.
func (um *UndoManager) selectUndoable(limit int) ([]*UndoOperation, error) {
	history, err := um.getHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	var undoable []*UndoOperation
	for _, op := range history.Operations {
		if op.undoable() {
			undoable = append(undoable, op)
		}
	}

	// Sort by timestamp (most recent first), preserving newest-first order
	// when two operations share the same timestamp.
	sort.SliceStable(undoable, func(i, j int) bool {
		return undoable[i].Timestamp.After(undoable[j].Timestamp)
	})

	if limit > 0 && len(undoable) > limit {
		undoable = undoable[:limit]
	}

	return undoable, nil
}

// GetUndoableOperations returns recent operations that can be undone
func (um *UndoManager) GetUndoableOperations(limit int) ([]*UndoOperation, error) {
	undoable, err := um.selectUndoable(limit)
	if err != nil {
		return nil, err
	}

	checker := um.newDependencyRiskChecker()
	result := make([]*UndoOperation, len(undoable))
	for i, op := range undoable {
		result[i] = checker.withDynamicRisks(op)
	}
	return result, nil
}

// UndoOperation performs an undo of the specified operation. No other command
// can change the configuration until the undo and its version are recorded.
func (um *UndoManager) UndoOperation(operationID string, force bool) (*UndoResult, error) {
	release, err := um.LockConfiguration()
	if err != nil {
		return nil, err
	}
	defer release()
	history, err := um.getHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	// Find the operation
	var targetOp *UndoOperation
	for _, op := range history.Operations {
		if op.ID == operationID {
			targetOp = op
			break
		}
	}

	if targetOp == nil {
		return nil, fmt.Errorf("operation not found: %s", operationID)
	}

	if !targetOp.CanUndo {
		return nil, fmt.Errorf("operation cannot be undone: %s", operationID)
	}
	if reason := targetOp.blocker(); reason != "" {
		return nil, fmt.Errorf("operation %s cannot be undone: %s", operationID, reason)
	}

	result := &UndoResult{
		OperationID: operationID,
		Success:     false,
	}

	// Check for risks if not forcing
	depRisks := um.newDependencyRiskChecker().risks(targetOp)
	risks := withAgeRisk(targetOp).UndoRisks
	if len(depRisks) > 0 {
		risks = append(risks, depRisks...)
	}
	if !force && len(risks) > 0 {
		return nil, fmt.Errorf("undo operation has risks (use --force to override): %s", strings.Join(risks, ", "))
	}
	if force && len(depRisks) > 0 {
		result.Warnings = append(result.Warnings, depRisks...)
	}

	// Create backup before undo; undoChanges makes its own
	if !changesFiles(targetOp.Operation) {
		safety, err := um.backupManager.CreateBackup(preUndoBackup(targetOp, nil))
		if err != nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("Failed to create pre-undo backup: %v", err))
		} else {
			result.NewBackupID = safety.ID
		}
	}

	// Setup runs change the system outside DevEx's configuration; restore only
	// those recorded changes. The operation's configuration backup was taken
	// after setup finished, so restoring it would discard later edits.
	if targetOp.Operation == setupundo.Operation {
		changes, err := setupundo.Decode(targetOp.Metadata[setupundo.MetadataKey])
		if err != nil {
			return result, err
		}
		messages, restoreErr := restoreSetupChanges(context.Background(), changes)
		result.RestoredFrom = "setup changes"
		result.Message = fmt.Sprintf("Restored %d setup changes", len(changes))
		if restoreErr != nil {
			result.Message = fmt.Sprintf("Partially restored setup changes (%d recorded changes)", len(changes))
		}
		if len(messages) > 0 {
			result.Message += "\n" + strings.Join(messages, "\n")
		}
		if restoreErr != nil {
			return result, fmt.Errorf("failed to undo setup changes (fix the cause and run undo again; every step is safe to repeat): %w", restoreErr)
		}
	} else if customundo.Handles(targetOp.Operation) {
		// Custom templates are not in the configuration backup either.
		change, err := customundo.Decode(targetOp.Metadata[customundo.MetadataKey])
		if err != nil {
			return result, err
		}
		replaced, err := change.Restore()
		if err != nil {
			if replaced != "" {
				err = fmt.Errorf("%w (the files from before this undo are in %s)", err, replaced)
			}
			return result, fmt.Errorf("failed to undo the change of template %s: %w", change.ID, err)
		}
		result.RestoredFrom = "template copy"
		result.Message = fmt.Sprintf("Undid the change of custom template %s", change.ID)
		if replaced != "" {
			result.Message += "\nThe files from before this undo are in " + replaced
		}
	} else if changesFiles(targetOp.Operation) {
		if err := um.undoChanges(targetOp, result); err != nil {
			return result, err
		}
	} else if err := um.backupManager.RestoreBackup(targetOp.BackupID, ""); err != nil {
		// If backup restoration fails, try version rollback
		if targetOp.VersionFrom != "" {
			if _, rollbackErr := um.versionManager.RollbackLocked(targetOp.VersionFrom); rollbackErr != nil {
				return result, fmt.Errorf("failed to restore from backup and rollback to version: backup error: %w, version error: %w", err, rollbackErr)
			}
			result.RestoredFrom = "version"
			result.Message = fmt.Sprintf("Restored to version %s", targetOp.VersionFrom)
		} else {
			return result, fmt.Errorf("failed to restore from backup and no version available: %w", err)
		}
	} else {
		result.RestoredFrom = "backup"
		result.Message = fmt.Sprintf("Restored from backup %s", targetOp.BackupID)
	}

	// Update version after successful undo
	_, versionErr := um.versionManager.UpdateVersion(
		fmt.Sprintf("Undid operation: %s", targetOp.Description),
		[]string{
			fmt.Sprintf("Undid %s operation", targetOp.Operation),
			fmt.Sprintf("Restored from %s", result.RestoredFrom),
			fmt.Sprintf("Target: %s", targetOp.Target),
		},
	)
	if versionErr != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("Failed to create undo version: %v", versionErr))
	}

	afterUndoRestore()

	// Re-read and update under the lock so operations recorded while restoring
	// are preserved.
	if err := um.markOperationUndone(operationID); err != nil {
		result.Warnings = append(result.Warnings, fmt.Sprintf("Failed to update undo history: %v", err))
	}

	result.Success = true
	return result, nil
}

func (um *UndoManager) markOperationUndone(operationID string) error {
	release, err := um.lockHistory()
	if err != nil {
		return err
	}
	defer release()

	history, err := um.getHistory()
	if err != nil {
		return fmt.Errorf("failed to get history: %w", err)
	}

	for _, op := range history.Operations {
		if op.ID == operationID {
			op.CanUndo = false
			break
		}
	}
	ts := now()
	history.LastUndo = &ts

	return um.saveHistory(history)
}

// Last returns the most recent operation that wasn't undone yet, or nil without
// any. If undo can't undo it, that is an error, not a reason to take an earlier
// operation: the user expects the last change to be undone.
func (um *UndoManager) Last() (*UndoOperation, error) {
	history, err := um.getHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}
	var last *UndoOperation
	for _, op := range history.Operations {
		if op.CanUndo && (last == nil || op.Timestamp.After(last.Timestamp)) {
			last = op
		}
	}
	if last == nil {
		return nil, nil
	}
	if reason := last.blocker(); reason != "" {
		return nil, fmt.Errorf("the last operation, %q, cannot be undone: %s\n'devex undo --list' shows the operations that can", last.Description, reason)
	}
	return um.newDependencyRiskChecker().withDynamicRisks(last), nil
}

// UndoLast undoes the most recent operation
func (um *UndoManager) UndoLast(force bool) (*UndoResult, error) {
	last, err := um.Last()
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, fmt.Errorf("no operations available to undo")
	}
	return um.UndoOperation(last.ID, force)
}

// CanUndo checks if there are any operations that can be undone
func (um *UndoManager) CanUndo() (bool, error) {
	operations, err := um.selectUndoable(1)
	if err != nil {
		return false, err
	}
	return len(operations) > 0, nil
}

// GetOperationDetails returns detailed information about a specific operation
func (um *UndoManager) GetOperationDetails(operationID string) (*UndoOperation, error) {
	history, err := um.getHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	for _, op := range history.Operations {
		if op.ID == operationID {
			return um.newDependencyRiskChecker().withDynamicRisks(op), nil
		}
	}

	return nil, fmt.Errorf("operation not found: %s", operationID)
}

// CleanupOldOperations removes old operations beyond the limit
func (um *UndoManager) CleanupOldOperations() error {
	if _, err := os.Stat(um.historyFile); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	oldOps, err := um.trimHistory()
	if err != nil {
		return err
	}

	// Clean up old backups after releasing the history lock so backup locking
	// never nests inside it.
	for _, op := range oldOps {
		if op.BackupID != "" {
			if err := um.backupManager.DeleteBackup(op.BackupID); err != nil {
				// Log warning but don't fail the cleanup
				fmt.Fprintf(os.Stderr, "Warning: Failed to cleanup old backup %s: %v\n", op.BackupID, err)
			}
		}
	}

	return nil
}

func (um *UndoManager) trimHistory() ([]*UndoOperation, error) {
	release, err := um.lockHistory()
	if err != nil {
		return nil, err
	}
	defer release()

	history, err := um.getHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	if len(history.Operations) <= MaxUndoHistory {
		return nil, nil
	}

	// Sort by timestamp (most recent first)
	sort.SliceStable(history.Operations, func(i, j int) bool {
		return history.Operations[i].Timestamp.After(history.Operations[j].Timestamp)
	})

	// Keep only the most recent operations
	oldOps := history.Operations[MaxUndoHistory:]
	history.Operations = history.Operations[:MaxUndoHistory]

	if err := um.saveHistory(history); err != nil {
		return nil, err
	}
	return oldOps, nil
}

// Helper functions

func (um *UndoManager) lockHistory() (func(), error) {
	dir := filepath.Dir(um.historyFile)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return nil, fmt.Errorf("failed to create state directory: %w", err)
	}
	path := filepath.Join(dir, UndoLockFile)
	release, err := filelock.Wait(path, lockTimeout)
	if err == nil {
		return release, nil
	}
	if errors.Is(err, filelock.ErrHeld) {
		return nil, fmt.Errorf("another devex command is still updating the undo history after %s (it holds %q), so the history was not changed", lockTimeout, path)
	}
	return nil, fmt.Errorf("lock undo history with %q: %w", path, err)
}

func (um *UndoManager) getHistory() (*UndoHistory, error) {
	var data []byte
	err := filelock.RetryTransient(func() (err error) {
		data, err = fs.ReadFile(os.DirFS(filepath.Dir(um.historyFile)), filepath.Base(um.historyFile))
		return err
	})
	if errors.Is(err, os.ErrNotExist) {
		return &UndoHistory{
			Operations: []*UndoOperation{},
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read history file: %w", err)
	}

	var history UndoHistory
	if err := json.Unmarshal(data, &history); err != nil {
		return nil, fmt.Errorf("failed to parse history: %w", err)
	}

	return &history, nil
}

func (um *UndoManager) saveHistory(history *UndoHistory) error {
	dir := filepath.Dir(um.historyFile)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return fmt.Errorf("failed to create state directory: %w", err)
	}

	data, err := json.MarshalIndent(history, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal history: %w", err)
	}

	file, err := os.CreateTemp(dir, UndoHistoryFile+".tmp-*")
	if err != nil {
		return fmt.Errorf("write undo history in %s: %w", dir, err)
	}
	temporary := file.Name()
	writeErr := writeHistoryData(file, data)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("write undo history in %s: %w", dir, err)
	}
	if err := filelock.RetryTransient(func() error {
		return os.Rename(temporary, um.historyFile)
	}); err != nil {
		_ = os.Remove(temporary)
		return fmt.Errorf("replace undo history in %s: %w", dir, err)
	}
	return nil
}

func (um *UndoManager) saveToHistory(operation *UndoOperation) error {
	release, err := um.lockHistory()
	if err != nil {
		return err
	}
	defer release()

	history, err := um.getHistory()
	if err != nil {
		return err
	}

	// Assign a unique ID under the lock so operations in the same second never collide.
	operation.ID = uniqueOperationID(history, operation.ID)

	// Add new operation at the beginning
	history.Operations = append([]*UndoOperation{operation}, history.Operations...)

	// Limit history size
	if len(history.Operations) > MaxUndoHistory {
		history.Operations = history.Operations[:MaxUndoHistory]
	}

	return um.saveHistory(history)
}

// uniqueOperationID adds a number to base if operations of that second are in
// the history. It counts on from the highest one, so the ID of an operation
// that was trimmed from the history isn't used again.
func uniqueOperationID(history *UndoHistory, base string) string {
	next := 0
	for _, op := range history.Operations {
		if op.ID == base {
			next = max(next, 1)
		} else if suffix, ok := strings.CutPrefix(op.ID, base+"-"); ok {
			if n, err := strconv.Atoi(suffix); err == nil {
				next = max(next, n+1)
			}
		}
	}
	if next == 0 {
		return base
	}
	return fmt.Sprintf("%s-%d", base, next)
}

func (um *UndoManager) assessUndoRisks(operation, target string, metadata map[string]interface{}) []string {
	var risks []string

	switch operation {
	case "init":
		risks = append(risks, "Undoing initialization will reset all configuration")
	case "remove":
		if target != "" {
			risks = append(risks, fmt.Sprintf("Re-adding %s may restore outdated configuration", target))
		}
	case "config-change":
		if changeType, ok := metadata["change_type"].(string); ok {
			switch changeType {
			case "system":
				risks = append(risks, "System configuration changes may affect other applications")
			case "environment":
				risks = append(risks, "Environment changes may require shell restart")
			}
		}
	}

	return risks
}

// withAgeRisk returns a copy of op with the age risk added when the operation
// is more than an hour old. Keeping it off the stored struct ensures writers
// that read, modify, and save the history never persist a transient risk.
func withAgeRisk(op *UndoOperation) *UndoOperation {
	copyOp := *op
	if len(op.UndoRisks) > 0 {
		copyOp.UndoRisks = append([]string(nil), op.UndoRisks...)
	}
	if now().Sub(op.Timestamp) > time.Hour {
		copyOp.UndoRisks = append(copyOp.UndoRisks, ageUndoRisk)
	}
	return &copyOp
}

// UndoSummary provides a summary of undo capabilities
type UndoSummary struct {
	TotalOperations    int      `json:"total_operations" yaml:"total_operations"`
	UndoableOperations int      `json:"undoable_operations" yaml:"undoable_operations"`
	LastOperation      *string  `json:"last_operation,omitempty" yaml:"last_operation,omitempty"`
	LastUndo           *string  `json:"last_undo,omitempty" yaml:"last_undo,omitempty"`
	CanUndo            bool     `json:"can_undo" yaml:"can_undo"`
	RecentOperations   []string `json:"recent_operations" yaml:"recent_operations"`
}

// GetUndoSummary returns a summary of the current undo state
func (um *UndoManager) GetUndoSummary() (*UndoSummary, error) {
	history, err := um.getHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	summary := &UndoSummary{
		TotalOperations:  len(history.Operations),
		RecentOperations: []string{},
	}

	var undoableCount int
	for _, op := range history.Operations {
		if op.undoable() {
			undoableCount++
		}
	}
	summary.UndoableOperations = undoableCount
	summary.CanUndo = undoableCount > 0

	// Get recent operations (last 5)
	recentOps, _ := um.selectUndoable(5)
	for _, op := range recentOps {
		summary.RecentOperations = append(summary.RecentOperations,
			fmt.Sprintf("%s: %s", op.Operation, op.Description))
	}

	if len(history.Operations) > 0 {
		lastOp := history.Operations[0].Description
		summary.LastOperation = &lastOp
	}

	if history.LastUndo != nil {
		lastUndo := history.LastUndo.Format(UndoTimeFormat)
		summary.LastUndo = &lastUndo
	}

	return summary, nil
}

// RunSetupUndoHelper handles the private subprocess entry point for restoring
// user-owned setup changes as the invoking user before normal CLI startup.
func RunSetupUndoHelper(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != setupUndoHelperArg {
		return false, nil
	}
	if len(args) != 1 {
		err := fmt.Errorf("unexpected arguments for %s", setupUndoHelperArg)
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	var req setupUndoRequest
	if err := json.NewDecoder(stdin).Decode(&req); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	for _, change := range req.Changes {
		if change.Kind == setupundo.KindGitConfig || change.Kind == setupundo.KindVCSHost {
			err := fmt.Errorf("unexpected parent-managed undo kind %q in user helper", change.Kind)
			_, _ = fmt.Fprintln(stderr, err)
			return true, err
		}
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		err = fmt.Errorf("find home directory for setup undo: %w", err)
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	messages, restoreErr := setupundo.RestoreWithMessages(ctx, setupundo.ExecRunner, home, req.Changes, nil)
	resp := setupUndoResponse{Messages: messages}
	if restoreErr != nil {
		resp.Error = restoreErr.Error()
	}
	if err := json.NewEncoder(stdout).Encode(resp); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return true, err
	}
	return true, nil
}

func restoreSetupChanges(ctx context.Context, changes []setupundo.Change) ([]string, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return nil, fmt.Errorf("resolve invoking user for setup undo: %w", err)
	}
	if user == nil {
		home, err := utils.GetHomeDir()
		if err != nil {
			return nil, fmt.Errorf("find home directory for setup undo: %w", err)
		}
		return setupundo.RestoreWithMessages(ctx, setupundo.ExecRunner, home, changes, gitplugin.Restore)
	}
	var userChanges, parentChanges []setupundo.Change
	for _, change := range changes {
		switch change.Kind {
		case setupundo.KindGitConfig, setupundo.KindVCSHost:
			parentChanges = append(parentChanges, change)
		default:
			userChanges = append(userChanges, change)
		}
	}
	var messages []string
	var errs []error
	if len(userChanges) > 0 {
		userMsgs, userErr := restoreUserChangesAsUser(ctx, userChanges)
		messages = append(messages, userMsgs...)
		if userErr != nil {
			errs = append(errs, userErr)
		}
	}
	if len(parentChanges) > 0 {
		home, err := utils.GetHomeDir()
		if err != nil {
			errs = append(errs, fmt.Errorf("find home directory for setup undo: %w", err))
		} else {
			parentMsgs, parentErr := setupundo.RestoreWithMessages(ctx, setupundo.ExecRunner, home, parentChanges, gitplugin.Restore)
			messages = append(messages, parentMsgs...)
			if parentErr != nil {
				errs = append(errs, parentErr)
			}
		}
	}
	return messages, errors.Join(errs...)
}

func restoreUserChangesAsUser(ctx context.Context, changes []setupundo.Change) ([]string, error) {
	stdout, err := homeowner.RunSelf(ctx, setupUndoHelperArg, setupUndoRequest{Changes: changes})
	if err != nil {
		return nil, fmt.Errorf("restore setup changes as user: %w", err)
	}
	var resp setupUndoResponse
	if err := json.Unmarshal(stdout, &resp); err != nil {
		return nil, fmt.Errorf("parse setup undo helper result: %w", err)
	}
	if resp.Error != "" {
		return resp.Messages, errors.New(resp.Error)
	}
	return resp.Messages, nil
}
