package config_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

type manifestDoc struct {
	Files map[string]string `json:"files"`
}

func testSHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readManifest(configDir string) manifestDoc {
	data, err := os.ReadFile(filepath.Join(configDir, config.ShippedManifestFile))
	Expect(err).NotTo(HaveOccurred())
	var doc manifestDoc
	Expect(json.Unmarshal(data, &doc)).To(Succeed())
	return doc
}

func writeManifest(configDir string, doc manifestDoc) {
	data, err := json.MarshalIndent(doc, "", "  ")
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(filepath.Join(configDir, config.ShippedManifestFile), data, 0600)).To(Succeed())
}

var _ = Describe("Shipped default configuration tree and manifest", func() {
	const relPath = "applications/development/build-essential.yaml"

	var (
		homeDir      string
		configDir    string
		targetPath   string
		shippedBytes []byte
		shippedHash  string
	)

	BeforeEach(func() {
		homeDir = GinkgoT().TempDir()
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		configDir = settings.GetConfigDir()
		targetPath = filepath.Join(configDir, filepath.FromSlash(relPath))

		var err error
		shippedBytes, err = shipconfig.Files.ReadFile(relPath)
		Expect(err).NotTo(HaveOccurred())
		shippedHash = testSHA256Hex(shippedBytes)
	})

	Describe("WriteDefaultConfig", func() {
		It("writes the shipped tree and records the manifest with mode 0600", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			written, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(written).To(Equal(shippedBytes))

			manifestPath := filepath.Join(configDir, config.ShippedManifestFile)
			info, err := os.Stat(manifestPath)
			Expect(err).NotTo(HaveOccurred())
			if runtime.GOOS != "windows" {
				Expect(info.Mode().Perm()).To(Equal(os.FileMode(0600)))
			}

			manifest := readManifest(configDir)
			Expect(manifest.Files).To(HaveKeyWithValue(relPath, shippedHash))

			// Verify loaders and strict validation ignore the manifest file.
			files, err := config.ConfigurationFiles(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(files).NotTo(ContainElement(config.ShippedManifestFile))

			result, err := config.ValidateConfig(context.Background(), config.CrossPlatformSettings{HomeDir: homeDir}, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeTrue(), "diagnostics: %+v", result.Diagnostics)
			Expect(result.Warnings).To(Equal(0))
		})

		It("refreshes an unedited stale shipped file whose hash matches the manifest", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			staleContent := []byte("name: Build Essential\ndescription: Old shipped version\ncategory: Development Tools\n")
			staleHash := testSHA256Hex(staleContent)
			Expect(os.WriteFile(targetPath, staleContent, 0600)).To(Succeed())

			manifest := readManifest(configDir)
			manifest.Files[relPath] = staleHash
			manifest.Files["applications/retired/old-tool.yaml"] = "deadbeef"
			writeManifest(configDir, manifest)

			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			after, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(after).To(Equal(shippedBytes))

			updatedManifest := readManifest(configDir)
			Expect(updatedManifest.Files).To(HaveKeyWithValue(relPath, shippedHash))
			Expect(updatedManifest.Files).To(HaveKeyWithValue("applications/retired/old-tool.yaml", "deadbeef"))
		})

		It("preserves a user-edited file and leaves its manifest entry unchanged", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			editedContent := []byte("name: Build Essential\ndescription: User customized\ncategory: Development Tools\n")
			Expect(os.WriteFile(targetPath, editedContent, 0600)).To(Succeed())

			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			after, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(after).To(Equal(editedContent))

			manifest := readManifest(configDir)
			Expect(manifest.Files).To(HaveKeyWithValue(relPath, shippedHash))
		})

		It("preserves a legacy file when no manifest entry exists", func() {
			Expect(os.MkdirAll(filepath.Dir(targetPath), 0750)).To(Succeed())
			legacyContent := []byte("name: Build Essential\ndescription: Legacy install copy\ncategory: Development Tools\n")
			Expect(os.WriteFile(targetPath, legacyContent, 0600)).To(Succeed())

			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			after, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(after).To(Equal(legacyContent))

			manifest := readManifest(configDir)
			Expect(manifest.Files).NotTo(HaveKey(relPath))
		})

		It("leaves a legacy file identical to the shipped copy untracked", func() {
			Expect(os.MkdirAll(filepath.Dir(targetPath), 0750)).To(Succeed())
			Expect(os.WriteFile(targetPath, shippedBytes, 0600)).To(Succeed())

			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			manifest := readManifest(configDir)
			Expect(manifest.Files).NotTo(HaveKey(relPath))
		})
	})

	Describe("OverwriteDefaultConfig", func() {
		It("replaces a user-edited shipped file and updates its manifest hash", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			editedContent := []byte("name: Build Essential\ndescription: User customized\ncategory: Development Tools\n")
			Expect(os.WriteFile(targetPath, editedContent, 0600)).To(Succeed())

			manifest := readManifest(configDir)
			manifest.Files[relPath] = "0000000000000000000000000000000000000000000000000000000000000000"
			writeManifest(configDir, manifest)

			Expect(config.OverwriteDefaultConfig(configDir)).To(Succeed())

			after, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(after).To(Equal(shippedBytes))

			updatedManifest := readManifest(configDir)
			Expect(updatedManifest.Files).To(HaveKeyWithValue(relPath, shippedHash))
		})
	})

	Describe("RefreshShippedConfig", func() {
		It("is a no-op when the config directory or manifest does not exist", func() {
			updated, err := config.RefreshShippedConfig(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(updated).To(BeNil())

			Expect(os.MkdirAll(filepath.Dir(targetPath), 0750)).To(Succeed())
			legacyContent := []byte("name: Build Essential\ndescription: Legacy\n")
			Expect(os.WriteFile(targetPath, legacyContent, 0600)).To(Succeed())

			updated, err = config.RefreshShippedConfig(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(updated).To(BeNil())

			after, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(after).To(Equal(legacyContent))
		})

		It("refreshes unedited stale files, skips edited files, and never recreates deleted files", func() {
			const (
				editedRelPath  = "applications/development/git.yaml"
				deletedRelPath = "applications/development/curl.yaml"
			)

			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())

			staleContent := []byte("name: Build Essential\ndescription: Previous shipped version\ncategory: Development Tools\n")
			staleHash := testSHA256Hex(staleContent)
			Expect(os.WriteFile(targetPath, staleContent, 0600)).To(Succeed())

			editedTarget := filepath.Join(configDir, filepath.FromSlash(editedRelPath))
			editedContent := []byte("name: git\ndescription: User edited git\ncategory: development\n")
			Expect(os.WriteFile(editedTarget, editedContent, 0600)).To(Succeed())

			deletedTarget := filepath.Join(configDir, filepath.FromSlash(deletedRelPath))
			Expect(os.Remove(deletedTarget)).To(Succeed())

			manifest := readManifest(configDir)
			manifest.Files[relPath] = staleHash
			manifest.Files[editedRelPath] = "1111111111111111111111111111111111111111111111111111111111111111"
			manifest.Files[deletedRelPath] = "2222222222222222222222222222222222222222222222222222222222222222"
			writeManifest(configDir, manifest)

			updated, err := config.RefreshShippedConfig(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(updated).To(ConsistOf(relPath))

			refreshed, err := os.ReadFile(targetPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(refreshed).To(Equal(shippedBytes))

			stillEdited, err := os.ReadFile(editedTarget)
			Expect(err).NotTo(HaveOccurred())
			Expect(stillEdited).To(Equal(editedContent))

			Expect(deletedTarget).NotTo(BeAnExistingFile())

			updatedManifest := readManifest(configDir)
			Expect(updatedManifest.Files).To(HaveKeyWithValue(relPath, shippedHash))
			Expect(updatedManifest.Files).To(HaveKeyWithValue(editedRelPath, "1111111111111111111111111111111111111111111111111111111111111111"))
			Expect(updatedManifest.Files).To(HaveKeyWithValue(deletedRelPath, "2222222222222222222222222222222222222222222222222222222222222222"))

			// Second run is a no-op once refreshed.
			again, err := config.RefreshShippedConfig(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(BeEmpty())
		})

		It("writes shipped files that are new since the manifest was recorded", func() {
			// An older CLI never shipped this file, so its manifest has no entry.
			const newRelPath = "applications/development/bubblewrap.yaml"
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			newTarget := filepath.Join(configDir, filepath.FromSlash(newRelPath))
			Expect(os.Remove(newTarget)).To(Succeed())
			manifest := readManifest(configDir)
			delete(manifest.Files, newRelPath)
			writeManifest(configDir, manifest)

			updated, err := config.RefreshShippedConfig(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(updated).To(ConsistOf(newRelPath))
			shipped, err := shipconfig.Files.ReadFile(newRelPath)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadFile(newTarget)).To(Equal(shipped))
			Expect(readManifest(configDir).Files).To(HaveKeyWithValue(newRelPath, testSHA256Hex(shipped)))
		})
	})

	Describe("PreviewShippedConfig", func() {
		const (
			editedRelPath  = "applications/development/git.yaml"
			deletedRelPath = "applications/development/curl.yaml"
			newRelPath     = "applications/development/bubblewrap.yaml"
			absentDirRel   = "applications/browsers"
		)

		BeforeEach(func() {
			DeferCleanup(func() {
				configoverlay.Set(nil)
			})
		})

		snapshotDir := func(root string) map[string][]byte {
			snap := map[string][]byte{}
			err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				snap[filepath.ToSlash(rel)] = data
				return nil
			})
			Expect(err).NotTo(HaveOccurred())
			return snap
		}

		setupMixedUpgradeTree := func(home string) string {
			dir := (&config.CrossPlatformSettings{HomeDir: home}).GetConfigDir()
			Expect(config.WriteDefaultConfig(dir)).To(Succeed())

			// 1. Stale unedited file (tracked hash matches disk).
			staleTarget := filepath.Join(dir, filepath.FromSlash(relPath))
			staleContent := []byte("name: Build Essential\ndescription: Previous shipped version\ncategory: Development Tools\ninstall:\n  - provider: apt\n    apt:\n      packages:\n        - build-essential\n")
			staleHash := testSHA256Hex(staleContent)
			Expect(os.WriteFile(staleTarget, staleContent, 0600)).To(Succeed())

			// 2. Edited file (disk hash differs from manifest).
			editedTarget := filepath.Join(dir, filepath.FromSlash(editedRelPath))
			editedContent := []byte("name: git\ndescription: User edited git\ncategory: development\ninstall:\n  - provider: apt\n    apt:\n      packages:\n        - git\n")
			Expect(os.WriteFile(editedTarget, editedContent, 0600)).To(Succeed())

			// 3. Deleted tracked file (absent on disk, still tracked in manifest).
			deletedTarget := filepath.Join(dir, filepath.FromSlash(deletedRelPath))
			Expect(os.Remove(deletedTarget)).To(Succeed())

			// 4. New shipped file in an existing directory (absent on disk and manifest).
			newTarget := filepath.Join(dir, filepath.FromSlash(newRelPath))
			Expect(os.Remove(newTarget)).To(Succeed())

			// 5. New shipped files whose subdirectory is completely absent on disk.
			Expect(os.RemoveAll(filepath.Join(dir, filepath.FromSlash(absentDirRel)))).To(Succeed())

			manifest := readManifest(dir)
			manifest.Files[relPath] = staleHash
			manifest.Files[editedRelPath] = "1111111111111111111111111111111111111111111111111111111111111111"
			manifest.Files[deletedRelPath] = "2222222222222222222222222222222222222222222222222222222222222222"
			delete(manifest.Files, newRelPath)
			for key := range manifest.Files {
				if strings.HasPrefix(key, absentDirRel+"/") {
					delete(manifest.Files, key)
				}
			}
			writeManifest(dir, manifest)

			return dir
		}

		It("loads the exact same applications as RefreshShippedConfig without modifying disk", func() {
			previewHome := GinkgoT().TempDir()
			realHome := GinkgoT().TempDir()

			testhelper.SetProfileEnv(GinkgoT(), previewHome)
			previewDir := setupMixedUpgradeTree(previewHome)
			beforePreview := snapshotDir(previewDir)

			previewUpdated, err := config.PreviewShippedConfig(previewDir)
			Expect(err).NotTo(HaveOccurred())
			previewSettings, err := config.LoadCrossPlatformSettingsContext(context.Background(), previewHome)
			Expect(err).NotTo(HaveOccurred())

			// Preview must not touch any file or the manifest on disk.
			Expect(snapshotDir(previewDir)).To(Equal(beforePreview))

			// Clear overlay before running the real refresh on an identical tree.
			configoverlay.Set(nil)

			testhelper.SetProfileEnv(GinkgoT(), realHome)
			realDir := setupMixedUpgradeTree(realHome)

			realUpdated, err := config.RefreshShippedConfig(realDir)
			Expect(err).NotTo(HaveOccurred())
			realSettings, err := config.LoadCrossPlatformSettingsContext(context.Background(), realHome)
			Expect(err).NotTo(HaveOccurred())

			Expect(previewUpdated).To(Equal(realUpdated))
			Expect(previewSettings.GetAllApps()).To(Equal(realSettings.GetAllApps()))

			// Spot-check each case explicitly.
			gitApp, err := previewSettings.GetApplicationByName("git")
			Expect(err).NotTo(HaveOccurred())
			Expect(gitApp.Description).To(Equal("User edited git"))

			_, err = previewSettings.GetApplicationByName("curl")
			Expect(err).To(HaveOccurred())

			_, err = previewSettings.GetApplicationByName("bubblewrap")
			Expect(err).NotTo(HaveOccurred())

			_, err = previewSettings.GetApplicationByName("google-chrome")
			Expect(err).NotTo(HaveOccurred())
		})

		It("loads newly shipped files when the entire applications directory is absent on disk", func() {
			setupMissingAppsDir := func(home string) string {
				dir := (&config.CrossPlatformSettings{HomeDir: home}).GetConfigDir()
				Expect(config.WriteDefaultConfig(dir)).To(Succeed())
				Expect(os.RemoveAll(filepath.Join(dir, "applications"))).To(Succeed())
				manifest := readManifest(dir)
				for key := range manifest.Files {
					if strings.HasPrefix(key, "applications/") {
						delete(manifest.Files, key)
					}
				}
				writeManifest(dir, manifest)
				return dir
			}

			previewHome := GinkgoT().TempDir()
			realHome := GinkgoT().TempDir()

			testhelper.SetProfileEnv(GinkgoT(), previewHome)
			previewDir := setupMissingAppsDir(previewHome)
			beforePreview := snapshotDir(previewDir)

			previewUpdated, err := config.PreviewShippedConfig(previewDir)
			Expect(err).NotTo(HaveOccurred())
			previewSettings, err := config.LoadCrossPlatformSettingsContext(context.Background(), previewHome)
			Expect(err).NotTo(HaveOccurred())

			Expect(filepath.Join(previewDir, "applications")).NotTo(BeADirectory())
			Expect(snapshotDir(previewDir)).To(Equal(beforePreview))

			configoverlay.Set(nil)

			testhelper.SetProfileEnv(GinkgoT(), realHome)
			realDir := setupMissingAppsDir(realHome)

			realUpdated, err := config.RefreshShippedConfig(realDir)
			Expect(err).NotTo(HaveOccurred())
			realSettings, err := config.LoadCrossPlatformSettingsContext(context.Background(), realHome)
			Expect(err).NotTo(HaveOccurred())

			Expect(previewUpdated).To(Equal(realUpdated))
			Expect(previewSettings.GetAllApps()).To(Equal(realSettings.GetAllApps()))
		})
	})

	Describe("LoadSettingsForOverwrite", func() {
		snapshotTree := func(root string) map[string][]byte {
			snap := map[string][]byte{}
			err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				if entry.IsDir() {
					return nil
				}
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				snap[filepath.ToSlash(rel)] = data
				return nil
			})
			Expect(err).NotTo(HaveOccurred())
			return snap
		}

		It("succeeds with a malformed shipped file and leaves the real tree byte-identical", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			malformed := []byte(":\n\tbroken: [\n")
			Expect(os.WriteFile(targetPath, malformed, 0600)).To(Succeed())

			before := snapshotTree(configDir)

			loaded, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))

			Expect(snapshotTree(configDir)).To(Equal(before))
		})

		It("fails for a malformed non-shipped file and reports the real path, not the temp path", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken-shipped: [\n"), 0600)).To(Succeed())

			customPath := filepath.Join(configDir, "applications", "development", "my-tool.yaml")
			Expect(os.WriteFile(customPath, []byte(":\n\tbroken-custom: [\n"), 0600)).To(Succeed())

			before := snapshotTree(configDir)

			_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(customPath))
			Expect(err.Error()).NotTo(ContainSubstring("devex-overwrite-stage-"))
			Expect(snapshotTree(configDir)).To(Equal(before))
		})

		It("preserves context cancellation for errors.Is", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			_, err := config.LoadSettingsForOverwrite(ctx, homeDir)
			Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		})

		createSymlink := func(target, linkPath string) {
			GinkgoHelper()
			Expect(os.MkdirAll(filepath.Dir(linkPath), 0750)).To(Succeed())
			if err := os.Symlink(target, linkPath); err != nil {
				if runtime.GOOS == "windows" {
					Skip("symlinks require elevated privileges on Windows: " + err.Error())
				}
				Expect(err).NotTo(HaveOccurred())
			}
		}

		DescribeTable("ignores symlinks that the normal config loader ignores",
			func(relLink string, makeTarget func() string) {
				Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
				Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

				createSymlink(makeTarget(), filepath.Join(configDir, filepath.FromSlash(relLink)))

				loaded, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
				Expect(err).NotTo(HaveOccurred())
				Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
			},
			Entry("non-YAML symlink to a directory",
				"applications/README",
				func() string { return GinkgoT().TempDir() },
			),
			Entry("dangling Emacs lockfile symlink",
				"applications/development/.#my-tool.yaml",
				func() string { return filepath.Join(GinkgoT().TempDir(), "missing-target") },
			),
			Entry("dangling YAML symlink where the loader reads no files",
				"desktop/ignored.yaml",
				func() string { return filepath.Join(GinkgoT().TempDir(), "missing-target") },
			),
			Entry("symlinked directory containing malformed YAML",
				"applications/mine",
				func() string {
					dir := GinkgoT().TempDir()
					Expect(os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())
					return dir
				},
			),
		)

		It("loads a valid YAML symlink pointing outside the config tree", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

			externalFile := filepath.Join(GinkgoT().TempDir(), "my-tool.yaml")
			validApp := []byte("name: my-tool\ndescription: Custom symlinked tool\ncategory: Development Tools\ninstall:\n  - provider: apt\n    apt:\n      packages:\n        - my-tool\n")
			Expect(os.WriteFile(externalFile, validApp, 0600)).To(Succeed())

			linkPath := filepath.Join(configDir, "applications", "development", "my-tool.yaml")
			createSymlink(externalFile, linkPath)

			loaded, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "my-tool")))
		})

		It("fails for a YAML symlink to a malformed file and reports the path in the config tree", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

			externalFile := filepath.Join(GinkgoT().TempDir(), "malformed.yaml")
			Expect(os.WriteFile(externalFile, []byte(":\n\tbroken-symlink: [\n"), 0600)).To(Succeed())

			linkPath := filepath.Join(configDir, "applications", "development", "my-tool.yaml")
			createSymlink(externalFile, linkPath)

			_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(linkPath))
			Expect(err.Error()).NotTo(ContainSubstring("devex-overwrite-stage-"))
			Expect(err.Error()).NotTo(ContainSubstring("is a symbolic link"))
		})

		It("fails for a dangling YAML symlink and reports the path in the config tree", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

			linkPath := filepath.Join(configDir, "applications", "development", "my-tool.yaml")
			createSymlink(filepath.Join(GinkgoT().TempDir(), "does-not-exist.yaml"), linkPath)

			_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(linkPath))
			Expect(err.Error()).NotTo(ContainSubstring("devex-overwrite-stage-"))
			Expect(err.Error()).NotTo(ContainSubstring("is a symbolic link"))
		})

		It("validates the active environment through a symlinked directory", func() {
			GinkgoT().Setenv("DEVEX_ENV", "review")
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

			linkPath := filepath.Join(configDir, "environments", "review")
			externalDir := GinkgoT().TempDir()
			createSymlink(externalDir, linkPath)
			_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())

			Expect(os.MkdirAll(filepath.Join(externalDir, "applications"), 0750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(externalDir, "applications", "my-tool.yaml"), []byte("broken: [\n"), 0600)).To(Succeed())
			_, err = config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).To(MatchError(ContainSubstring(filepath.Join(linkPath, "applications", "my-tool.yaml"))))
		})

		It("reads the repaired copy through a relative symlink to the malformed shipped file", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())
			createSymlink(filepath.Base(targetPath), filepath.Join(filepath.Dir(targetPath), "alias.yaml"))

			_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
		})

		It("reads the repaired copy through a symlink to a shipped file that is itself a symlink", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.Remove(targetPath)).To(Succeed())
			malformed := filepath.Join(configDir, "desktop", "local.yaml")
			Expect(os.WriteFile(malformed, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())
			createSymlink(filepath.Join("..", "..", "desktop", "local.yaml"), targetPath)
			createSymlink(filepath.Base(targetPath), filepath.Join(filepath.Dir(targetPath), "alias.yaml"))

			_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
		})

		DescribeTable("validates a symlink in place of a shipped directory without touching its target",
			func(relLink string, matchErr OmegaMatcher) {
				Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
				Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())
				externalDir := GinkgoT().TempDir()
				kept := filepath.Join(externalDir, "kept.yaml")
				Expect(os.WriteFile(kept, []byte("name: kept\n"), 0600)).To(Succeed())
				linkPath := filepath.Join(configDir, filepath.FromSlash(relLink))
				Expect(os.RemoveAll(filepath.Join(filepath.Dir(linkPath), strings.ToLower(filepath.Base(linkPath))))).To(Succeed())
				createSymlink(externalDir, linkPath)

				_, err := config.LoadSettingsForOverwrite(context.Background(), homeDir)
				Expect(err).To(matchErr)
				Expect(snapshotTree(externalDir)).To(Equal(map[string][]byte{"kept.yaml": []byte("name: kept\n")}))
			},
			Entry("which the configuration can do without", "applications/databases", Not(HaveOccurred())),
			Entry("which the configuration needs", "applications/development", HaveOccurred()),
			Entry("with different case", "applications/Databases", Not(HaveOccurred())),
		)

		It("keeps StageConfigTier rejecting symlinks", func() {
			Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			Expect(os.WriteFile(targetPath, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

			linkPath := filepath.Join(configDir, "applications", "README")
			createSymlink(GinkgoT().TempDir(), linkPath)

			err := config.StageConfigTier(context.Background(), configDir, GinkgoT().TempDir(), true)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("is a symbolic link"))
		})
	})
})
