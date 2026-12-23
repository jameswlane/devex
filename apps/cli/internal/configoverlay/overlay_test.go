package configoverlay_test

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
)

func hashHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func embeddedFileInfo(relPath string) fs.FileInfo {
	f, err := shipconfig.Files.Open(relPath)
	Expect(err).NotTo(HaveOccurred())
	defer f.Close()
	info, err := f.Stat()
	Expect(err).NotTo(HaveOccurred())
	return info
}

var _ = Describe("ConfigOverlay", func() {
	var tempDir string

	BeforeEach(func() {
		tempDir = GinkgoT().TempDir()
		DeferCleanup(func() {
			configoverlay.Set(nil)
		})
	})

	It("returns shipped content for a replaced file while disk content still matches its hash", func() {
		target := filepath.Join(tempDir, "applications", "development", "git.yaml")
		Expect(os.MkdirAll(filepath.Dir(target), 0750)).To(Succeed())
		oldBytes := []byte("name: git\ndescription: old\n")
		newBytes := []byte("name: git\ndescription: refreshed\n")
		Expect(os.WriteFile(target, oldBytes, 0600)).To(Succeed())

		configoverlay.Set(map[string]configoverlay.File{
			target: {
				Content:      newBytes,
				Info:         embeddedFileInfo("applications/development/git.yaml"),
				ReplacesHash: hashHex(oldBytes),
			},
		})

		got, err := configoverlay.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(newBytes))

		info, err := configoverlay.Stat(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Size()).To(Equal(int64(len(oldBytes))))

		// Replaced files are not listed as newly added.
		Expect(configoverlay.Added(filepath.Join(tempDir, "applications"))).To(BeEmpty())
	})

	It("returns disk content when a replaced file is edited after Set", func() {
		target := filepath.Join(tempDir, "applications", "development", "git.yaml")
		Expect(os.MkdirAll(filepath.Dir(target), 0750)).To(Succeed())
		oldBytes := []byte("name: git\ndescription: old\n")
		newBytes := []byte("name: git\ndescription: refreshed\n")
		editedBytes := []byte("name: git\ndescription: edited by user\n")
		Expect(os.WriteFile(target, oldBytes, 0600)).To(Succeed())

		configoverlay.Set(map[string]configoverlay.File{
			target: {
				Content:      newBytes,
				Info:         embeddedFileInfo("applications/development/git.yaml"),
				ReplacesHash: hashHex(oldBytes),
			},
		})

		Expect(os.WriteFile(target, editedBytes, 0600)).To(Succeed())

		got, err := configoverlay.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(editedBytes))
	})

	It("returns shipped content, metadata, and Added entries for a new file absent on disk", func() {
		appsDir := filepath.Join(tempDir, "applications")
		target := filepath.Join(appsDir, "development", "bubblewrap.yaml")
		shippedBytes := []byte("name: bubblewrap\ndescription: new shipped app\n")
		shippedInfo := embeddedFileInfo("applications/development/bubblewrap.yaml")

		configoverlay.Set(map[string]configoverlay.File{
			target: {
				Content: shippedBytes,
				Info:    shippedInfo,
			},
		})

		got, err := configoverlay.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(shippedBytes))

		info, err := configoverlay.Stat(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Name()).To(Equal(shippedInfo.Name()))
		Expect(info.Size()).To(Equal(shippedInfo.Size()))

		Expect(configoverlay.Added(appsDir)).To(Equal([]string{"development/bubblewrap.yaml"}))
		Expect(configoverlay.Added(filepath.Join(tempDir, "other"))).To(BeEmpty())
	})

	It("returns disk content and omits from Added when a new file later appears on disk", func() {
		appsDir := filepath.Join(tempDir, "applications")
		target := filepath.Join(appsDir, "development", "bubblewrap.yaml")
		shippedBytes := []byte("name: bubblewrap\ndescription: new shipped app\n")
		diskBytes := []byte("name: bubblewrap\ndescription: created by user\n")

		configoverlay.Set(map[string]configoverlay.File{
			target: {
				Content: shippedBytes,
				Info:    embeddedFileInfo("applications/development/bubblewrap.yaml"),
			},
		})

		Expect(os.MkdirAll(filepath.Dir(target), 0750)).To(Succeed())
		Expect(os.WriteFile(target, diskBytes, 0600)).To(Succeed())

		got, err := configoverlay.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(diskBytes))

		info, err := configoverlay.Stat(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Size()).To(Equal(int64(len(diskBytes))))

		Expect(configoverlay.Added(appsDir)).To(BeEmpty())
	})

	It("falls back to disk operations when no entry exists", func() {
		existing := filepath.Join(tempDir, "existing.yaml")
		existingBytes := []byte("name: existing\n")
		Expect(os.WriteFile(existing, existingBytes, 0600)).To(Succeed())

		missing := filepath.Join(tempDir, "missing.yaml")

		got, err := configoverlay.ReadFile(existing)
		Expect(err).NotTo(HaveOccurred())
		Expect(got).To(Equal(existingBytes))

		info, err := configoverlay.Stat(existing)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Size()).To(Equal(int64(len(existingBytes))))

		_, err = configoverlay.ReadFile(missing)
		Expect(err).To(MatchError(os.ErrNotExist))

		_, err = configoverlay.Stat(missing)
		Expect(err).To(MatchError(os.ErrNotExist))

		Expect(configoverlay.Added(tempDir)).To(BeEmpty())
	})
})
