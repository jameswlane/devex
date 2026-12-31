package settingsfile

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = It("puts both originals back when the second staged folder is missing", func() {
	dir := GinkgoT().TempDir()
	for _, name := range []string{"one/old", "two/old", "stage/one/new"} {
		Expect(os.MkdirAll(filepath.Join(dir, name), 0o700)).To(Succeed())
	}
	Expect(replaceFolders(dir, filepath.Join(dir, "stage"), []string{"one", "two"})).To(HaveOccurred())
	Expect(filepath.Join(dir, "one/old")).To(BeADirectory())
	Expect(filepath.Join(dir, "two/old")).To(BeADirectory())
})
