package version

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/jameswlane/devex/apps/cli/internal/backup"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"gopkg.in/yaml.v3"
)

const (
	VersionFile       = ".version"
	HistoryFile       = ".version-history.json"
	MigrationsDir     = "migrations"
	CurrentVersion    = "dev"
	VersionTimeFormat = "2006-01-02T15:04:05Z07:00"
	BackupTimeFormat  = "20060102_150405"
	ValidationTimeout = 30 // seconds for configuration validation
	MaxRetryAttempts  = 3  // maximum retry attempts for operations
	DefaultRetryDelay = 1  // seconds between retry attempts
	MaxBackoffDelay   = 30 // maximum backoff delay in seconds
	MinRetryDelay     = 1  // minimum retry delay in seconds
)

// noVersionYet explains why nothing can be compared with or migrated from
// CurrentVersion, which is not a version number.
const noVersionYet = "this configuration has no version yet; run 'devex config version update' to create its first one"

// errNoMigrationPath means that every migration file was read, but none of them
// lead to the target version.
var errNoMigrationPath = errors.New("no migration path")

// VersionManager manages configuration versions and migrations
type VersionManager struct {
	baseDir       string
	configDir     string
	versionFile   string
	historyFile   string
	migrationsDir string
}

// VersionInfo represents version metadata
type VersionInfo struct {
	Version      string            `json:"version" yaml:"version"`
	Timestamp    time.Time         `json:"timestamp" yaml:"timestamp"`
	Description  string            `json:"description,omitempty" yaml:"description,omitempty"`
	Changes      []string          `json:"changes,omitempty" yaml:"changes,omitempty"`
	Hash         string            `json:"hash" yaml:"hash"`
	Author       string            `json:"author,omitempty" yaml:"author,omitempty"`
	BackupID     string            `json:"backup_id,omitempty" yaml:"backup_id,omitempty"`
	Dependencies map[string]string `json:"dependencies,omitempty" yaml:"dependencies,omitempty"`
}

// VersionHistory tracks all configuration versions
type VersionHistory struct {
	Current  *VersionInfo   `json:"current" yaml:"current"`
	Previous []*VersionInfo `json:"previous" yaml:"previous"`
}

// Migration represents a configuration migration
type Migration struct {
	FromVersion string                 `json:"from_version" yaml:"from_version"`
	ToVersion   string                 `json:"to_version" yaml:"to_version"`
	Description string                 `json:"description" yaml:"description"`
	Changes     []MigrationChange      `json:"changes" yaml:"changes"`
	Script      string                 `json:"script,omitempty" yaml:"script,omitempty"`
	Reversible  bool                   `json:"reversible" yaml:"reversible"`
	Metadata    map[string]interface{} `json:"metadata,omitempty" yaml:"metadata,omitempty"`
}

// MigrationChange represents a single change in a migration
type MigrationChange struct {
	Type        string                 `json:"type" yaml:"type"` // add, remove, modify, rename
	Path        string                 `json:"path" yaml:"path"`
	OldValue    interface{}            `json:"old_value,omitempty" yaml:"old_value,omitempty"`
	NewValue    interface{}            `json:"new_value,omitempty" yaml:"new_value,omitempty"`
	Description string                 `json:"description,omitempty" yaml:"description,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty" yaml:"metadata,omitempty"`
}

// StateDir returns the directory where version and undo state files live.
// When baseDir is the active DevEx config directory, state files go directly
// into the resolved state directory rather than under config.
func StateDir(baseDir string) string {
	dirs, err := devexpaths.Resolve()
	if err == nil && baseDir == dirs.Config {
		return dirs.State
	}
	return filepath.Join(baseDir, "state")
}

// NewVersionManager creates a new version manager
func NewVersionManager(baseDir string) *VersionManager {
	configDir := filepath.Join(baseDir, "config")
	stateDir := StateDir(baseDir)
	return &VersionManager{
		baseDir:       baseDir,
		configDir:     configDir,
		versionFile:   filepath.Join(stateDir, VersionFile),
		historyFile:   filepath.Join(stateDir, HistoryFile),
		migrationsDir: filepath.Join(configDir, MigrationsDir),
	}
}

// GetCurrentVersion returns the current configuration version
func (vm *VersionManager) GetCurrentVersion() (*VersionInfo, error) {
	if _, err := os.Stat(vm.versionFile); os.IsNotExist(err) {
		// Initialize with default version if not exists
		return vm.initializeVersion()
	}

	data, err := os.ReadFile(vm.versionFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read version file: %w", err)
	}

	var info VersionInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("failed to parse version file %s: %w", vm.versionFile, err)
	}

	return &info, nil
}

// UpdateVersion creates a new version of the configuration
func (vm *VersionManager) UpdateVersion(description string, changes []string) (*VersionInfo, error) {
	current, err := vm.GetCurrentVersion()
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("failed to get current version: %w", err)
	}

	// Calculate next version
	nextVersion, err := vm.calculateNextVersion(current)
	if err != nil {
		return nil, fmt.Errorf("failed to calculate next version: %w", err)
	}

	// A history that can't be read is not an empty one: saving over it would
	// lose the recorded versions.
	history, err := vm.GetHistory()
	if err != nil {
		return nil, fmt.Errorf("failed to get history: %w", err)
	}

	// calculateConfigHash requires the config directory to exist; version state
	// lives outside it, so ensure the directory exists even when state already does.
	if err := os.MkdirAll(vm.configDir, 0750); err != nil {
		return nil, fmt.Errorf("failed to create config directory: %w", err)
	}

	// Create backup before version update
	backupManager := backup.NewBackupManager(vm.baseDir)
	backupMetadata, err := backupManager.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Version %s: %s", nextVersion, description),
		Type:        "version",
		Tags:        []string{"version", nextVersion},
		Compress:    true,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create backup: %w", err)
	}

	// Calculate configuration hash
	hash, err := vm.calculateConfigHash()
	if err != nil {
		return nil, fmt.Errorf("failed to calculate config hash: %w", err)
	}

	// Create new version info
	newVersion := &VersionInfo{
		Version:     nextVersion,
		Timestamp:   time.Now(),
		Description: description,
		Changes:     changes,
		Hash:        hash,
		Author:      os.Getenv("USER"),
		BackupID:    backupMetadata.ID,
	}

	// Update version history
	if err := vm.updateHistory(history, newVersion); err != nil {
		return nil, fmt.Errorf("failed to update history: %w", err)
	}

	// Save current version
	if err := vm.saveCurrentVersion(newVersion); err != nil {
		return nil, fmt.Errorf("failed to save version: %w", err)
	}

	return newVersion, nil
}

// GetHistory returns the version history
func (vm *VersionManager) GetHistory() (*VersionHistory, error) {
	if _, err := os.Stat(vm.historyFile); os.IsNotExist(err) {
		return &VersionHistory{
			Current:  nil,
			Previous: []*VersionInfo{},
		}, nil
	}

	data, err := os.ReadFile(vm.historyFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read history file: %w", err)
	}

	var history VersionHistory
	if err := json.Unmarshal(data, &history); err != nil {
		return nil, fmt.Errorf("failed to parse history file %s: %w", vm.historyFile, err)
	}

	return &history, nil
}

// MigrateTo migrates configuration to a specific version
func (vm *VersionManager) MigrateTo(targetVersion string) error {
	current, err := vm.GetCurrentVersion()
	if err != nil {
		return fmt.Errorf("failed to get current version: %w", err)
	}

	if canonical(current.Version) == canonical(targetVersion) {
		return fmt.Errorf("already at version %s", targetVersion)
	}

	// Find migration path
	migrations, err := vm.findMigrationPath(current.Version, targetVersion)
	if err != nil {
		return fmt.Errorf("failed to find migration path: %w", err)
	}

	// Create backup before migration
	backupManager := backup.NewBackupManager(vm.baseDir)
	_, err = backupManager.CreateBackup(backup.BackupOptions{
		Description: fmt.Sprintf("Pre-migration backup (from %s to %s)", current.Version, targetVersion),
		Type:        "pre-migration",
		Tags:        []string{"migration", "backup"},
		Compress:    true,
	})
	if err != nil {
		return fmt.Errorf("failed to create pre-migration backup: %w", err)
	}

	// Apply migrations
	for _, migration := range migrations {
		if err := vm.applyMigration(migration); err != nil {
			return fmt.Errorf("failed to apply migration from %s to %s: %w",
				migration.FromVersion, migration.ToVersion, err)
		}
	}

	return nil
}

// CheckCompatibility checks if current config is compatible with target version
func (vm *VersionManager) CheckCompatibility(targetVersion string) (*CompatibilityReport, error) {
	current, err := vm.GetCurrentVersion()
	if err != nil {
		return nil, fmt.Errorf("failed to get current version: %w", err)
	}

	report := &CompatibilityReport{
		CurrentVersion:  current.Version,
		TargetVersion:   targetVersion,
		Compatible:      true,
		Issues:          []string{},
		Warnings:        []string{},
		RequiredActions: []string{},
	}

	if canonical(current.Version) == canonical(targetVersion) {
		return report, nil
	}
	var currentSemver *semver.Version
	if current.Version != CurrentVersion {
		currentSemver, err = semver.NewVersion(current.Version)
		if err != nil {
			return nil, fmt.Errorf("invalid current version: %w", err)
		}
	}

	targetSemver, err := semver.NewVersion(targetVersion)
	if err != nil {
		return nil, fmt.Errorf("invalid target version: %w", err)
	}

	// Check major version compatibility
	if currentSemver != nil && currentSemver.Major() != targetSemver.Major() {
		report.Compatible = false
		report.Issues = append(report.Issues,
			fmt.Sprintf("Major version change from %d to %d may require manual intervention",
				currentSemver.Major(), targetSemver.Major()))
		report.RequiredActions = append(report.RequiredActions,
			"Review breaking changes in migration guide",
			"Backup current configuration before proceeding")
	}

	// Check if migration path exists
	migrations, err := vm.findMigrationPath(current.Version, targetVersion)
	if errors.Is(err, errNoMigrationPath) {
		issue := "No migration path available"
		if currentSemver == nil {
			issue += ": " + noVersionYet
		}
		report.Compatible = false
		report.Issues = append(report.Issues, issue)
		return report, nil
	}
	if err != nil {
		return nil, err
	}

	// Check each migration for issues
	for _, migration := range migrations {
		if !migration.Reversible {
			report.Warnings = append(report.Warnings,
				fmt.Sprintf("Migration from %s to %s is not reversible",
					migration.FromVersion, migration.ToVersion))
		}

		// Add migration-specific warnings
		for _, change := range migration.Changes {
			if change.Type == "remove" {
				report.Warnings = append(report.Warnings,
					fmt.Sprintf("Configuration at '%s' will be removed", change.Path))
			}
		}
	}

	return report, nil
}

// CreateMigration creates a new migration between versions
func (vm *VersionManager) CreateMigration(fromVersion, toVersion, description string) (*Migration, error) {
	migration := &Migration{
		FromVersion: fromVersion,
		ToVersion:   toVersion,
		Description: description,
		Changes:     []MigrationChange{},
		Reversible:  true,
	}

	// Auto-detect changes if both versions exist
	changes, err := vm.detectChanges(fromVersion, toVersion)
	if err == nil {
		migration.Changes = changes
	}

	// Save migration
	if err := vm.saveMigration(migration); err != nil {
		return nil, fmt.Errorf("failed to save migration: %w", err)
	}

	return migration, nil
}

// Helper functions

func (vm *VersionManager) initializeVersion() (*VersionInfo, error) {
	hash, err := vm.calculateConfigHash()
	if errors.Is(err, os.ErrNotExist) {
		hash = "initial"
	} else if err != nil {
		return nil, fmt.Errorf("failed to calculate config hash: %w", err)
	}

	info := &VersionInfo{
		Version:     CurrentVersion,
		Timestamp:   time.Now(),
		Description: "Initial configuration",
		Hash:        hash,
		Author:      os.Getenv("USER"),
	}

	if err := vm.saveCurrentVersion(info); err != nil {
		return nil, err
	}

	return info, nil
}

func (vm *VersionManager) calculateNextVersion(current *VersionInfo) (string, error) {
	if current == nil {
		return CurrentVersion, nil
	}

	if current.Version == CurrentVersion {
		return "0.0.1", nil
	}

	v, err := semver.NewVersion(current.Version)
	if err != nil {
		return "", fmt.Errorf("invalid current version: %w", err)
	}

	// Increment patch version by default
	newVersion := v.IncPatch()
	return newVersion.String(), nil
}

func (vm *VersionManager) calculateConfigHash() (string, error) {
	h := sha256.New()

	// Walk through config directory and hash all files
	err := filepath.Walk(vm.configDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip version control files and directories
		if strings.Contains(path, VersionFile) ||
			strings.Contains(path, HistoryFile) ||
			strings.Contains(path, MigrationsDir) ||
			strings.Contains(path, "backups") {
			return nil
		}

		if info.Mode().IsRegular() && strings.HasSuffix(path, ".yaml") {
			data, err := os.ReadFile(path) // #nosec G122 -- regular files under DevEx's own config dir, read-only
			if err != nil {
				return err
			}
			h.Write(data)
		}

		return nil
	})

	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (vm *VersionManager) saveCurrentVersion(info *VersionInfo) error {
	if err := os.MkdirAll(filepath.Dir(vm.versionFile), 0750); err != nil {
		return fmt.Errorf("failed to create version directory: %w", err)
	}

	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(vm.versionFile, data, 0600)
}

func (vm *VersionManager) saveHistory(history *VersionHistory) error {
	if err := os.MkdirAll(filepath.Dir(vm.historyFile), 0750); err != nil {
		return fmt.Errorf("failed to create history directory: %w", err)
	}

	data, err := json.MarshalIndent(history, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(vm.historyFile, data, 0600)
}

func (vm *VersionManager) updateHistory(history *VersionHistory, current *VersionInfo) error {
	// Move current to previous if it exists
	if history.Current != nil {
		history.Previous = append([]*VersionInfo{history.Current}, history.Previous...)
	}

	// Limit history size
	if len(history.Previous) > 100 {
		history.Previous = history.Previous[:100]
	}

	history.Current = current

	return vm.saveHistory(history)
}

func (vm *VersionManager) findMigrationPath(fromVersion, toVersion string) ([]*Migration, error) {
	fromVersion, toVersion = canonical(fromVersion), canonical(toVersion)
	if fromVersion == toVersion {
		return []*Migration{}, nil
	}
	migrations, err := vm.loadMigrations()
	if err != nil {
		return nil, err
	}
	if path := buildMigrationPath(migrations, fromVersion, toVersion); path != nil {
		return path, nil
	}
	err = fmt.Errorf("%w from %s to %s", errNoMigrationPath, fromVersion, toVersion)
	if fromVersion == CurrentVersion {
		err = fmt.Errorf("%w: %s", err, noVersionYet)
	}
	return nil, err
}

func canonical(number string) string {
	if v, err := semver.NewVersion(number); err == nil {
		return v.String()
	}
	return number
}

func (vm *VersionManager) loadMigrations() ([]*Migration, error) {
	if _, err := os.Lstat(vm.migrationsDir); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	var migrations []*Migration
	err := filepath.WalkDir(vm.migrationsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			target, err := os.Stat(path)
			if err != nil {
				return err
			}
			if target.IsDir() {
				return fmt.Errorf("DevEx can't back up the linked folder %s, so link the files in it instead", path)
			}
		}
		if path == vm.migrationsDir && !entry.IsDir() {
			return fmt.Errorf("%s is not a folder", path)
		}
		if !strings.HasSuffix(path, ".json") {
			return nil
		}
		m, err := readMigration(path)
		if err != nil {
			return err
		}
		migrations = append(migrations, m)
		return nil
	})
	return migrations, err
}

func readMigration(path string) (*Migration, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("migration file %s is not a regular file", path)
	}
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if err != nil {
		return nil, fmt.Errorf("failed to read migration file %s: %w", path, err)
	}
	var m Migration
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("failed to parse migration file %s: %w", path, err)
	}
	if m.FromVersion == "" || m.ToVersion == "" {
		return nil, fmt.Errorf("migration file %s needs both from_version and to_version", path)
	}
	m.FromVersion, m.ToVersion = canonical(m.FromVersion), canonical(m.ToVersion)
	return &m, nil
}

// Visiting in file order makes equal-length paths deterministic.
func buildMigrationPath(migrations []*Migration, from, to string) []*Migration {
	edges := map[string][]*Migration{}
	for _, m := range migrations {
		edges[m.FromVersion] = append(edges[m.FromVersion], m)
	}
	queue := []string{from}
	via := map[string]*Migration{from: nil}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, m := range edges[current] {
			if _, seen := via[m.ToVersion]; seen {
				continue
			}
			via[m.ToVersion] = m
			if m.ToVersion == to {
				var path []*Migration
				for step := m; step != nil; step = via[step.FromVersion] {
					path = append(path, step)
				}
				slices.Reverse(path)
				return path
			}
			queue = append(queue, m.ToVersion)
		}
	}
	return nil
}

func (vm *VersionManager) applyMigration(migration *Migration) error {
	// Apply each change in the migration
	for _, change := range migration.Changes {
		if err := vm.applyChange(change); err != nil {
			return fmt.Errorf("failed to apply change at %s: %w", change.Path, err)
		}
	}

	// Update version info
	hash, _ := vm.calculateConfigHash()
	newVersion := &VersionInfo{
		Version:     canonical(migration.ToVersion),
		Timestamp:   time.Now(),
		Description: migration.Description,
		Hash:        hash,
		Author:      os.Getenv("USER"),
	}

	return vm.saveCurrentVersion(newVersion)
}

func (vm *VersionManager) applyChange(change MigrationChange) error {
	// Parse the path to determine file and key
	parts := strings.Split(change.Path, ":")
	if len(parts) != 2 {
		return fmt.Errorf("invalid change path: %s", change.Path)
	}

	filename := parts[0] + ".yaml"
	keyPath := parts[1]
	filepath := filepath.Join(vm.configDir, filename)

	// Read existing file
	var data map[string]interface{}
	if fileData, err := os.ReadFile(filepath); err == nil {
		if err := yaml.Unmarshal(fileData, &data); err != nil {
			return fmt.Errorf("failed to parse %s: %w", filename, err)
		}
	} else {
		data = make(map[string]interface{})
	}

	// Apply the change based on type
	switch change.Type {
	case "add":
		setNestedValue(data, keyPath, change.NewValue)
	case "remove":
		removeNestedValue(data, keyPath)
	case "modify":
		setNestedValue(data, keyPath, change.NewValue)
	case "rename":
		if oldValue := getNestedValue(data, keyPath); oldValue != nil {
			removeNestedValue(data, keyPath)
			if newPath, ok := change.NewValue.(string); ok {
				setNestedValue(data, newPath, oldValue)
			}
		}
	default:
		return fmt.Errorf("unknown change type: %s", change.Type)
	}

	// Write back the modified data
	yamlData, err := yaml.Marshal(data)
	if err != nil {
		return fmt.Errorf("failed to marshal data: %w", err)
	}

	return os.WriteFile(filepath, yamlData, 0600)
}

func (vm *VersionManager) detectChanges(fromVersion, toVersion string) ([]MigrationChange, error) {
	// This would compare two versions and auto-detect changes
	// Implementation would require access to both version states
	return []MigrationChange{}, nil
}

func (vm *VersionManager) saveMigration(migration *Migration) error {
	if err := os.MkdirAll(vm.migrationsDir, 0750); err != nil {
		return err
	}

	filename := fmt.Sprintf("%s_to_%s.json",
		strings.ReplaceAll(migration.FromVersion, ".", "_"),
		strings.ReplaceAll(migration.ToVersion, ".", "_"))

	filepath := filepath.Join(vm.migrationsDir, filename)

	data, err := json.MarshalIndent(migration, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(filepath, data, 0600)
}

// CompatibilityReport represents version compatibility analysis
type CompatibilityReport struct {
	CurrentVersion  string   `json:"current_version" yaml:"current_version"`
	TargetVersion   string   `json:"target_version" yaml:"target_version"`
	Compatible      bool     `json:"compatible" yaml:"compatible"`
	Issues          []string `json:"issues,omitempty" yaml:"issues,omitempty"`
	Warnings        []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	RequiredActions []string `json:"required_actions,omitempty" yaml:"required_actions,omitempty"`
}

// Helper functions for nested map operations

func getNestedValue(data map[string]interface{}, path string) interface{} {
	keys := strings.Split(path, ".")
	current := data

	for i, key := range keys {
		if i == len(keys)-1 {
			return current[key]
		}

		if next, ok := current[key].(map[string]interface{}); ok {
			current = next
		} else {
			return nil
		}
	}

	return nil
}

func setNestedValue(data map[string]interface{}, path string, value interface{}) {
	keys := strings.Split(path, ".")
	current := data

	for i, key := range keys {
		if i == len(keys)-1 {
			current[key] = value
			return
		}

		if _, ok := current[key]; !ok {
			current[key] = make(map[string]interface{})
		}

		if next, ok := current[key].(map[string]interface{}); ok {
			current = next
		}
	}
}

func removeNestedValue(data map[string]interface{}, path string) {
	keys := strings.Split(path, ".")
	current := data

	for i, key := range keys {
		if i == len(keys)-1 {
			delete(current, key)
			return
		}

		if next, ok := current[key].(map[string]interface{}); ok {
			current = next
		} else {
			return
		}
	}
}

// ListVersions returns all available versions sorted by timestamp
func (vm *VersionManager) ListVersions() ([]*VersionInfo, error) {
	history, err := vm.GetHistory()
	if err != nil {
		return nil, err
	}

	var versions []*VersionInfo
	if history.Current != nil {
		versions = append(versions, history.Current)
	}
	versions = append(versions, history.Previous...)

	// Sort by timestamp (newest first)
	sort.Slice(versions, func(i, j int) bool {
		return versions[i].Timestamp.After(versions[j].Timestamp)
	})

	return versions, nil
}

// ValidateVersionFormat validates that a version string follows semantic versioning
func (vm *VersionManager) ValidateVersionFormat(version string) error {
	if version == "" {
		return fmt.Errorf("version cannot be empty")
	}

	// Allow 'dev' as a special case for development versions
	if version == "dev" || version == "latest" {
		return nil
	}

	// Check for common version format mistakes
	if strings.HasPrefix(version, "v") {
		return fmt.Errorf("invalid version format '%s': version should not start with 'v' prefix (use %s instead)", version, strings.TrimPrefix(version, "v"))
	}

	if _, err := semver.NewVersion(version); err != nil {
		// Provide more helpful error messages for common mistakes
		if strings.Contains(version, "_") {
			return fmt.Errorf("invalid version format '%s': use hyphens instead of underscores (e.g., 1.0.0-beta.1)", version)
		}
		if !strings.Contains(version, ".") {
			return fmt.Errorf("invalid version format '%s': version must include major.minor.patch components (e.g., 1.0.0)", version)
		}
		if strings.Contains(version, " ") {
			return fmt.Errorf("invalid version format '%s': version cannot contain whitespace", version)
		}
		return fmt.Errorf("invalid version format '%s': must follow semantic versioning (e.g., 1.0.0, 2.1.3-beta.1)", version)
	}

	return nil
}

// RollbackToVersion rolls back to a specific version using backups
func (vm *VersionManager) RollbackToVersion(targetVersion string) error {
	// Validate target version format
	if err := vm.ValidateVersionFormat(targetVersion); err != nil {
		return err
	}

	// Find the version in history
	history, err := vm.GetHistory()
	if err != nil {
		return fmt.Errorf("failed to get history: %w", err)
	}

	var targetInfo *VersionInfo
	var olderPrevious []*VersionInfo
	if history.Current != nil && history.Current.Version == targetVersion {
		targetInfo = history.Current
		olderPrevious = history.Previous
	} else {
		for i, v := range history.Previous {
			if v.Version == targetVersion {
				targetInfo = v
				olderPrevious = history.Previous[i+1:]
				break
			}
		}
	}

	if targetInfo == nil {
		return fmt.Errorf("version %s not found in history. Use 'devex config version list' to see available versions", targetVersion)
	}

	// Restore from backup if available
	if targetInfo.BackupID != "" {
		backupManager := backup.NewBackupManager(vm.baseDir)
		if err := backupManager.RestoreBackup(targetInfo.BackupID, ""); err != nil {
			return fmt.Errorf("failed to restore from backup: %w", err)
		}
	} else {
		// Try migration path
		if err := vm.MigrateTo(targetVersion); err != nil {
			return fmt.Errorf("failed to migrate to version: %w", err)
		}
	}

	if olderPrevious == nil {
		olderPrevious = []*VersionInfo{}
	}
	// History lives in state outside the config backup, so update it explicitly.
	if err := vm.saveHistory(&VersionHistory{
		Current:  targetInfo,
		Previous: olderPrevious,
	}); err != nil {
		return fmt.Errorf("failed to update history: %w", err)
	}

	// Update current version
	return vm.saveCurrentVersion(targetInfo)
}
