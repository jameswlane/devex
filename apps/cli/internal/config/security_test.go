package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Config Security Functions", func() {
	Describe("isValidFilename", func() {
		Context("with valid filenames", func() {
			It("should accept standard yaml files", func() {
				Expect(isValidFilename("config.yaml")).To(BeTrue())
				Expect(isValidFilename("app.yml")).To(BeTrue())
				Expect(isValidFilename("00-priority.yaml")).To(BeTrue())
				Expect(isValidFilename("database_config.yaml")).To(BeTrue())
				Expect(isValidFilename("multi-word-config.yaml")).To(BeTrue())
			})

			It("should accept files with version numbers", func() {
				Expect(isValidFilename("config-v1.2.3.yaml")).To(BeTrue())
				Expect(isValidFilename("app-2.0.yaml")).To(BeTrue())
			})
		})

		Context("with invalid filenames", func() {
			It("should reject empty filenames", func() {
				Expect(isValidFilename("")).To(BeFalse())
			})

			It("should reject files without yaml extensions", func() {
				Expect(isValidFilename("config.txt")).To(BeFalse())
				Expect(isValidFilename("config.json")).To(BeFalse())
				Expect(isValidFilename("config")).To(BeFalse())
			})

			It("should reject path traversal attempts", func() {
				Expect(isValidFilename("../config.yaml")).To(BeFalse())
				Expect(isValidFilename("../../etc/passwd.yaml")).To(BeFalse())
				Expect(isValidFilename("..\\config.yaml")).To(BeFalse())
			})

			It("should reject filenames that are too long", func() {
				longName := string(make([]byte, 300)) + ".yaml"
				Expect(isValidFilename(longName)).To(BeFalse())
			})

			It("should reject filenames starting with special characters", func() {
				Expect(isValidFilename(".hidden.yaml")).To(BeFalse())
				Expect(isValidFilename("-config.yaml")).To(BeFalse())
			})

			It("should reject filenames with dangerous characters", func() {
				Expect(isValidFilename("config;rm -rf.yaml")).To(BeFalse())
				Expect(isValidFilename("config|cat.yaml")).To(BeFalse())
				Expect(isValidFilename("config&evil.yaml")).To(BeFalse())
			})
		})
	})

	Describe("isValidConfigPath", func() {
		Context("with valid paths", func() {
			It("should accept absolute paths", func() {
				Expect(isValidConfigPath("/home/user/.devex/config")).To(BeTrue())
				Expect(isValidConfigPath("/usr/local/share/devex/config")).To(BeTrue())
			})

			It("should accept relative paths without traversal", func() {
				Expect(isValidConfigPath("config/apps")).To(BeTrue())
				Expect(isValidConfigPath("./config/apps")).To(BeTrue())
			})
		})

		Context("with invalid paths", func() {
			It("should reject empty paths", func() {
				Expect(isValidConfigPath("")).To(BeFalse())
			})

			It("should reject path traversal attempts", func() {
				Expect(isValidConfigPath("../config")).To(BeFalse())
				Expect(isValidConfigPath("../../etc")).To(BeFalse())
				Expect(isValidConfigPath("config/../../../etc")).To(BeFalse())
				Expect(isValidConfigPath("..\\config")).To(BeFalse())
			})

			It("should reject paths with traversal after cleaning", func() {
				Expect(isValidConfigPath("config/./../../etc")).To(BeFalse())
			})
		})
	})

	Describe("isYamlFile", func() {
		It("should identify YAML files correctly", func() {
			Expect(isYamlFile("config.yaml")).To(BeTrue())
			Expect(isYamlFile("app.yml")).To(BeTrue())
		})

		It("should reject non-YAML files", func() {
			Expect(isYamlFile("config.json")).To(BeFalse())
			Expect(isYamlFile("config.txt")).To(BeFalse())
			Expect(isYamlFile("config")).To(BeFalse())
		})
	})
})

var _ = Describe("Directory Loading Error Handling", func() {
	var tempDir string

	BeforeEach(func() {
		var err error
		tempDir, err = os.MkdirTemp("", "devex-config-test")
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		os.RemoveAll(tempDir)
	})

	Describe("loadYamlFileToViper", func() {
		Context("with malformed YAML files", func() {
			It("should handle empty files", func() {
				emptyFile := filepath.Join(tempDir, "empty.yaml")
				os.WriteFile(emptyFile, []byte(""), 0644)

				_, err := loadYamlFileToViper(emptyFile)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("is empty"))
			})

			It("should handle invalid YAML syntax", func() {
				invalidFile := filepath.Join(tempDir, "invalid.yaml")
				os.WriteFile(invalidFile, []byte("invalid: yaml: content: ["), 0644)

				_, err := loadYamlFileToViper(invalidFile)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to parse YAML"))
			})

			It("should handle files with only whitespace", func() {
				whitespaceFile := filepath.Join(tempDir, "whitespace.yaml")
				os.WriteFile(whitespaceFile, []byte("   \n\t  \n"), 0644)

				_, err := loadYamlFileToViper(whitespaceFile)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("is empty"))
			})
		})

		Context("with permission issues", func() {
			It("should handle unreadable files", func() {
				if runtime.GOOS == "windows" {
					Skip("POSIX 0000 file mode does not prevent owner reads on Windows")
				}
				unreadableFile := filepath.Join(tempDir, "unreadable.yaml")
				os.WriteFile(unreadableFile, []byte("test: value"), 0000)

				_, err := loadYamlFileToViper(unreadableFile)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to read file"))

				// Clean up
				os.Chmod(unreadableFile, 0644)
			})
		})
	})
})

var _ = Describe("Recursive Directory Loading", func() {
	var tempDir string

	BeforeEach(func() {
		var err error
		tempDir, err = os.MkdirTemp("", "devex-recursive-test")
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		os.RemoveAll(tempDir)
	})

	Describe("getDirectoryFilesRecursive", func() {
		Context("with nested directory structure", func() {
			BeforeEach(func() {
				// Create nested directory structure
				subDir1 := filepath.Join(tempDir, "level1")
				subDir2 := filepath.Join(tempDir, "level1", "level2")
				subDir3 := filepath.Join(tempDir, "level1", "level2", "level3")

				os.MkdirAll(subDir3, 0755)

				// Create files at different levels
				os.WriteFile(filepath.Join(tempDir, "root.yaml"), []byte("root: config"), 0644)
				os.WriteFile(filepath.Join(subDir1, "level1.yaml"), []byte("level1: config"), 0644)
				os.WriteFile(filepath.Join(subDir2, "level2.yaml"), []byte("level2: config"), 0644)
				os.WriteFile(filepath.Join(subDir3, "level3.yaml"), []byte("level3: config"), 0644)

				// Add some non-YAML files to test filtering
				os.WriteFile(filepath.Join(subDir1, "ignore.txt"), []byte("ignore"), 0644)
				os.WriteFile(filepath.Join(subDir2, "README.md"), []byte("readme"), 0644)
			})

			It("should find all YAML files within depth limit", func() {
				files, err := getDirectoryFilesRecursive(tempDir, 2)
				Expect(err).ToNot(HaveOccurred())
				Expect(files).To(HaveLen(3))
				Expect(files).To(ContainElements("root.yaml", "level1/level1.yaml", "level1/level2/level2.yaml"))
			})

			It("should respect depth limit", func() {
				files, err := getDirectoryFilesRecursive(tempDir, 1)
				Expect(err).ToNot(HaveOccurred())
				Expect(files).To(HaveLen(2))
				Expect(files).To(ContainElements("root.yaml", "level1/level1.yaml"))
			})

			It("should work with depth 0 (root level only)", func() {
				files, err := getDirectoryFilesRecursive(tempDir, 0)
				Expect(err).ToNot(HaveOccurred())
				Expect(files).To(HaveLen(1))
				Expect(files).To(ContainElement("root.yaml"))
			})

			It("should return sorted results", func() {
				// Create files that would be unsorted naturally
				subDir := filepath.Join(tempDir, "apps")
				os.MkdirAll(subDir, 0755)
				os.WriteFile(filepath.Join(subDir, "zz-last.yaml"), []byte("last"), 0644)
				os.WriteFile(filepath.Join(subDir, "aa-first.yaml"), []byte("first"), 0644)
				os.WriteFile(filepath.Join(subDir, "bb-middle.yaml"), []byte("middle"), 0644)

				files, err := getDirectoryFilesRecursive(tempDir, 1)
				Expect(err).ToNot(HaveOccurred())

				// Check that files starting with 'apps/' are properly sorted
				var appFiles []string
				for _, file := range files {
					if strings.HasPrefix(file, "apps/") {
						appFiles = append(appFiles, file)
					}
				}
				Expect(appFiles).To(Equal([]string{
					"apps/aa-first.yaml",
					"apps/bb-middle.yaml",
					"apps/zz-last.yaml",
				}))
			})
		})

		Context("with invalid inputs", func() {
			It("should reject negative depth", func() {
				_, err := getDirectoryFilesRecursive(tempDir, -1)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("maxDepth must be non-negative"))
			})

			It("should handle path traversal attempts", func() {
				_, err := getDirectoryFilesRecursive("../../../etc", 1)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("invalid directory path"))
			})

			It("should handle non-existent directories", func() {
				nonExistent := filepath.Join(tempDir, "nonexistent")
				_, err := getDirectoryFilesRecursive(nonExistent, 1)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("failed to access directory"))
			})
		})

		Context("with permission issues", func() {
			It("should continue walking when encountering permission errors", func() {
				if runtime.GOOS == "windows" {
					Skip("POSIX 0000 directory mode does not prevent owner reads on Windows")
				}
				// Create accessible and inaccessible directories
				accessibleDir := filepath.Join(tempDir, "accessible")
				inaccessibleDir := filepath.Join(tempDir, "inaccessible")

				os.MkdirAll(accessibleDir, 0755)
				os.MkdirAll(inaccessibleDir, 0755)

				os.WriteFile(filepath.Join(accessibleDir, "good.yaml"), []byte("good"), 0644)
				os.WriteFile(filepath.Join(inaccessibleDir, "bad.yaml"), []byte("bad"), 0644)

				// Remove read permissions from inaccessible directory
				os.Chmod(inaccessibleDir, 0000)

				files, err := getDirectoryFilesRecursive(tempDir, 1)
				Expect(err).ToNot(HaveOccurred())
				Expect(files).To(ContainElement("accessible/good.yaml"))
				// Should not contain files from inaccessible directory due to permission error

				// Clean up permissions for removal
				os.Chmod(inaccessibleDir, 0755)
			})
		})

		Context("with filename validation", func() {
			BeforeEach(func() {
				subDir := filepath.Join(tempDir, "validation")
				os.MkdirAll(subDir, 0755)

				// Create valid and invalid files
				os.WriteFile(filepath.Join(subDir, "valid.yaml"), []byte("valid"), 0644)
				os.WriteFile(filepath.Join(subDir, "invalid;dangerous.yaml"), []byte("dangerous"), 0644)
				os.WriteFile(filepath.Join(subDir, "..traversal.yaml"), []byte("traversal"), 0644)
			})

			It("should only include files with valid names", func() {
				files, err := getDirectoryFilesRecursive(tempDir, 1)
				Expect(err).ToNot(HaveOccurred())

				var validationFiles []string
				for _, file := range files {
					if strings.HasPrefix(file, "validation/") {
						validationFiles = append(validationFiles, file)
					}
				}

				Expect(validationFiles).To(HaveLen(1))
				Expect(validationFiles).To(ContainElement("validation/valid.yaml"))
			})
		})
	})
})
