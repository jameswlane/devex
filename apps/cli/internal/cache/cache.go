// Package cache provides comprehensive caching functionality for DevEx installations,
// downloads, and metadata with performance tracking and automatic cleanup.
package cache

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
)

// CacheManager handles all caching operations for DevEx
type CacheManager struct {
	baseDir        string
	downloadDir    string
	metadataDir    string
	installDir     string
	performanceDir string
	artifactDir    string
	indexFile      string
	settings       config.CrossPlatformSettings
}

// CacheEntry represents a cached item with metadata
type CacheEntry struct {
	Key        string            `json:"key"`
	Type       CacheType         `json:"type"`
	Path       string            `json:"path"`
	Size       int64             `json:"size"`
	Checksum   string            `json:"checksum"`
	CreatedAt  time.Time         `json:"created_at"`
	LastUsed   time.Time         `json:"last_used"`
	UsageCount int               `json:"usage_count"`
	Metadata   map[string]string `json:"metadata"`
	TTL        time.Duration     `json:"ttl,omitempty"`
	Compressed bool              `json:"compressed"`
	Verified   bool              `json:"verified"`
}

// CacheType defines the type of cached item
type CacheType string

const (
	CacheTypeDownload     CacheType = "download"
	CacheTypeInstallation CacheType = "installation"
	CacheTypeMetadata     CacheType = "metadata"
	CacheTypePerformance  CacheType = "performance"
	CacheTypeTemplate     CacheType = "template"
	CacheTypePackage      CacheType = "package"
)

// ValidCacheTypes lists the supported cache entry types in display order.
var ValidCacheTypes = []CacheType{
	CacheTypeDownload,
	CacheTypeInstallation,
	CacheTypeMetadata,
	CacheTypePerformance,
	CacheTypeTemplate,
	CacheTypePackage,
}

// ValidCacheTypeNames returns the supported cache type names in display order.
func ValidCacheTypeNames() []string {
	names := make([]string, len(ValidCacheTypes))
	for i, t := range ValidCacheTypes {
		names[i] = string(t)
	}
	return names
}

// ParseCacheType validates raw against ValidCacheTypes.
func ParseCacheType(raw string) (CacheType, error) {
	for _, t := range ValidCacheTypes {
		if string(t) == raw {
			return t, nil
		}
	}
	return "", fmt.Errorf("invalid cache type %q: valid types are %s", raw, strings.Join(ValidCacheTypeNames(), ", "))
}

// CacheIndex maintains an index of all cached items for fast lookup
type CacheIndex struct {
	Entries    map[string]*CacheEntry `json:"entries"`
	UpdatedAt  time.Time              `json:"updated_at"`
	Version    string                 `json:"version"`
	TotalSize  int64                  `json:"total_size"`
	TotalCount int                    `json:"total_count"`
}

// PerformanceMetrics tracks installation and download performance
type PerformanceMetrics struct {
	ApplicationName string        `json:"application_name"`
	InstallMethod   string        `json:"install_method"`
	Platform        string        `json:"platform"`
	DownloadTime    time.Duration `json:"download_time"`
	InstallTime     time.Duration `json:"install_time"`
	TotalTime       time.Duration `json:"total_time"`
	PackageSize     int64         `json:"package_size"`
	Success         bool          `json:"success"`
	ErrorMessage    string        `json:"error_message,omitempty"`
	Timestamp       time.Time     `json:"timestamp"`
	CacheHit        bool          `json:"cache_hit"`
	Retries         int           `json:"retries"`
}

// CacheConfig defines cache configuration options
type CacheConfig struct {
	MaxSize int64         `json:"max_size"` // Maximum cache size in bytes
	MaxAge  time.Duration `json:"max_age"`  // Maximum age for cache entries
}

// Default cache configuration
var DefaultCacheConfig = CacheConfig{
	MaxSize: 1 * 1024 * 1024 * 1024, // 1GB
	MaxAge:  30 * 24 * time.Hour,    // 30 days
}

// NewCacheManager opens the cache. Nothing is created until something is
// stored, so reading the cache leaves no files behind.
func NewCacheManager(settings config.CrossPlatformSettings) (*CacheManager, error) {
	// Use HomeDir to construct the devex config directory, similar to other managers
	baseDir := devexpaths.ForHome(settings.HomeDir).Cache

	return &CacheManager{
		baseDir:        baseDir,
		downloadDir:    filepath.Join(baseDir, "downloads"),
		metadataDir:    filepath.Join(baseDir, "metadata"),
		installDir:     filepath.Join(baseDir, "installations"),
		performanceDir: filepath.Join(baseDir, "performance"),
		// The plugin SDK keeps verified download artifacts here, one file
		// per SHA-256. Pin records live under the state directory instead.
		artifactDir: filepath.Join(baseDir, "artifacts"),
		indexFile:   filepath.Join(baseDir, "index.json"),
		settings:    settings,
	}, nil
}

// GetCacheEntry retrieves a cache entry by key
func (cm *CacheManager) GetCacheEntry(key string) (*CacheEntry, error) {
	index, err := cm.loadIndex()
	if err != nil {
		return nil, fmt.Errorf("failed to load cache index: %w", err)
	}

	entry, exists := index.Entries[key]
	if !exists {
		files, err := cm.unindexedEntries()
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			if file.Key == key {
				return file, nil
			}
		}
		return nil, nil
	}

	// Check if entry has expired
	if entry.TTL > 0 && time.Since(entry.CreatedAt) > entry.TTL {
		// Entry has expired, remove it
		if err := cm.RemoveCacheEntry(key); err != nil {
			return nil, fmt.Errorf("failed to remove expired cache entry: %w", err)
		}
		return nil, nil
	}

	// Update last used timestamp
	entry.LastUsed = time.Now()
	entry.UsageCount++

	if err := cm.updateCacheEntry(key, entry); err != nil {
		return nil, fmt.Errorf("failed to update cache entry usage: %w", err)
	}

	return entry, nil
}

// SetCacheEntry stores a cache entry
func (cm *CacheManager) SetCacheEntry(key string, cacheType CacheType, sourcePath string, metadata map[string]string, ttl time.Duration) (*CacheEntry, error) {
	// Generate cache path based on type and key
	cachePath, err := cm.generateCachePath(cacheType, key)
	if err != nil {
		return nil, fmt.Errorf("failed to generate cache path: %w", err)
	}

	// Copy file to cache location
	if err := cm.copyToCache(sourcePath, cachePath); err != nil {
		return nil, fmt.Errorf("failed to copy file to cache: %w", err)
	}

	// Calculate file info
	fileInfo, err := os.Stat(cachePath)
	if err != nil {
		return nil, fmt.Errorf("failed to get cached file info: %w", err)
	}

	// Calculate checksum
	checksum, err := cm.calculateChecksum(cachePath)
	if err != nil {
		return nil, fmt.Errorf("failed to calculate checksum: %w", err)
	}

	// Create cache entry
	entry := &CacheEntry{
		Key:        key,
		Type:       cacheType,
		Path:       cachePath,
		Size:       fileInfo.Size(),
		Checksum:   checksum,
		CreatedAt:  time.Now(),
		LastUsed:   time.Now(),
		UsageCount: 1,
		Metadata:   metadata,
		TTL:        ttl,
		Compressed: false,
		Verified:   true,
	}

	// Store in index
	if err := cm.updateCacheEntry(key, entry); err != nil {
		return nil, fmt.Errorf("failed to update cache index: %w", err)
	}

	return entry, nil
}

// RemoveCacheEntry removes a cache entry and its associated files.
func (cm *CacheManager) RemoveCacheEntry(key string) error {
	_, err := cm.DeleteCacheEntry(key)
	return err
}

// DeleteCacheEntry removes a cache entry (including expired entries) and its
// associated files without recording a use, reporting whether anything existed.
func (cm *CacheManager) DeleteCacheEntry(key string) (bool, error) {
	index, err := cm.loadIndex()
	if err != nil {
		return false, fmt.Errorf("failed to load cache index: %w", err)
	}

	entry, exists := index.Entries[key]
	if !exists {
		files, err := cm.unindexedEntries()
		if err != nil {
			return false, err
		}
		removed := false
		for _, file := range files {
			if file.Key != key {
				continue
			}
			if err := removeCachedFile(file.Path); err != nil {
				return false, err
			}
			removed = true
		}
		return removed, nil
	}

	// Remove the cached file
	if err := removeCachedFile(entry.Path); err != nil {
		return false, err
	}

	// Remove from index
	delete(index.Entries, key)
	index.UpdatedAt = time.Now()
	index.TotalCount = len(index.Entries)

	// Recalculate total size
	var totalSize int64
	for _, e := range index.Entries {
		totalSize += e.Size
	}
	index.TotalSize = totalSize

	if err := cm.saveIndex(index); err != nil {
		return false, err
	}
	return true, nil
}

func removeCachedFile(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove cached file: %w", err)
	}
	return nil
}

// allEntries returns the indexed entries and the files the index doesn't know.
func (cm *CacheManager) allEntries() ([]*CacheEntry, *CacheIndex, error) {
	index, err := cm.loadIndex()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load cache index: %w", err)
	}
	entries, err := cm.unindexedEntries()
	if err != nil {
		return nil, nil, err
	}
	for key, entry := range index.Entries {
		entry.Key = key
		entries = append(entries, entry)
	}
	return entries, index, nil
}

// unindexedEntries describes the files ClearCache deletes that are written
// without an index entry: the SDK's artifacts, which are downloads, and the
// performance metrics. Their uses aren't recorded, so UsageCount is 0 and
// LastUsed is when the file was stored.
func (cm *CacheManager) unindexedEntries() ([]*CacheEntry, error) {
	var entries []*CacheEntry
	add := func(cacheType CacheType, paths []string) error {
		for _, path := range paths {
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue // removed since it was listed
			}
			if err != nil {
				return fmt.Errorf("failed to read cached file: %w", err)
			}
			entry := &CacheEntry{
				Key: filepath.Base(path), Type: cacheType, Path: path, Size: info.Size(),
				CreatedAt: info.ModTime(), LastUsed: info.ModTime(),
			}
			if cacheType == CacheTypeDownload && !strings.HasPrefix(entry.Key, ".") {
				entry.Checksum = entry.Key
			}
			entries = append(entries, entry)
		}
		return nil
	}

	for _, dir := range cm.artifactDirs() {
		artifacts, err := cachedArtifacts(dir)
		if err != nil {
			return nil, fmt.Errorf("failed to read artifact cache %s: %w", dir, err)
		}
		if err := add(CacheTypeDownload, artifacts); err != nil {
			return nil, err
		}
	}
	metrics, err := cm.metricFiles()
	if err != nil {
		return nil, err
	}
	if err := add(CacheTypePerformance, metrics); err != nil {
		return nil, err
	}
	return entries, nil
}

// metricFileName matches the names RecordPerformanceMetrics uses. Other files
// in the directory aren't metrics.
var metricFileName = regexp.MustCompile(`_-?[0-9]+\.json$`)

func (cm *CacheManager) metricFiles() ([]string, error) {
	entries, err := os.ReadDir(cm.performanceDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to find performance metric files: %w", err)
	}
	var files []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && metricFileName.MatchString(entry.Name()) {
			files = append(files, filepath.Join(cm.performanceDir, entry.Name()))
		}
	}
	return files, nil
}

// artifactDirs lists the artifact caches this process manages: the user's, and
// the root-owned one when running as root.
func (cm *CacheManager) artifactDirs() []string {
	if runningAsRoot() && !sameFile(cm.artifactDir, systemArtifactDir) {
		return []string{cm.artifactDir, systemArtifactDir}
	}
	return []string{cm.artifactDir}
}

func sameFile(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

// ListCacheEntries returns all cache entries, optionally filtered by type
func (cm *CacheManager) ListCacheEntries(cacheType *CacheType) ([]*CacheEntry, error) {
	if cacheType != nil {
		if _, err := ParseCacheType(string(*cacheType)); err != nil {
			return nil, err
		}
	}
	all, _, err := cm.allEntries()
	if err != nil {
		return nil, err
	}

	entries := make([]*CacheEntry, 0, len(all))
	for _, entry := range all {
		if cacheType == nil || entry.Type == *cacheType {
			entries = append(entries, entry)
		}
	}

	// Sort by last used (most recent first)
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].LastUsed.Equal(entries[j].LastUsed) {
			return entries[i].LastUsed.After(entries[j].LastUsed)
		}
		return entries[i].Key < entries[j].Key
	})

	return entries, nil
}

// cachedArtifactName matches the files the plugin SDK keeps in the artifact
// cache: one per SHA-256 digest, plus temporary files left by an interrupted
// store.
var cachedArtifactName = regexp.MustCompile(`^([0-9a-f]{64}|\.artifact-.*)$`)

// DefaultSystemArtifactDir is where a provider running as root keeps its
// artifacts. It must match systemArtifactCacheDir in the plugin SDK, which does
// not export it; a spec compares the two. Pin records are in /var/lib/devex.
const DefaultSystemArtifactDir = "/var/cache/devex/artifacts"

var systemArtifactDir = DefaultSystemArtifactDir

// runningAsRoot reports whether this process is root on Unix.
var runningAsRoot = func() bool { return os.Geteuid() == 0 }

// SetSystemArtifactsForTest points the root-owned artifact cache at dir,
// overrides the root check, and returns a function that restores both.
func SetSystemArtifactsForTest(dir string, root bool) func() {
	oldDir, oldRoot := systemArtifactDir, runningAsRoot
	systemArtifactDir, runningAsRoot = dir, func() bool { return root }
	return func() { systemArtifactDir, runningAsRoot = oldDir, oldRoot }
}

// SystemArtifactDir is the root-owned artifact cache on this machine.
func SystemArtifactDir() string { return systemArtifactDir }

// UnclearedSystemArtifacts returns the root-owned artifact cache when
// ClearCache and the statistics leave it out because this process is not root, and "" when it
// is empty or missing. The directory is normally closed to other users, so one
// that cannot be read counts as holding artifacts.
func UnclearedSystemArtifacts() string {
	if runningAsRoot() {
		return ""
	}
	artifacts, err := cachedArtifacts(systemArtifactDir)
	if len(artifacts) > 0 || errors.Is(err, os.ErrPermission) {
		return systemArtifactDir
	}
	return ""
}

// CheckRecursiveDelete returns an error when dir is, or contains, one of DevEx's
// config, data, state and cache directories. The DEVEX_*_DIR overrides can put
// one inside a directory DevEx replaces or empties, and deleting that directory
// would take the database, run history, artifact pins or backups with it.
func CheckRecursiveDelete(home, dir string) error {
	target, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dirs := devexpaths.ForHome(home)
	for _, own := range []struct{ kind, path string }{
		{"config", dirs.Config}, {"data", dirs.Data}, {"state", dirs.State}, {"cache", dirs.Cache},
	} {
		resolved, err := filepath.EvalSymlinks(own.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		// The path as written matters too: dir can hold a link it goes through.
		if isAtOrAbove(target, own.path) || isAtOrAbove(target, resolved) {
			return fmt.Errorf("refusing to delete %s: it holds DevEx's %s directory %s (DEVEX_%s_DIR)", dir, own.kind, own.path, strings.ToUpper(own.kind))
		}
	}
	return nil
}

// isAtOrAbove reports whether target is path or one of its parents. It compares
// files, not names, which can differ in case or by a link.
func isAtOrAbove(target os.FileInfo, path string) bool {
	for {
		if info, err := os.Stat(path); err == nil && os.SameFile(info, target) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// ClearCache removes all cache entries and files, including the SDK artifact
// cache and, when running as root, the root-owned one. Artifact pin records
// under the state directories are kept, since upgrades compare against them.
func (cm *CacheManager) ClearCache() error {
	dirs := []string{
		cm.downloadDir,
		cm.metadataDir,
		cm.installDir,
		cm.performanceDir,
	}
	// Check them all before deleting anything.
	for _, dir := range dirs {
		if err := CheckRecursiveDelete(cm.settings.HomeDir, dir); err != nil {
			return err
		}
	}

	for _, dir := range cm.artifactDirs() {
		if err := clearArtifacts(dir); err != nil {
			return err
		}
	}

	// Remove all cache directories
	for _, dir := range dirs {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("failed to remove cache directory %s: %w", dir, err)
		}
	}

	// Reset index
	index := &CacheIndex{
		Entries:   make(map[string]*CacheEntry),
		UpdatedAt: time.Now(),
		Version:   "1.0.0",
	}

	return cm.saveIndex(index)
}

// clearArtifacts deletes only the cached artifact files in dir. Cache and state
// can be one directory (the Windows default, or equal DEVEX_CACHE_DIR and
// DEVEX_STATE_DIR), where the per-plugin pin record folders share this
// directory, so it is never removed recursively.
func clearArtifacts(dir string) error {
	artifacts, err := cachedArtifacts(dir)
	if err != nil {
		return fmt.Errorf("failed to read artifact cache %s: %w", dir, err)
	}
	for _, path := range artifacts {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("failed to remove cached artifact %s: %w", path, err)
		}
	}
	return nil
}

// cachedArtifacts lists the artifact files in dir; a missing dir has none.
func cachedArtifacts(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var artifacts []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && cachedArtifactName.MatchString(entry.Name()) {
			artifacts = append(artifacts, filepath.Join(dir, entry.Name()))
		}
	}
	return artifacts, nil
}

// CleanupCandidate is an entry a cleanup removes, and why.
type CleanupCandidate struct {
	Key    string
	Entry  *CacheEntry
	Reason string
}

// PlanCleanup selects the entries CleanupExpiredEntries removes: those past
// their own TTL or the maximum age, then the least used ones until the rest fits
// the maximum size. Performance metrics are a record, not a copy of something
// that can be downloaded again, so only ClearCache removes them. It changes
// nothing.
func (cm *CacheManager) PlanCleanup(config CacheConfig) ([]CleanupCandidate, error) {
	entries, _, err := cm.allEntries()
	if err != nil {
		return nil, err
	}

	// Sort by usage count, then by last use (oldest first). The key and path
	// settle ties, so a preview and the run after it select the same entries.
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.UsageCount != b.UsageCount {
			return a.UsageCount < b.UsageCount
		}
		if !a.LastUsed.Equal(b.LastUsed) {
			return a.LastUsed.Before(b.LastUsed)
		}
		if a.Key != b.Key {
			return a.Key < b.Key
		}
		return a.Path < b.Path
	})

	now := time.Now()
	var candidates []CleanupCandidate
	var kept []*CacheEntry
	var keptSize int64
	for _, entry := range entries {
		age := now.Sub(entry.CreatedAt)
		// An install may still be writing this one and rename it when done.
		unfinished := strings.HasPrefix(entry.Key, ".artifact-") && age < time.Hour
		if unfinished || entry.Type == CacheTypePerformance {
			keptSize += entry.Size // never removed, but it counts toward the limit
			continue
		}
		switch {
		case entry.TTL > 0 && age > entry.TTL:
			candidates = append(candidates, CleanupCandidate{Key: entry.Key, Entry: entry, Reason: "expired"})
		case config.MaxAge > 0 && age > config.MaxAge:
			candidates = append(candidates, CleanupCandidate{Key: entry.Key, Entry: entry, Reason: "over max age"})
		default:
			kept = append(kept, entry)
			keptSize += entry.Size
		}
	}

	for _, entry := range kept {
		if config.MaxSize <= 0 || keptSize <= config.MaxSize {
			break
		}
		candidates = append(candidates, CleanupCandidate{Key: entry.Key, Entry: entry, Reason: "over max size"})
		keptSize -= entry.Size
	}
	return candidates, nil
}

// CleanupExpiredEntries removes the entries PlanCleanup selects.
func (cm *CacheManager) CleanupExpiredEntries(config CacheConfig) error {
	candidates, err := cm.PlanCleanup(config)
	if err != nil {
		return err
	}
	for _, candidate := range candidates {
		if err := cm.removeCandidate(candidate); err != nil {
			return fmt.Errorf("failed to remove cache entry %s: %w", candidate.Key, err)
		}
	}
	return nil
}

// removeCandidate removes just the planned file. As root, the user's and the
// system cache can hold the same artifact, and only one may be due.
func (cm *CacheManager) removeCandidate(candidate CleanupCandidate) error {
	index, err := cm.loadIndex()
	if err != nil {
		return fmt.Errorf("failed to load cache index: %w", err)
	}
	// A download can have the same key as an indexed entry.
	if entry, indexed := index.Entries[candidate.Key]; indexed && entry.Path == candidate.Entry.Path {
		return cm.RemoveCacheEntry(candidate.Key)
	}
	return removeCachedFile(candidate.Entry.Path)
}

func metricFilePrefix(applicationName string) string {
	return strings.ReplaceAll(applicationName, "/", "_") + "_"
}

// RecordPerformanceMetrics stores performance metrics for installations
func (cm *CacheManager) RecordPerformanceMetrics(metrics *PerformanceMetrics) error {
	metricsFile := filepath.Join(cm.performanceDir, fmt.Sprintf("%s%d.json",
		metricFilePrefix(metrics.ApplicationName), metrics.Timestamp.Unix()))

	data, err := json.MarshalIndent(metrics, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal performance metrics: %w", err)
	}
	if err := homeowner.MkdirAll(cm.performanceDir, 0750); err != nil {
		return fmt.Errorf("failed to create cache directory %s: %w", cm.performanceDir, err)
	}

	return os.WriteFile(metricsFile, data, 0600)
}

// GetPerformanceMetrics returns the metrics recorded for one application, or
// for every application when the name is empty, most recent first.
func (cm *CacheManager) GetPerformanceMetrics(applicationName string, limit int) ([]*PerformanceMetrics, error) {
	files, err := cm.metricFiles()
	if err != nil {
		return nil, err
	}

	prefix := ""
	if applicationName != "" {
		prefix = metricFilePrefix(applicationName)
	}
	metrics := make([]*PerformanceMetrics, 0, len(files))
	for _, file := range files {
		if !strings.HasPrefix(filepath.Base(file), prefix) {
			continue
		}
		data, err := os.ReadFile(file)
		if err != nil {
			continue // Skip files that can't be read
		}

		var metric PerformanceMetrics
		if err := json.Unmarshal(data, &metric); err != nil {
			continue // Skip invalid files
		}
		// "docker_" is also the prefix of the files of "docker_compose".
		if applicationName != "" && metric.ApplicationName != applicationName {
			continue
		}

		metrics = append(metrics, &metric)
	}

	// Sort by timestamp (most recent first)
	sort.Slice(metrics, func(i, j int) bool {
		return metrics[i].Timestamp.After(metrics[j].Timestamp)
	})

	// Apply limit
	if limit > 0 && len(metrics) > limit {
		metrics = metrics[:limit]
	}

	return metrics, nil
}

// GetCacheStats returns cache statistics
func (cm *CacheManager) GetCacheStats() (*CacheStats, error) {
	entries, index, err := cm.allEntries()
	if err != nil {
		return nil, err
	}

	stats := &CacheStats{
		TotalEntries: len(entries),
		LastUpdated:  index.UpdatedAt,
		TypeStats:    make(map[CacheType]TypeStats),
	}

	// Calculate stats by type
	for _, entry := range entries {
		stats.TotalSize += entry.Size
		if entry.CreatedAt.After(stats.LastUpdated) {
			stats.LastUpdated = entry.CreatedAt
		}
		typeStats := stats.TypeStats[entry.Type]
		typeStats.Count++
		typeStats.Size += entry.Size
		if typeStats.MostRecent.IsZero() || entry.LastUsed.After(typeStats.MostRecent) {
			typeStats.MostRecent = entry.LastUsed
		}
		if typeStats.LeastRecent.IsZero() || entry.LastUsed.Before(typeStats.LeastRecent) {
			typeStats.LeastRecent = entry.LastUsed
		}
		stats.TypeStats[entry.Type] = typeStats
	}

	return stats, nil
}

// CacheStats represents cache statistics
type CacheStats struct {
	TotalEntries int                     `json:"total_entries"`
	TotalSize    int64                   `json:"total_size"`
	LastUpdated  time.Time               `json:"last_updated"`
	TypeStats    map[CacheType]TypeStats `json:"type_stats"`
}

// TypeStats represents statistics for a specific cache type
type TypeStats struct {
	Count       int       `json:"count"`
	Size        int64     `json:"size"`
	MostRecent  time.Time `json:"most_recent"`
	LeastRecent time.Time `json:"least_recent"`
}

// Helper methods

func (cm *CacheManager) loadIndex() (*CacheIndex, error) {
	data, err := os.ReadFile(cm.indexFile)
	if err != nil {
		if os.IsNotExist(err) {
			return &CacheIndex{
				Entries: make(map[string]*CacheEntry),
				Version: "1.0.0",
			}, nil
		}
		return nil, err
	}

	var index CacheIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, err
	}

	return &index, nil
}

func (cm *CacheManager) saveIndex(index *CacheIndex) error {
	index.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	if err := homeowner.MkdirAll(cm.baseDir, 0750); err != nil {
		return fmt.Errorf("failed to create cache directory %s: %w", cm.baseDir, err)
	}

	return os.WriteFile(cm.indexFile, data, 0600)
}

func (cm *CacheManager) updateCacheEntry(key string, entry *CacheEntry) error {
	index, err := cm.loadIndex()
	if err != nil {
		return err
	}

	index.Entries[key] = entry
	index.TotalCount = len(index.Entries)

	// Recalculate total size
	var totalSize int64
	for _, e := range index.Entries {
		totalSize += e.Size
	}
	index.TotalSize = totalSize

	return cm.saveIndex(index)
}

func (cm *CacheManager) generateCachePath(cacheType CacheType, key string) (string, error) {
	// Sanitize key for filesystem
	sanitizedKey := strings.ReplaceAll(key, "/", "_")
	sanitizedKey = strings.ReplaceAll(sanitizedKey, ":", "_")

	var dir string
	switch cacheType {
	case CacheTypeDownload:
		dir = cm.downloadDir
	case CacheTypeInstallation:
		dir = cm.installDir
	case CacheTypeMetadata:
		dir = cm.metadataDir
	case CacheTypeTemplate:
		dir = cm.metadataDir
	case CacheTypePackage:
		dir = cm.downloadDir
	default:
		dir = cm.metadataDir
	}

	return filepath.Join(dir, sanitizedKey), nil
}

func (cm *CacheManager) copyToCache(sourcePath, cachePath string) error {
	sourceFile, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer sourceFile.Close()

	// Ensure cache directory exists
	if err := homeowner.MkdirAll(filepath.Dir(cachePath), 0750); err != nil {
		return err
	}

	cacheFile, err := os.Create(cachePath)
	if err != nil {
		return err
	}
	defer cacheFile.Close()

	_, err = io.Copy(cacheFile, sourceFile)
	return err
}

func (cm *CacheManager) calculateChecksum(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}

	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}
