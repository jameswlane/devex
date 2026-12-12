package setup

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Git plugin boundary", func() {
	It("keeps git config commands out of non-test CLI code", func() {
		direct := regexp.MustCompile("[\"`]git[\"`]\\s*,\\s*[\"`]config[\"`]")
		var violations []string
		root := filepath.Join(setupRepoRoot(), "apps", "cli")
		Expect(filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if direct.Match(data) {
				violations = append(violations, path)
			}
			return err
		})).To(Succeed())
		Expect(violations).To(BeEmpty())
	})
})
