package utils_test

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Hook scope guard restore", func() {
	var dir, rc, other string

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		rc = filepath.Join(dir, ".bashrc")
		other = filepath.Join(dir, "notes.txt")
		Expect(os.WriteFile(rc, []byte("# mine\n"), 0o644)).To(Succeed())
		Expect(os.WriteFile(other, []byte("unrelated\n"), 0o644)).To(Succeed())
	})

	It("refuses to write through a hard link that replaced the file", func() {
		err := utils.RestoreContent(rc, []byte("# mine\n"), func() error {
			if err := os.Remove(rc); err != nil {
				return err
			}
			return os.Link(other, rc)
		})
		Expect(err).To(MatchError(ContainSubstring("hard link")))
		Expect(os.ReadFile(other)).To(Equal([]byte("unrelated\n")))
	})

	It("restores a file that was rewritten in place", func() {
		err := utils.RestoreContent(rc, []byte("# mine\n"), func() error {
			return os.WriteFile(rc, []byte("export X=1\n"), 0o644)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(rc)).To(Equal([]byte("# mine\n")))
	})

	It("restores a file the hook replaced with a new single-name file", func() {
		err := utils.RestoreContent(rc, []byte("# mine\n"), func() error {
			if err := os.Remove(rc); err != nil {
				return err
			}
			return os.WriteFile(rc, []byte("export X=1\n"), 0o644)
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(rc)).To(Equal([]byte("# mine\n")))
	})
})
