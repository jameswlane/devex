package cache_test

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/cache"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("CacheManager", func() {
	var (
		cacheManager *cache.CacheManager
		tempDir      string
		settings     config.CrossPlatformSettings
	)

	BeforeEach(func() {
		var err error
		tempDir, err = os.MkdirTemp("", "devex-cache-test-*")
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), tempDir)
		// Inherited XDG_* or DEVEX_*_DIR values would point ClearCache at the
		// developer's real cache and state.
		GinkgoT().Setenv("DEVEX_CACHE_DIR", filepath.Join(tempDir, ".cache", "devex"))
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(tempDir, ".local", "state", "devex"))

		// A suite running as root must not clear the machine's own cache.
		DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Join(tempDir, "system"), false))

		settings = config.CrossPlatformSettings{
			HomeDir: tempDir,
		}

		cacheManager, err = cache.NewCacheManager(settings)
		Expect(err).NotTo(HaveOccurred())
		Expect(cacheManager).NotTo(BeNil())
	})

	AfterEach(func() {
		if tempDir != "" {
			os.RemoveAll(tempDir)
		}
	})

	Describe("NewCacheManager", func() {
		It("creates nothing while the cache is only read", func() {
			Expect(cacheManager.GetCacheStats()).To(HaveField("TotalEntries", 0))
			Expect(cacheManager.ListCacheEntries(nil)).To(BeEmpty())
			Expect(cacheManager.GetPerformanceMetrics("docker", 0)).To(BeEmpty())
			Expect(cacheManager.CleanupExpiredEntries(cache.DefaultCacheConfig)).To(Succeed())

			Expect(devexpaths.ForHome(tempDir).Cache).NotTo(BeADirectory())
		})
	})

	Describe("SetCacheEntry and GetCacheEntry", func() {
		var (
			testFile string
			testKey  string
		)

		BeforeEach(func() {
			// Create a test file to cache
			testFile = filepath.Join(tempDir, "test-file.txt")
			err := os.WriteFile(testFile, []byte("test content for caching"), 0600)
			Expect(err).NotTo(HaveOccurred())

			testKey = "test-download-key"
		})

		Context("when setting a cache entry", func() {
			It("should store the entry successfully", func() {
				metadata := map[string]string{
					"source":  "test",
					"version": "1.0.0",
				}

				entry, err := cacheManager.SetCacheEntry(
					testKey,
					cache.CacheTypeDownload,
					testFile,
					metadata,
					24*time.Hour,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(entry).NotTo(BeNil())
				Expect(entry.Key).To(Equal(testKey))
				Expect(entry.Type).To(Equal(cache.CacheTypeDownload))
				Expect(entry.Size).To(BeNumerically(">", 0))
				Expect(entry.Checksum).NotTo(BeEmpty())
				Expect(entry.UsageCount).To(Equal(1))
				Expect(entry.Metadata).To(Equal(metadata))
				Expect(entry.TTL).To(Equal(24 * time.Hour))
			})

			It("should calculate correct checksum", func() {
				entry, err := cacheManager.SetCacheEntry(
					testKey,
					cache.CacheTypeDownload,
					testFile,
					nil,
					0,
				)

				Expect(err).NotTo(HaveOccurred())
				Expect(entry.Checksum).To(HaveLen(64)) // SHA256 hex string length
			})
		})

		Context("when getting a cache entry", func() {
			BeforeEach(func() {
				_, err := cacheManager.SetCacheEntry(
					testKey,
					cache.CacheTypeDownload,
					testFile,
					map[string]string{"test": "metadata"},
					0,
				)
				Expect(err).NotTo(HaveOccurred())
			})

			It("should retrieve the entry successfully", func() {
				entry, err := cacheManager.GetCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())
				Expect(entry).NotTo(BeNil())
				Expect(entry.Key).To(Equal(testKey))
				Expect(entry.UsageCount).To(Equal(2)) // Incremented by GetCacheEntry
			})

			It("should return nil for non-existent key", func() {
				entry, err := cacheManager.GetCacheEntry("non-existent-key")
				Expect(err).NotTo(HaveOccurred())
				Expect(entry).To(BeNil())
			})

			It("should update last used timestamp", func() {
				// Get the entry and note the timestamp
				entry1, err := cacheManager.GetCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())
				firstUsed := entry1.LastUsed

				// Wait for the wall clock to advance (Windows VM clocks can tick in ~15ms steps).
				waitWallClockAfter(firstUsed)

				entry2, err := cacheManager.GetCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())
				Expect(entry2.LastUsed).To(BeTemporally(">", firstUsed))
				Expect(entry2.UsageCount).To(Equal(entry1.UsageCount + 1))
			})
		})

		Context("when entry has TTL", func() {
			It("should remove expired entries", func() {
				// Create entry with very short TTL
				created, err := cacheManager.SetCacheEntry(
					testKey,
					cache.CacheTypeDownload,
					testFile,
					nil,
					1*time.Millisecond,
				)
				Expect(err).NotTo(HaveOccurred())

				// Wait for expiration
				waitWallClockAfter(created.CreatedAt.Add(created.TTL))

				// Entry should be automatically removed
				entry, err := cacheManager.GetCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())
				Expect(entry).To(BeNil())
			})
		})
	})

	Describe("RemoveCacheEntry", func() {
		var testKey string

		BeforeEach(func() {
			testKey = "test-removal-key"
			testFile := filepath.Join(tempDir, "test-removal.txt")
			err := os.WriteFile(testFile, []byte("content to remove"), 0600)
			Expect(err).NotTo(HaveOccurred())

			_, err = cacheManager.SetCacheEntry(
				testKey,
				cache.CacheTypeDownload,
				testFile,
				nil,
				0,
			)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when removing an existing entry", func() {
			It("should remove the entry and file", func() {
				// Verify entry exists
				entry, err := cacheManager.GetCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())
				Expect(entry).NotTo(BeNil())
				cachedFilePath := entry.Path

				// Remove the entry
				err = cacheManager.RemoveCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())

				// Verify entry is gone
				entry, err = cacheManager.GetCacheEntry(testKey)
				Expect(err).NotTo(HaveOccurred())
				Expect(entry).To(BeNil())

				// Verify file is removed
				Expect(cachedFilePath).NotTo(BeAnExistingFile())
			})
		})

		Context("when removing a non-existent entry", func() {
			It("should not return an error", func() {
				err := cacheManager.RemoveCacheEntry("non-existent-key")
				Expect(err).NotTo(HaveOccurred())
			})
		})
	})

	Describe("ListCacheEntries", func() {
		BeforeEach(func() {
			// Create multiple test entries of different types
			testFiles := []struct {
				key  string
				path string
				typ  cache.CacheType
			}{
				{"download1", "download1.txt", cache.CacheTypeDownload},
				{"download2", "download2.txt", cache.CacheTypeDownload},
				{"metadata1", "metadata1.json", cache.CacheTypeMetadata},
				{"install1", "install1.tar", cache.CacheTypeInstallation},
			}

			for _, tf := range testFiles {
				testFile := filepath.Join(tempDir, tf.path)
				err := os.WriteFile(testFile, []byte("test content"), 0600)
				Expect(err).NotTo(HaveOccurred())

				_, err = cacheManager.SetCacheEntry(tf.key, tf.typ, testFile, nil, 0)
				Expect(err).NotTo(HaveOccurred())
			}
		})

		Context("when listing all entries", func() {
			It("should return all cached entries", func() {
				entries, err := cacheManager.ListCacheEntries(nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(entries).To(HaveLen(4))
			})
		})

		Context("when filtering by type", func() {
			It("should return only entries of the specified type", func() {
				downloadType := cache.CacheTypeDownload
				entries, err := cacheManager.ListCacheEntries(&downloadType)
				Expect(err).NotTo(HaveOccurred())
				Expect(entries).To(HaveLen(2))

				for _, entry := range entries {
					Expect(entry.Type).To(Equal(cache.CacheTypeDownload))
				}
			})
		})

		Context("when sorting entries", func() {
			It("should sort by last used time (most recent first)", func() {
				// Wait for the wall clock to advance past BeforeEach insertions
				// so download1's LastUsed is strictly newer than untouched entries.
				waitWallClockAfter(time.Now())

				// Access entries in specific order to set last used times
				download1, err := cacheManager.GetCacheEntry("download1")
				Expect(err).NotTo(HaveOccurred())

				waitWallClockAfter(download1.LastUsed)

				_, err = cacheManager.GetCacheEntry("metadata1")
				Expect(err).NotTo(HaveOccurred())

				entries, err := cacheManager.ListCacheEntries(nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(entries).To(HaveLen(4))

				// First entry should be metadata1 (most recently accessed)
				Expect(entries[0].Key).To(Equal("metadata1"))
				// Second should be download1
				Expect(entries[1].Key).To(Equal("download1"))
			})
		})
	})

	Describe("ClearCache", func() {
		BeforeEach(func() {
			// Add some test entries
			testFile := filepath.Join(tempDir, "clear-test.txt")
			err := os.WriteFile(testFile, []byte("test content"), 0600)
			Expect(err).NotTo(HaveOccurred())

			_, err = cacheManager.SetCacheEntry("clear1", cache.CacheTypeDownload, testFile, nil, 0)
			Expect(err).NotTo(HaveOccurred())
			_, err = cacheManager.SetCacheEntry("clear2", cache.CacheTypeMetadata, testFile, nil, 0)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when clearing all cache", func() {
			It("should remove all entries and files", func() {
				// Verify entries exist
				entries, err := cacheManager.ListCacheEntries(nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(entries).To(HaveLen(2))

				// Clear cache
				err = cacheManager.ClearCache()
				Expect(err).NotTo(HaveOccurred())

				// Verify all entries are gone
				entries, err = cacheManager.ListCacheEntries(nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(entries).To(HaveLen(0))

				// Verify stats are reset
				stats, err := cacheManager.GetCacheStats()
				Expect(err).NotTo(HaveOccurred())
				Expect(stats.TotalEntries).To(Equal(0))
				Expect(stats.TotalSize).To(Equal(int64(0)))
			})

			It("should empty the SDK artifact cache and keep artifact pin records", func() {
				dirs := devexpaths.ForHome(tempDir)
				artifact := filepath.Join(dirs.Cache, "artifacts", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
				pin := filepath.Join(dirs.State, "artifacts", "package-manager-deb", "example.json")
				for _, file := range []string{artifact, pin} {
					Expect(os.MkdirAll(filepath.Dir(file), 0750)).To(Succeed())
					Expect(os.WriteFile(file, []byte("data"), 0600)).To(Succeed())
				}

				Expect(cacheManager.ClearCache()).To(Succeed())

				Expect(artifact).NotTo(BeAnExistingFile())
				Expect(pin).To(BeAnExistingFile())
			})

			It("should keep artifact pin records when cache and state share a directory", func() {
				shared := filepath.Join(tempDir, "shared")
				GinkgoT().Setenv("DEVEX_CACHE_DIR", shared)
				GinkgoT().Setenv("DEVEX_STATE_DIR", shared)
				sharedManager, err := cache.NewCacheManager(settings)
				Expect(err).NotTo(HaveOccurred())

				artifact := filepath.Join(shared, "artifacts", "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
				leftover := filepath.Join(shared, "artifacts", ".artifact-123")
				pin := filepath.Join(shared, "artifacts", "package-manager-deb", "example.json")
				for _, file := range []string{artifact, leftover, pin} {
					Expect(os.MkdirAll(filepath.Dir(file), 0750)).To(Succeed())
					Expect(os.WriteFile(file, []byte("data"), 0600)).To(Succeed())
				}

				Expect(sharedManager.ClearCache()).To(Succeed())

				Expect(artifact).NotTo(BeAnExistingFile())
				Expect(leftover).NotTo(BeAnExistingFile())
				Expect(pin).To(BeAnExistingFile())
			})

			Context("when system-wide installs left artifacts", func() {
				var system, artifact, leftover string
				var others []string
				BeforeEach(func() {
					system = filepath.Join(tempDir, "var", "cache", "devex", "artifacts")
					artifact = filepath.Join(system, strings.Repeat("ab", 32))
					leftover = filepath.Join(system, ".artifact-123")
					others = []string{
						filepath.Join(system, "notes.txt"),
						filepath.Join(system, "package-manager-deb", "example.json"),
						filepath.Join(system, strings.Repeat("cd", 32), "file"),
						filepath.Join(filepath.Dir(system), strings.Repeat("ef", 32)),
					}
					for _, file := range append([]string{artifact, leftover}, others...) {
						Expect(os.MkdirAll(filepath.Dir(file), 0750)).To(Succeed())
						Expect(os.WriteFile(file, []byte("data"), 0600)).To(Succeed())
					}
				})

				It("clears only DevEx's artifact files as root", func() {
					DeferCleanup(cache.SetSystemArtifactsForTest(system, true))
					Expect(cacheManager.ClearCache()).To(Succeed())
					Expect(artifact).NotTo(BeAnExistingFile())
					Expect(leftover).NotTo(BeAnExistingFile())
					for _, file := range others {
						Expect(file).To(BeAnExistingFile())
					}
				})

				It("leaves and reports them as another user", func() {
					DeferCleanup(cache.SetSystemArtifactsForTest(system, false))
					Expect(cacheManager.ClearCache()).To(Succeed())
					Expect(artifact).To(BeAnExistingFile())
					Expect(cache.UnclearedSystemArtifacts()).To(Equal(system))
				})
			})

			It("reports no system artifacts when there are none", func() {
				Expect(cache.UnclearedSystemArtifacts()).To(BeEmpty())
			})

			It("uses the directory the plugin SDK writes to as root", func() {
				source, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "packages", "plugin-sdk", "artifact_store.go"))
				Expect(err).NotTo(HaveOccurred())
				Expect(string(source)).To(ContainSubstring(`systemArtifactCacheDir = "` + cache.DefaultSystemArtifactDir + `"`))
			})
		})
	})

	Describe("GetCacheStats", func() {
		BeforeEach(func() {
			// Create test entries for stats
			testFile := filepath.Join(tempDir, "stats-test.txt")
			err := os.WriteFile(testFile, []byte("content for stats testing"), 0600)
			Expect(err).NotTo(HaveOccurred())

			_, err = cacheManager.SetCacheEntry("stats1", cache.CacheTypeDownload, testFile, nil, 0)
			Expect(err).NotTo(HaveOccurred())
			_, err = cacheManager.SetCacheEntry("stats2", cache.CacheTypeMetadata, testFile, nil, 0)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("when getting cache statistics", func() {
			It("should return accurate statistics", func() {
				stats, err := cacheManager.GetCacheStats()
				Expect(err).NotTo(HaveOccurred())
				Expect(stats).NotTo(BeNil())
				Expect(stats.TotalEntries).To(Equal(2))
				Expect(stats.TotalSize).To(BeNumerically(">", 0))
				Expect(stats.TypeStats).To(HaveLen(2))

				// Check type-specific stats
				downloadStats := stats.TypeStats[cache.CacheTypeDownload]
				Expect(downloadStats.Count).To(Equal(1))
				Expect(downloadStats.Size).To(BeNumerically(">", 0))

				metadataStats := stats.TypeStats[cache.CacheTypeMetadata]
				Expect(metadataStats.Count).To(Equal(1))
				Expect(metadataStats.Size).To(BeNumerically(">", 0))
			})
		})
	})

	Describe("files without an index entry", func() {
		var user, leftover, system, metric string
		BeforeEach(func() {
			dir := devexpaths.ForHome(tempDir).Cache
			digest := strings.Repeat("ab", 32)
			user = filepath.Join(dir, "artifacts", digest)
			leftover = filepath.Join(dir, "artifacts", ".artifact-123")
			system = filepath.Join(tempDir, "system", digest)
			metric = filepath.Join(dir, "performance", "docker_1.json")
			for _, file := range []string{user, leftover, system, metric, filepath.Join(dir, "artifacts", "notes.txt")} {
				Expect(os.MkdirAll(filepath.Dir(file), 0750)).To(Succeed())
				Expect(os.WriteFile(file, []byte("data"), 0600)).To(Succeed())
			}
		})

		It("counts exactly the files ClearCache deletes", func() {
			stats, err := cacheManager.GetCacheStats()
			Expect(err).NotTo(HaveOccurred())
			Expect(stats.TotalEntries).To(Equal(3))
			Expect(stats.TotalSize).To(Equal(int64(12)))
			Expect(stats.TypeStats[cache.CacheTypeDownload].Count).To(Equal(2))
			Expect(stats.TypeStats[cache.CacheTypePerformance].Count).To(Equal(1))

			Expect(cacheManager.ClearCache()).To(Succeed())
			Expect(cacheManager.GetCacheStats()).To(HaveField("TotalEntries", 0))
		})

		It("counts the system-wide downloads as root", func() {
			DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Dir(system), true))
			Expect(cacheManager.GetCacheStats()).To(HaveField("TotalEntries", 4))
		})

		It("counts a download once when root's cache is the system one", func() {
			DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Dir(user), true))
			Expect(cacheManager.GetCacheStats()).To(HaveField("TotalEntries", 3))
		})

		It("cleans up no download that is still being written", func() {
			small := cache.CacheConfig{MaxSize: 1}
			Expect(cacheManager.CleanupExpiredEntries(small)).To(Succeed())
			Expect(user).NotTo(BeAnExistingFile())
			Expect(leftover).To(BeAnExistingFile())

			old := time.Now().Add(-2 * time.Hour)
			Expect(os.Chtimes(leftover, old, old)).To(Succeed())
			Expect(cacheManager.CleanupExpiredEntries(small)).To(Succeed())
			Expect(leftover).NotTo(BeAnExistingFile())
		})

		It("removes nothing that isn't a metric", func() {
			other := filepath.Join(filepath.Dir(metric), "dotfiles.json")
			Expect(os.WriteFile(other, []byte("data"), 0600)).To(Succeed())
			Expect(cacheManager.GetCacheEntry("dotfiles.json")).To(BeNil())
			Expect(cacheManager.RemoveCacheEntry("dotfiles.json")).To(Succeed())
			Expect(other).To(BeAnExistingFile())
		})

		It("works in a folder with brackets in its name", func() {
			GinkgoT().Setenv("DEVEX_CACHE_DIR", filepath.Join(tempDir, "[cache"))
			manager, err := cache.NewCacheManager(settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(manager.RecordPerformanceMetrics(&cache.PerformanceMetrics{ApplicationName: "docker", Timestamp: time.Now()})).To(Succeed())
			Expect(manager.GetCacheStats()).To(HaveField("TotalEntries", 1))
			Expect(manager.GetPerformanceMetrics("docker", 0)).To(HaveLen(1))
		})

		It("counts the files it keeps toward the size limit", func() {
			keep, err := os.Stat(metric)
			Expect(err).NotTo(HaveOccurred())
			part, err := os.Stat(leftover)
			Expect(err).NotTo(HaveOccurred())
			Expect(cacheManager.CleanupExpiredEntries(cache.CacheConfig{MaxSize: keep.Size() + part.Size()})).To(Succeed())
			Expect(user).NotTo(BeAnExistingFile())
			Expect(metric).To(BeAnExistingFile())
			Expect(leftover).To(BeAnExistingFile())
		})

		It("cleans up a download, not the indexed entry with the same key", func() {
			source := filepath.Join(tempDir, "source")
			Expect(os.WriteFile(source, []byte("data"), 0600)).To(Succeed())
			entry, err := cacheManager.SetCacheEntry(filepath.Base(user), cache.CacheTypeMetadata, source, nil, 0)
			Expect(err).NotTo(HaveOccurred())
			old := time.Now().Add(-48 * time.Hour)
			Expect(os.Chtimes(user, old, old)).To(Succeed())

			Expect(cacheManager.CleanupExpiredEntries(cache.CacheConfig{MaxAge: 24 * time.Hour})).To(Succeed())
			Expect(user).NotTo(BeAnExistingFile())
			Expect(entry.Path).To(BeAnExistingFile())
		})

		It("cleans up only the copy that is due, and no metrics", func() {
			DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Dir(system), true))
			old := time.Now().Add(-60 * 24 * time.Hour)
			for _, file := range []string{system, metric} {
				Expect(os.Chtimes(file, old, old)).To(Succeed())
			}
			Expect(cacheManager.CleanupExpiredEntries(cache.DefaultCacheConfig)).To(Succeed())
			Expect(system).NotTo(BeAnExistingFile())
			for _, file := range []string{user, leftover, metric} {
				Expect(file).To(BeAnExistingFile())
			}
		})
	})

	Describe("PerformanceMetrics", func() {
		Context("when recording performance metrics", func() {
			It("should store metrics successfully", func() {
				metrics := &cache.PerformanceMetrics{
					ApplicationName: "docker",
					InstallMethod:   "apt",
					Platform:        "linux",
					DownloadTime:    2 * time.Second,
					InstallTime:     5 * time.Second,
					TotalTime:       7 * time.Second,
					PackageSize:     104857600, // 100MB
					Success:         true,
					Timestamp:       time.Now(),
					CacheHit:        false,
					Retries:         0,
				}

				err := cacheManager.RecordPerformanceMetrics(metrics)
				Expect(err).NotTo(HaveOccurred())

				// Verify metrics can be retrieved
				retrievedMetrics, err := cacheManager.GetPerformanceMetrics("docker", 10)
				Expect(err).NotTo(HaveOccurred())
				Expect(retrievedMetrics).To(HaveLen(1))
				Expect(retrievedMetrics[0].ApplicationName).To(Equal("docker"))
				Expect(retrievedMetrics[0].Success).To(BeTrue())
			})
		})

		Context("when retrieving performance metrics", func() {
			BeforeEach(func() {
				// Record multiple metrics for testing
				apps := []string{"docker", "nodejs", "docker"}
				for i, app := range apps {
					metrics := &cache.PerformanceMetrics{
						ApplicationName: app,
						InstallMethod:   "apt",
						Platform:        "linux",
						DownloadTime:    time.Duration(i+1) * time.Second,
						InstallTime:     time.Duration(i+2) * time.Second,
						TotalTime:       time.Duration(i+3) * time.Second,
						PackageSize:     int64((i + 1) * 1024 * 1024),
						Success:         i%2 == 0, // Alternate success/failure
						Timestamp:       time.Now().Add(time.Duration(i) * time.Hour),
						CacheHit:        i%2 == 1,
						Retries:         i,
					}

					err := cacheManager.RecordPerformanceMetrics(metrics)
					Expect(err).NotTo(HaveOccurred())
				}
			})

			It("should return metrics for specific application", func() {
				metrics, err := cacheManager.GetPerformanceMetrics("docker", 10)
				Expect(err).NotTo(HaveOccurred())
				Expect(metrics).To(HaveLen(2))

				// Should be sorted by timestamp (most recent first)
				Expect(metrics[0].Timestamp).To(BeTemporally(">=", metrics[1].Timestamp))
			})

			It("should respect the limit parameter", func() {
				metrics, err := cacheManager.GetPerformanceMetrics("docker", 1)
				Expect(err).NotTo(HaveOccurred())
				Expect(metrics).To(HaveLen(1))
			})

			It("should return empty slice for non-existent application", func() {
				metrics, err := cacheManager.GetPerformanceMetrics("nonexistent", 10)
				Expect(err).NotTo(HaveOccurred())
				Expect(metrics).To(HaveLen(0))
			})
		})
	})

	Describe("CleanupExpiredEntries", func() {
		BeforeEach(func() {
			// Create entries with different ages
			testFile := filepath.Join(tempDir, "cleanup-test.txt")
			err := os.WriteFile(testFile, []byte("cleanup test content"), 0600)
			Expect(err).NotTo(HaveOccurred())

			// Recent entry
			_, err = cacheManager.SetCacheEntry("recent", cache.CacheTypeDownload, testFile, nil, 0)
			Expect(err).NotTo(HaveOccurred())

			// Old entry (simulate by manually adjusting creation time)
			oldEntry, err := cacheManager.SetCacheEntry("old", cache.CacheTypeDownload, testFile, nil, 0)
			Expect(err).NotTo(HaveOccurred())

			// Manually update the creation time to make it old
			oldEntry.CreatedAt = time.Now().Add(-48 * time.Hour)
			// We would need to access internal methods to update this properly
			// For now, we'll test the TTL functionality instead
		})

		Context("when cleaning up with TTL entries", func() {
			It("should remove entries with expired TTL", func() {
				testFile := filepath.Join(tempDir, "ttl-test.txt")
				err := os.WriteFile(testFile, []byte("ttl test content"), 0600)
				Expect(err).NotTo(HaveOccurred())

				// Create entry with short TTL
				created, err := cacheManager.SetCacheEntry("ttl-entry", cache.CacheTypeDownload, testFile, nil, 1*time.Millisecond)
				Expect(err).NotTo(HaveOccurred())

				// Wait for expiration
				waitWallClockAfter(created.CreatedAt.Add(created.TTL))

				// Run cleanup
				config := cache.DefaultCacheConfig
				err = cacheManager.CleanupExpiredEntries(config)
				Expect(err).NotTo(HaveOccurred())

				// Verify TTL entry is removed
				entry, err := cacheManager.GetCacheEntry("ttl-entry")
				Expect(err).NotTo(HaveOccurred())
				Expect(entry).To(BeNil())
			})
		})

		Context("when cleaning up by size", func() {
			It("should respect size limits", func() {
				// This test would require more sophisticated setup
				// to create entries that exceed size limits
				config := cache.CacheConfig{
					MaxSize: 1, // Very small limit to trigger cleanup
					MaxAge:  24 * time.Hour,
				}

				err := cacheManager.CleanupExpiredEntries(config)
				Expect(err).NotTo(HaveOccurred())
				// The actual behavior would depend on the implementation
				// and the size of the test files
			})
		})
	})

	Describe("Cache type validation and DeleteCacheEntry", func() {
		It("validates cache types against ValidCacheTypes and rejects unknown types", func() {
			for _, name := range cache.ValidCacheTypeNames() {
				ct, err := cache.ParseCacheType(name)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(ct)).To(Equal(name))
			}

			_, err := cache.ParseCacheType("bogus")
			Expect(err).To(MatchError(And(
				ContainSubstring(`invalid cache type "bogus"`),
				ContainSubstring("download"),
				ContainSubstring("package"),
			)))

			bogus := cache.CacheType("bogus")
			_, err = cacheManager.ListCacheEntries(&bogus)
			Expect(err).To(MatchError(ContainSubstring(`invalid cache type "bogus"`)))
		})

		It("reports true when deleting an expired entry and false when missing", func() {
			testFile := filepath.Join(tempDir, "expired.txt")
			Expect(os.WriteFile(testFile, []byte("expired"), 0o600)).To(Succeed())

			created, err := cacheManager.SetCacheEntry("expired-key", cache.CacheTypeDownload, testFile, nil, time.Millisecond)
			Expect(err).NotTo(HaveOccurred())
			waitWallClockAfter(created.CreatedAt.Add(created.TTL))

			removed, err := cacheManager.DeleteCacheEntry("expired-key")
			Expect(err).NotTo(HaveOccurred())
			Expect(removed).To(BeTrue())
			Expect(created.Path).NotTo(BeAnExistingFile())

			removed, err = cacheManager.DeleteCacheEntry("expired-key")
			Expect(err).NotTo(HaveOccurred())
			Expect(removed).To(BeFalse())
		})
	})
})

// waitWallClockAfter blocks until the wall-clock time (matching JSON-marshaled
// timestamps without monotonic readings) is strictly after target.
func waitWallClockAfter(target time.Time) {
	deadline := target.Round(0)
	for !time.Now().Round(0).After(deadline) {
		time.Sleep(time.Millisecond)
	}
}
