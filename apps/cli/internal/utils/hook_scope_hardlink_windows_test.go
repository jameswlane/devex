//go:build windows

package utils_test

import (
	"os"
	"path/filepath"
	"syscall"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Hook scope guard restore on Windows", func() {
	It("fails closed when the file identity can no longer be read", func() {
		rc := filepath.Join(GinkgoT().TempDir(), ".bashrc")
		Expect(os.WriteFile(rc, []byte("# mine\n"), 0o644)).To(Succeed())

		var held syscall.Handle
		DeferCleanup(func() {
			if held != 0 {
				_ = syscall.CloseHandle(held)
			}
		})
		err := utils.RestoreContent(rc, []byte("# mine\n"), func() error {
			name, err := syscall.UTF16PtrFromString(rc)
			if err != nil {
				return err
			}
			// Share mode 0: Stat still works, but no one else can open the file.
			held, err = syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil,
				syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
			return err
		})
		Expect(err).To(MatchError(ContainSubstring("hard link")))
	})
})
