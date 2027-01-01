// Package commands provides cache management CLI commands
package commands

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/cache"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// NewCacheCmd creates the cache management command
func NewCacheCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cache",
		Short: "Manage DevEx installation and download cache",
		Long: `Manage the DevEx cache system for installations, downloads, and metadata.
The cache improves performance by storing frequently used packages and providing
metrics for installation times and download sizes.`,
		Example: `  # Show cache statistics
  devex cache stats

  # List all cached items
  devex cache list

  # List cached downloads only
  devex cache list --type=download

  # Clear all cached items
  devex cache clear

  # Also clear downloads kept by system-wide installs
  sudo devex cache clear

  # Remove specific cached item
  devex cache remove node-18.18.2

  # Show performance metrics for every application, or for one
  devex cache metrics
  devex cache metrics docker

  # Cleanup expired and least used items
  devex cache cleanup`,
	}

	// Add subcommands
	cmd.AddCommand(newCacheStatsCmd(repo, settings))
	cmd.AddCommand(newCacheListCmd(repo, settings))
	cmd.AddCommand(newCacheClearCmd(repo, settings))
	cmd.AddCommand(newCacheRemoveCmd(repo, settings))
	cmd.AddCommand(newCacheMetricsCmd(repo, settings))
	cmd.AddCommand(newCacheCleanupCmd(repo, settings))
	cmd.AddCommand(newCacheConfigCmd(repo, settings))

	return cmd
}

// newCacheStatsCmd creates the cache stats command
func newCacheStatsCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	return &cobra.Command{
		Use:   "stats",
		Short: "Show cache statistics and usage information",
		Long: `Display statistics about the DevEx cache: size, entries, and a breakdown by type.
Downloads that system-wide installs keep as root are counted only with sudo.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cacheManager, err := cache.NewCacheManager(settings)
			if err != nil {
				return fmt.Errorf("failed to initialize cache manager: %w", err)
			}

			stats, err := cacheManager.GetCacheStats()
			if err != nil {
				return fmt.Errorf("failed to get cache statistics: %w", err)
			}

			fmt.Printf("DevEx Cache Statistics\n")
			fmt.Printf("=====================\n\n")
			fmt.Printf("Total Entries: %d\n", stats.TotalEntries)
			fmt.Printf("Total Size: %s\n", formatBytes(stats.TotalSize))
			lastUpdated := "never"
			if !stats.LastUpdated.IsZero() {
				lastUpdated = stats.LastUpdated.Format("2006-01-02 15:04:05")
			}
			fmt.Printf("Last Updated: %s\n\n", lastUpdated)

			if len(stats.TypeStats) > 0 {
				fmt.Printf("Breakdown by Type:\n")
				fmt.Printf("==================\n")

				w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "TYPE\tCOUNT\tSIZE\tMOST RECENT\tLEAST RECENT")
				fmt.Fprintln(w, "----\t-----\t----\t-----------\t------------")

				for _, cacheType := range slices.Sorted(maps.Keys(stats.TypeStats)) {
					typeStats := stats.TypeStats[cacheType]
					mostRecent := "N/A"
					if !typeStats.MostRecent.IsZero() {
						mostRecent = typeStats.MostRecent.Format("2006-01-02 15:04")
					}
					leastRecent := "N/A"
					if !typeStats.LeastRecent.IsZero() {
						leastRecent = typeStats.LeastRecent.Format("2006-01-02 15:04")
					}

					fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n",
						string(cacheType),
						typeStats.Count,
						formatBytes(typeStats.Size),
						mostRecent,
						leastRecent,
					)
				}
				_ = w.Flush()
			}

			noteSystemArtifacts("counted", "stats", "count")
			return nil
		},
	}
}

// noteSystemArtifacts says how to include the downloads of system-wide installs
// when there may be some this user can't see.
func noteSystemArtifacts(done, subcommand, action string) {
	if dir := cache.UnclearedSystemArtifacts(); dir != "" {
		fmt.Printf("Downloads from system-wide installs in %s were not %s. Run 'sudo devex cache %s' to %s them.\n", dir, done, subcommand, action)
	}
}

// newCacheListCmd creates the cache list command
func newCacheListCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var cacheTypeFilter string
	var verbose bool

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List cached items with details",
		Long: `Display a list of all cached items with size, usage, and metadata information.
DevEx doesn't record the uses of verified downloads and performance metrics, so
their usage is "-" and "last used" is when they were stored. Downloads that
system-wide installs keep as root are listed only with sudo.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			var typeFilter *cache.CacheType
			if cmd.Flags().Changed("type") {
				ct, err := cache.ParseCacheType(cacheTypeFilter)
				if err != nil {
					return err
				}
				typeFilter = &ct
			}

			cacheManager, err := cache.NewCacheManager(settings)
			if err != nil {
				return fmt.Errorf("failed to initialize cache manager: %w", err)
			}

			entries, err := cacheManager.ListCacheEntries(typeFilter)
			if err != nil {
				return fmt.Errorf("failed to list cache entries: %w", err)
			}

			if len(entries) == 0 {
				fmt.Println("No cached items found.")
				noteSystemArtifacts("listed", "list", "list")
				return nil
			}

			w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			if verbose {
				fmt.Fprintln(w, "KEY\tTYPE\tSIZE\tUSAGE\tLAST USED\tCREATED\tCHECKSUM")
				fmt.Fprintln(w, "---\t----\t----\t-----\t---------\t-------\t--------")
			} else {
				fmt.Fprintln(w, "KEY\tTYPE\tSIZE\tUSAGE\tLAST USED")
				fmt.Fprintln(w, "---\t----\t----\t-----\t---------")
			}

			for _, entry := range entries {
				usage, checksum := "-", "-"
				if entry.UsageCount > 0 {
					usage = strconv.Itoa(entry.UsageCount)
				}
				if entry.Checksum != "" {
					checksum = fmt.Sprintf("%.8s...", entry.Checksum)
				}
				if verbose {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
						entry.Key,
						string(entry.Type),
						formatBytes(entry.Size),
						usage,
						entry.LastUsed.Format("2006-01-02 15:04"),
						entry.CreatedAt.Format("2006-01-02 15:04"),
						checksum,
					)
				} else {
					fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
						entry.Key,
						string(entry.Type),
						formatBytes(entry.Size),
						usage,
						entry.LastUsed.Format("2006-01-02 15:04"),
					)
				}
			}
			_ = w.Flush()
			noteSystemArtifacts("listed", "list", "list")

			return nil
		},
	}

	validTypes := cache.ValidCacheTypeNames()
	cmd.Flags().StringVar(&cacheTypeFilter, "type", "", fmt.Sprintf("Filter by cache type (%s)", strings.Join(validTypes, ", ")))
	_ = cmd.RegisterFlagCompletionFunc("type", func(_ *cobra.Command, _ []string, _ string) ([]string, cobra.ShellCompDirective) {
		return cache.ValidCacheTypeNames(), cobra.ShellCompDirectiveNoFileComp
	})
	cmd.Flags().BoolVarP(&verbose, "verbose", "v", false, "Show detailed information including checksums and creation times")

	return cmd
}

// newCacheClearCmd creates the cache clear command
func newCacheClearCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "clear",
		Short: "Clear all cached items",
		Long: `Remove all cached items and free up disk space. This action cannot be undone.

System-wide installs run as root and keep their downloads in
/var/cache/devex/artifacts. Run "sudo devex cache clear" to clear those too.
Until the next install, a .deb upgrade that fails partway then has no copy of
the previous version to go back to. Records of what is installed are kept.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if dryRunRequested() {
				return previewCacheClear(settings)
			}
			if !force {
				confirmed, err := askToConfirm(cmd.Context(), "This will remove all cached items. Are you sure? (y/N): ", "--force")
				if err != nil {
					return err
				}
				if !confirmed {
					fmt.Println("Cache clear cancelled.")
					return nil
				}
			}

			cacheManager, err := cache.NewCacheManager(settings)
			if err != nil {
				return fmt.Errorf("failed to initialize cache manager: %w", err)
			}

			if err := cacheManager.ClearCache(); err != nil {
				return fmt.Errorf("failed to clear cache: %w", err)
			}

			fmt.Println("Cache cleared successfully.")
			noteSystemArtifacts("cleared", "clear", "clear")
			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force clear without confirmation")

	return cmd
}

func previewCacheClear(settings config.CrossPlatformSettings) error {
	cacheManager, err := cache.NewCacheManager(settings)
	if err != nil {
		return fmt.Errorf("failed to initialize cache manager: %w", err)
	}
	files, err := cacheManager.PreviewClear()
	if err != nil {
		return fmt.Errorf("failed to clear cache: %w", err)
	}
	if len(files) == 0 {
		fmt.Println("The cache is empty.")
	}
	printFileList(os.Stdout, "Would delete", files)
	noteSystemArtifacts("checked", "clear", "clear")
	return nil
}

// newCacheRemoveCmd creates the cache remove command
func newCacheRemoveCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	return &cobra.Command{
		Use:   "remove <key>",
		Short: "Remove specific cached item",
		Long:  "Remove a specific cached item by its key.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			key := args[0]

			cacheManager, err := cache.NewCacheManager(settings)
			if err != nil {
				return fmt.Errorf("failed to initialize cache manager: %w", err)
			}

			if dryRunRequested() {
				entries, err := cacheManager.ListCacheEntries(nil)
				if err != nil {
					return fmt.Errorf("failed to read the cache: %w", err)
				}
				for _, entry := range entries {
					if entry.Key == key {
						fmt.Printf("Would remove cache entry '%s' (%s).\n", key, formatBytes(entry.Size))
						return nil
					}
				}
				fmt.Printf("Cache entry '%s' not found.\n", key)
				noteSystemArtifacts("checked", "remove", "remove")
				return nil
			}

			removed, err := cacheManager.DeleteCacheEntry(key)
			if err != nil {
				return fmt.Errorf("failed to remove cache entry: %w", err)
			}

			if !removed {
				fmt.Printf("Cache entry '%s' not found.\n", key)
				noteSystemArtifacts("checked", "remove", "remove")
				return nil
			}

			fmt.Printf("Cache entry '%s' removed successfully.\n", key)
			return nil
		},
	}
}

// newCacheMetricsCmd creates the cache metrics command
func newCacheMetricsCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var limit int

	cmd := &cobra.Command{
		Use:   "metrics [application]",
		Short: "Show performance metrics for installations",
		Long: `Display how long recorded installations took and whether they succeeded, most
recent first. Without an application name, every application is listed.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if limit <= 0 {
				return fmt.Errorf("invalid limit %d: must be greater than 0", limit)
			}
			var applicationName string
			if len(args) > 0 {
				applicationName = args[0]
			}

			return runCacheMetrics(settings, applicationName, limit)
		},
	}

	cmd.Flags().IntVarP(&limit, "limit", "l", 20, "Limit number of metrics to display")
	addNoTUIFlag(cmd)

	return cmd
}

// newCacheCleanupCmd creates the cache cleanup command
func newCacheCleanupCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	var maxSize string
	var maxAge string
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Clean up expired and least used cache entries",
		Long: `Remove expired cache entries and least recently used items to free up space.
Performance metrics are kept. A .deb upgrade that fails partway can't go back to
the previous version once the cleanup has removed its download.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runCacheCleanup(settings, maxSize, maxAge, dryRun)
		},
	}

	cmd.Flags().StringVar(&maxSize, "max-size", "", "Maximum cache size (e.g., 1GB, 500MB)")
	cmd.Flags().StringVar(&maxAge, "max-age", "", "Maximum age for cache entries (e.g., 30d, 7d, 24h)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be cleaned up without actually doing it")
	addNoTUIFlag(cmd)

	return cmd
}

// newCacheConfigCmd creates the cache config command
func newCacheConfigCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Show cache configuration",
		Long:  "Display current cache configuration and directory locations.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			config := cache.DefaultCacheConfig

			// Construct cache directory path similar to other managers
			cacheDir := devexpaths.ForHome(settings.HomeDir).Cache

			fmt.Printf("DevEx Cache Configuration\n")
			fmt.Printf("========================\n\n")
			fmt.Printf("Cache Directory: %s\n", cacheDir)
			fmt.Printf("Max Size: %s\n", formatBytes(config.MaxSize))
			fmt.Printf("Max Age: %s\n", formatCacheAge(config.MaxAge))

			fmt.Printf("\nCache Directories:\n")
			fmt.Printf("- Downloads: %s\n", filepath.Join(cacheDir, "downloads"))
			fmt.Printf("- Verified downloads: %s\n", filepath.Join(cacheDir, "artifacts"))
			if runtime.GOOS != "windows" {
				fmt.Printf("- Verified downloads of system-wide installs: %s\n", cache.SystemArtifactDir())
			}
			fmt.Printf("- Metadata: %s\n", filepath.Join(cacheDir, "metadata"))
			fmt.Printf("- Installations: %s\n", filepath.Join(cacheDir, "installations"))
			fmt.Printf("- Performance: %s\n", filepath.Join(cacheDir, "performance"))

			return nil
		},
	}
}

// Helper functions

func formatCacheAge(age time.Duration) string {
	if age > 0 && age%(24*time.Hour) == 0 {
		return fmt.Sprintf("%dd (%s)", age/(24*time.Hour), age)
	}
	return age.String()
}

func parseSize(sizeStr string) (int64, error) {
	sizeStr = strings.ToUpper(strings.TrimSpace(sizeStr))

	var multiplier int64 = 1
	var numStr string

	switch {
	case strings.HasSuffix(sizeStr, "GB"):
		multiplier = 1024 * 1024 * 1024
		numStr = sizeStr[:len(sizeStr)-2]
	case strings.HasSuffix(sizeStr, "MB"):
		multiplier = 1024 * 1024
		numStr = sizeStr[:len(sizeStr)-2]
	case strings.HasSuffix(sizeStr, "KB"):
		multiplier = 1024
		numStr = sizeStr[:len(sizeStr)-2]
	case strings.HasSuffix(sizeStr, "B"):
		multiplier = 1
		numStr = sizeStr[:len(sizeStr)-1]
	default:
		numStr = sizeStr
	}

	num, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(num) || math.IsInf(num, 0) || num <= 0 {
		return 0, fmt.Errorf("invalid size format: %s (must be greater than 0)", sizeStr)
	}

	bytes := int64(num * float64(multiplier))
	if bytes <= 0 {
		return 0, fmt.Errorf("invalid size format: %s (must be greater than 0)", sizeStr)
	}
	return bytes, nil
}

// parseAge reads a Go duration or a number of days, such as 30d.
func parseAge(age string) (time.Duration, error) {
	trimmed := strings.TrimSpace(age)
	if days, ok := strings.CutSuffix(trimmed, "d"); ok {
		number, err := strconv.ParseUint(days, 10, 16)
		if err != nil {
			return 0, fmt.Errorf("invalid number of days: %s", age)
		}
		if number == 0 {
			return 0, fmt.Errorf("duration must be greater than 0: %s", age)
		}
		return time.Duration(number) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration must be greater than 0: %s", age)
	}
	return d, nil
}

// runCacheCleanup removes expired and least used entries, or previews that.
func runCacheCleanup(settings config.CrossPlatformSettings, maxSize, maxAge string, dryRun bool) error {
	cacheManager, err := cache.NewCacheManager(settings)
	if err != nil {
		return fmt.Errorf("failed to initialize cache manager: %w", err)
	}

	// Use default config and override with flags
	config := cache.DefaultCacheConfig

	if maxSize != "" {
		sizeBytes, err := parseSize(maxSize)
		if err != nil {
			return fmt.Errorf("invalid max-size format: %w", err)
		}
		config.MaxSize = sizeBytes
	}

	if maxAge != "" {
		ageDuration, err := parseAge(maxAge)
		if err != nil {
			return fmt.Errorf("invalid max-age format: %w", err)
		}
		config.MaxAge = ageDuration
	}

	if dryRun {
		fmt.Println("Dry run mode - showing what would be cleaned up:")

		// Show current stats
		stats, err := cacheManager.GetCacheStats()
		if err != nil {
			return fmt.Errorf("failed to get cache stats: %w", err)
		}

		fmt.Printf("Current cache size: %s\n", formatBytes(stats.TotalSize))
		fmt.Printf("Max size limit: %s\n", formatBytes(config.MaxSize))
		fmt.Printf("Max age limit: %s\n", formatCacheAge(config.MaxAge))

		candidates, err := cacheManager.PlanCleanup(config)
		if err != nil {
			return fmt.Errorf("failed to plan cache cleanup: %w", err)
		}
		if len(candidates) == 0 {
			fmt.Println("No entries would be removed.")
			noteSystemArtifacts("checked", "cleanup", "clean up")
			return nil
		}

		var size int64
		for _, candidate := range candidates {
			size += candidate.Entry.Size
		}
		fmt.Printf("Entries that would be removed: %d\n", len(candidates))
		fmt.Printf("Space that would be freed: %s\n\n", formatBytes(size))
		w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "KEY\tTYPE\tSIZE\tCREATED\tREASON")
		for _, candidate := range candidates {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n",
				candidate.Key,
				string(candidate.Entry.Type),
				formatBytes(candidate.Entry.Size),
				candidate.Entry.CreatedAt.Format("2006-01-02 15:04"),
				candidate.Reason,
			)
		}
		_ = w.Flush()
		noteSystemArtifacts("checked", "cleanup", "clean up")

		return nil
	}

	// Get stats before cleanup
	statsBefore, err := cacheManager.GetCacheStats()
	if err != nil {
		return fmt.Errorf("failed to get initial cache stats: %w", err)
	}

	if err := cacheManager.CleanupExpiredEntries(config); err != nil {
		return fmt.Errorf("failed to cleanup cache: %w", err)
	}

	// Get stats after cleanup
	statsAfter, err := cacheManager.GetCacheStats()
	if err != nil {
		return fmt.Errorf("failed to get final cache stats: %w", err)
	}

	entriesRemoved := statsBefore.TotalEntries - statsAfter.TotalEntries
	spaceFreed := statsBefore.TotalSize - statsAfter.TotalSize

	fmt.Printf("Cache cleanup completed:\n")
	fmt.Printf("- Entries removed: %d\n", entriesRemoved)
	fmt.Printf("- Space freed: %s\n", formatBytes(spaceFreed))
	fmt.Printf("- Current size: %s\n", formatBytes(statsAfter.TotalSize))
	noteSystemArtifacts("cleaned up", "cleanup", "clean up")

	return nil
}

// runCacheMetrics prints the recorded installation metrics.
func runCacheMetrics(settings config.CrossPlatformSettings, applicationName string, limit int) error {
	cacheManager, err := cache.NewCacheManager(settings)
	if err != nil {
		return fmt.Errorf("failed to initialize cache manager: %w", err)
	}

	metrics, err := cacheManager.GetPerformanceMetrics(applicationName, limit)
	if err != nil {
		return fmt.Errorf("failed to get performance metrics: %w", err)
	}

	if len(metrics) == 0 {
		if applicationName != "" {
			fmt.Printf("No performance metrics found for application '%s'.\n", applicationName)
		} else {
			fmt.Println("No performance metrics found.")
		}
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	// The recorder measures only these. Its method, download time, size and
	// cache values are placeholders, so they are not shown.
	fmt.Fprintln(w, "APPLICATION\tDURATION\tSUCCESS\tTIMESTAMP")
	fmt.Fprintln(w, "-----------\t--------\t-------\t---------")

	for _, metric := range metrics {
		successStr := "✓"
		if !metric.Success {
			successStr = "✗"
		}

		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
			metric.ApplicationName,
			metric.TotalTime.Truncate(time.Millisecond),
			successStr,
			metric.Timestamp.Format("2006-01-02 15:04"),
		)
	}
	_ = w.Flush()

	return nil
}
