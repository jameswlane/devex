package commands_test

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/installers/utilities"
)

var _ = Describe("Validation Functions", func() {
	Describe("ValidatePath", func() {
		var tempDir string

		BeforeEach(func() {
			var err error
			tempDir, err = os.MkdirTemp("", "validation-test-*")
			Expect(err).ToNot(HaveOccurred())
		})

		AfterEach(func() {
			if tempDir != "" {
				os.RemoveAll(tempDir)
			}
		})

		It("accepts paths within the base directory", func() {
			validPath := filepath.Join(tempDir, "subdir", "file.txt")
			err := utilities.ValidatePath(validPath, tempDir)
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects directory traversal attempts", func() {
			maliciousPath := filepath.Join(tempDir, "..", "..", "etc", "passwd")
			err := utilities.ValidatePath(maliciousPath, tempDir)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("path traversal detected"))
		})

		It("rejects paths with .. components", func() {
			maliciousPath := tempDir + "/../../../etc/passwd"
			err := utilities.ValidatePath(maliciousPath, tempDir)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("path traversal detected"))
		})

		It("handles relative paths correctly", func() {
			err := utilities.ValidatePath("subdir/file.txt", tempDir)
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects relative paths with traversal", func() {
			err := utilities.ValidatePath("../../../etc/passwd", tempDir)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("path traversal detected"))
		})
	})
})
