package commands_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/cache"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Cache command", func() {
	var (
		settings config.CrossPlatformSettings
		cacheDir string
	)
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings = config.CrossPlatformSettings{HomeDir: home}
		cacheDir = devexpaths.ForHome(home).Cache
		// A suite running as root must not clear the machine's own cache.
		DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Join(home, "system"), false))
	})
	run := func(args ...string) (string, error) {
		cmd := commands.NewCacheCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs(args)
		return captureCmdStdout(cmd.Execute)
	}
	// writeEntry records one entry, created in 2020, in the cache index.
	writeEntry := func(key string) string {
		file := filepath.Join(cacheDir, "downloads", key)
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("0123456789"), 0o600)).To(Succeed())
		index := `{"entries":{"` + key + `":{"key":"` + key + `","type":"download","path":"` + filepath.ToSlash(file) + `","size":10,"checksum":"abc",` +
			`"created_at":"2020-01-01T00:00:00Z","last_used":"2020-01-01T00:00:00Z","usage_count":1}},"version":"1.0.0","total_size":10,"total_count":1}`
		Expect(os.WriteFile(filepath.Join(cacheDir, "index.json"), []byte(index), 0o600)).To(Succeed())
		return file
	}

	It("lists an entry whose recorded checksum is short", func() {
		writeEntry("tool")
		output, err := run("list", "--verbose")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("abc..."))
	})

	// The specs run without a terminal and without --no-tui.
	It("cleans up and says what it removed", func() {
		file := writeEntry("old-tool")
		output, err := run("cleanup")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("Cache cleanup completed"), ContainSubstring("Entries removed: 1"), ContainSubstring("Space freed: 10 B")))
		Expect(file).NotTo(BeAnExistingFile())
	})

	It("rejects an invalid age", func() {
		for _, age := range []string{"soon", "d", "-1d", "1.5d"} {
			_, err := run("cleanup", "--max-age="+age)
			Expect(err).To(MatchError(ContainSubstring("invalid max-age format")), age)
		}
	})

	It("accepts an age in days, as its help says", func() {
		file := writeEntry("old-tool")
		Expect(run("cleanup", "--max-age", "36500d")).To(ContainSubstring("Entries removed: 0"))
		Expect(file).To(BeAnExistingFile())
		Expect(run("cleanup", "--max-age", "30d")).To(ContainSubstring("Entries removed: 1"))
		Expect(file).NotTo(BeAnExistingFile())
	})

	Describe("with only verified downloads", func() {
		digest := strings.Repeat("ab", 32)
		var artifact, pin string
		BeforeEach(func() {
			artifact = filepath.Join(cacheDir, "artifacts", digest)
			pin = filepath.Join(cacheDir, "artifacts", "package-manager-deb", "example.json")
			for _, file := range []string{artifact, pin} {
				Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
				Expect(os.WriteFile(file, make([]byte, 5000), 0o600)).To(Succeed())
			}
		})

		It("counts and lists them", func() {
			Expect(run("stats")).To(And(
				ContainSubstring("Total Entries: 1\n"), ContainSubstring("Total Size: 4.88 KB"),
				MatchRegexp(`(?m)^download\s+1\s+4\.88 KB`), Not(ContainSubstring("Last Updated: never")),
			))
			for _, args := range [][]string{{"list"}, {"list", "--type", "download"}} {
				Expect(run(args...)).To(MatchRegexp(`(?m)^` + digest + `\s+download\s+4\.88 KB\s+-\s`))
			}
			Expect(run("list", "--verbose")).To(ContainSubstring("abababab..."))
			Expect(run("list", "--type", "metadata")).To(ContainSubstring("No cached items found"))
		})

		It("shows their directories", func() {
			Expect(run("config")).To(ContainSubstring(filepath.Join(cacheDir, "artifacts")))
		})

		It("removes one by the key the list shows, and no pin record", func() {
			Expect(run("remove", "example.json")).To(ContainSubstring("not found"))
			Expect(run("remove", digest)).To(ContainSubstring("removed successfully"))
			Expect(artifact).NotTo(BeAnExistingFile())
			Expect(pin).To(BeAnExistingFile())
		})

		It("cleans them up by size", func() {
			Expect(run("cleanup", "--dry-run", "--max-size", "1KB")).To(MatchRegexp(`(?m)^` + digest + `\s.*over max size$`))
			Expect(artifact).To(BeAnExistingFile())
			Expect(run("cleanup", "--max-size", "1KB")).To(And(ContainSubstring("Entries removed: 1"), ContainSubstring("Current size: 0 B")))
			Expect(artifact).NotTo(BeAnExistingFile())
			Expect(pin).To(BeAnExistingFile())
		})
	})

	It("says how to see the downloads of system-wide installs", func() {
		system := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(system, strings.Repeat("ab", 32)), []byte("data"), 0o600)).To(Succeed())
		DeferCleanup(cache.SetSystemArtifactsForTest(system, false))
		Expect(run("stats")).To(And(ContainSubstring("Total Entries: 0"), ContainSubstring("sudo devex cache stats")))
		Expect(run("list")).To(And(ContainSubstring("No cached items found"), ContainSubstring("sudo devex cache list")))

		DeferCleanup(cache.SetSystemArtifactsForTest(system, true))
		Expect(run("stats")).To(And(ContainSubstring("Total Entries: 1"), Not(ContainSubstring("sudo"))))
	})

	DescribeTable("previews a cleanup without creating files", func(args ...string) {
		output, err := run(append([]string{"cleanup", "--dry-run"}, args...)...)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("Dry run mode"), ContainSubstring("Current cache size: 0 B")))
		Expect(cacheDir).NotTo(BeADirectory())
	}, Entry("by default"), Entry("with --no-tui", "--no-tui"))

	It("says how to clear the downloads of system-wide installs", func() {
		output, err := run("clear", "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("sudo"))

		system := GinkgoT().TempDir()
		artifact := filepath.Join(system, strings.Repeat("ab", 32))
		Expect(os.WriteFile(artifact, []byte("data"), 0o600)).To(Succeed())
		DeferCleanup(cache.SetSystemArtifactsForTest(system, false))
		output, err = run("clear", "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring(system), ContainSubstring("sudo devex cache clear")))

		DeferCleanup(cache.SetSystemArtifactsForTest(system, true))
		output, err = run("clear", "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("sudo"))
		Expect(artifact).NotTo(BeAnExistingFile())
	})

	Describe("metrics", func() {
		record := func(name, app string, minute int) {
			file := filepath.Join(cacheDir, "performance", name)
			Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
			// The recorder writes placeholders for the method and the size.
			data := fmt.Sprintf(`{"application_name":%q,"install_method":"devex","total_time":2500000000,"package_size":52428800,"success":true,"timestamp":"2026-01-01T00:%02d:00Z"}`, app, minute)
			Expect(os.WriteFile(file, []byte(data), 0o600)).To(Succeed())
		}
		BeforeEach(func() {
			record("docker_1.json", "docker", 1)
			record("docker_compose_2.json", "docker_compose", 2)
			record("git_3.json", "git", 3)
		})

		It("lists every application, newest first, up to --limit", func() {
			output, err := run("metrics")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(MatchRegexp(`(?ms)^git\s.*^docker_compose\s.*^docker\s`))

			output, err = run("metrics", "--limit", "2")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(MatchRegexp(`(?ms)^git\s.*^docker_compose\s`))
			Expect(output).NotTo(MatchRegexp(`(?m)^docker\s`))
		})

		It("shows only the named application", func() {
			output, err := run("metrics", "docker")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(MatchRegexp(`(?m)^docker\s+2\.5s\s`))
			Expect(output).NotTo(Or(ContainSubstring("docker_compose"), ContainSubstring("git")))
		})

		It("leaves out values the recorder doesn't measure", func() {
			output, err := run("metrics", "docker")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).NotTo(Or(ContainSubstring("50.00 MB"), ContainSubstring("Miss"), ContainSubstring("devex")))
		})
	})

	It("previews exactly the entries a cleanup removes", func() {
		now := time.Now().UTC()
		entries := map[string]*cache.CacheEntry{
			"aged":    {CreatedAt: now.Add(-60 * 24 * time.Hour), LastUsed: now, UsageCount: 9, Size: 1024},
			"expired": {CreatedAt: now.Add(-2 * time.Hour), LastUsed: now, UsageCount: 9, Size: 1024, TTL: time.Hour},
			"unused":  {CreatedAt: now, LastUsed: now, UsageCount: 1, Size: 1024},
			"tie-a":   {CreatedAt: now, LastUsed: now, UsageCount: 5, Size: 1024},
			"tie-b":   {CreatedAt: now, LastUsed: now, UsageCount: 5, Size: 1024},
			"tie-c":   {CreatedAt: now, LastUsed: now, UsageCount: 5, Size: 1024},
		}
		index := cache.CacheIndex{Entries: entries, Version: "1.0.0", TotalCount: len(entries)}
		Expect(os.MkdirAll(filepath.Join(cacheDir, "downloads"), 0o750)).To(Succeed())
		for key, entry := range entries {
			entry.Key, entry.Type, entry.Path = key, cache.CacheTypeDownload, filepath.Join(cacheDir, "downloads", key)
			index.TotalSize += entry.Size
			Expect(os.WriteFile(entry.Path, make([]byte, entry.Size), 0o600)).To(Succeed())
		}
		data, err := json.Marshal(index)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(cacheDir, "index.json"), data, 0o600)).To(Succeed())

		preview, err := run("cleanup", "--dry-run", "--max-size", "2KB")
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(And(
			ContainSubstring("Entries that would be removed: 4"),
			ContainSubstring("Space that would be freed: 4.00 KB"),
			MatchRegexp(`(?m)^aged\s.*over max age$`),
			MatchRegexp(`(?m)^expired\s.*expired$`),
			MatchRegexp(`(?m)^unused\s.*over max size$`),
		))
		for _, entry := range entries {
			Expect(entry.Path).To(BeAnExistingFile())
		}

		output, err := run("cleanup", "--max-size", "2KB")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("Entries removed: 4"), ContainSubstring("Space freed: 4.00 KB")))
		for key, entry := range entries {
			if strings.Contains(preview, "\n"+key+" ") {
				Expect(entry.Path).NotTo(BeAnExistingFile(), key)
			} else {
				Expect(entry.Path).To(BeAnExistingFile(), key)
			}
		}
	})

	It("says when a cleanup would remove nothing", func() {
		Expect(run("cleanup", "--dry-run")).To(ContainSubstring("No entries would be removed"))
	})

	It("shows only settings the cache has, and no update time for an unused cache", func() {
		configOut, err := run("config")
		Expect(err).NotTo(HaveOccurred())
		Expect(configOut).NotTo(Or(ContainSubstring("Compression"), ContainSubstring("Cleanup"), ContainSubstring("Verification")))
		Expect(configOut).To(ContainSubstring("Max Age: 30d (720h0m0s)"))
		Expect(run("stats")).To(ContainSubstring("Last Updated: never"))
	})

	It("rejects invalid cache list --type values with the valid types list and exposes the same list in help and completion", func() {
		_, err := run("list", "--type=")
		Expect(err).To(MatchError(ContainSubstring(`invalid cache type ""`)))
		_, err = run("list", "--type", "bogus")
		Expect(err).To(MatchError(And(
			ContainSubstring(`invalid cache type "bogus"`),
			ContainSubstring(strings.Join(cache.ValidCacheTypeNames(), ", ")),
		)))

		cmd := commands.NewCacheCmd(mocks.NewMockRepository(), settings)
		listCmd, _, findErr := cmd.Find([]string{"list"})
		Expect(findErr).NotTo(HaveOccurred())
		Expect(listCmd.Flags().Lookup("type").Usage).To(ContainSubstring(strings.Join(cache.ValidCacheTypeNames(), ", ")))

		compFn, ok := listCmd.GetFlagCompletionFunc("type")
		Expect(ok).To(BeTrue())
		completions, _ := compFn(listCmd, nil, "")
		Expect(completions).To(Equal(cache.ValidCacheTypeNames()))
	})

	It("reports expired cache entries as removed rather than not found", func() {
		file := filepath.Join(cacheDir, "downloads", "expired-item")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("expired"), 0o600)).To(Succeed())
		index := `{"entries":{"expired-item":{"key":"expired-item","type":"download","path":"` + filepath.ToSlash(file) + `","size":7,"checksum":"abc",` +
			`"created_at":"2020-01-01T00:00:00Z","last_used":"2020-01-01T00:00:00Z","usage_count":1,"ttl":1000000}},"version":"1.0.0","total_size":7,"total_count":1}`
		Expect(os.WriteFile(filepath.Join(cacheDir, "index.json"), []byte(index), 0o600)).To(Succeed())

		output, err := run("remove", "expired-item")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Cache entry 'expired-item' removed successfully."))
		Expect(output).NotTo(ContainSubstring("not found"))
		Expect(file).NotTo(BeAnExistingFile())
	})

	It("does not count a cache remove attempt as a cache use", func() {
		// Point the entry at a non-empty directory so os.Remove fails while
		// leaving the index intact for inspection.
		dirPath := filepath.Join(cacheDir, "downloads", "sticky-entry")
		Expect(os.MkdirAll(dirPath, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dirPath, "child"), []byte("x"), 0o600)).To(Succeed())

		origTime := "2020-01-01T00:00:00Z"
		index := `{"entries":{"sticky-entry":{"key":"sticky-entry","type":"download","path":"` + filepath.ToSlash(dirPath) + `","size":1,"checksum":"abc",` +
			`"created_at":"` + origTime + `","last_used":"` + origTime + `","usage_count":1}},"version":"1.0.0","total_size":1,"total_count":1}`
		Expect(os.WriteFile(filepath.Join(cacheDir, "index.json"), []byte(index), 0o600)).To(Succeed())

		_, err := run("remove", "sticky-entry")
		Expect(err).To(HaveOccurred())

		raw, readErr := fs.ReadFile(os.DirFS(cacheDir), "index.json")
		Expect(readErr).NotTo(HaveOccurred())
		var saved cache.CacheIndex
		Expect(json.Unmarshal(raw, &saved)).To(Succeed())
		Expect(saved.Entries["sticky-entry"]).NotTo(BeNil())
		Expect(saved.Entries["sticky-entry"].UsageCount).To(Equal(1))
		Expect(saved.Entries["sticky-entry"].LastUsed.UTC().Format(time.RFC3339)).To(Equal(origTime))
	})

	It("rejects non-positive cleanup max-size, max-age, and metrics limit values", func() {
		for _, size := range []string{"0", "0B", "-10MB", "NaN", "Inf"} {
			_, err := run("cleanup", "--max-size="+size)
			Expect(err).To(MatchError(ContainSubstring("invalid max-size format")), size)
		}
		for _, age := range []string{"0d", "0s", "-5h"} {
			_, err := run("cleanup", "--max-age="+age)
			Expect(err).To(MatchError(ContainSubstring("invalid max-age format")), age)
		}
		for _, limit := range []string{"0", "-1"} {
			_, err := run("metrics", "--limit="+limit)
			Expect(err).To(MatchError(ContainSubstring("must be greater than 0")), limit)
		}
	})

	It("notes system artifacts on cache cleanup when not root", func() {
		system := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(system, strings.Repeat("ab", 32)), []byte("data"), 0o600)).To(Succeed())
		DeferCleanup(cache.SetSystemArtifactsForTest(system, false))

		Expect(run("cleanup", "--dry-run")).To(ContainSubstring("sudo devex cache cleanup"))
		Expect(run("cleanup")).To(ContainSubstring("sudo devex cache cleanup"))
	})
})

var _ = Describe("config export", func() {
	It("writes the file without --no-tui", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		output := filepath.Join(home, "export.yaml")
		cmd := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs([]string{"export", "--output", output})

		_, err := captureCmdStdout(cmd.Execute)

		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(BeAnExistingFile())
	})
})
