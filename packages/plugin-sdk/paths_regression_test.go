package sdk_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Directory policy regression guard", func() {
	It("forbids legacy ~/.devex home paths in production code", func() {
		_, source, _, ok := runtime.Caller(0)
		Expect(ok).To(BeTrue())
		repo := filepath.Clean(filepath.Join(filepath.Dir(source), "../.."))
		if _, err := os.Stat(filepath.Join(repo, "apps/cli")); os.IsNotExist(err) {
			Skip("monorepo guard only applies in a DevEx checkout")
		}
		// The project-scoped PROJECT/.devex directory is defined once here; it is
		// not the legacy home directory.
		allowed := map[string]bool{
			filepath.Join(repo, "apps/cli/internal/skillpacks/lock.go"): true,
		}
		hardcoded := regexp.MustCompile(`(?:"|/|\\|~)\.devex(?:"|/|\\)`)
		var violations []string
		for _, base := range []string{"apps/cli", "packages"} {
			Expect(filepath.WalkDir(filepath.Join(repo, base), func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.IsDir() {
					if entry.Name() == "node_modules" || entry.Name() == "dist" {
						return filepath.SkipDir
					}
					return nil
				}
				if (!strings.HasSuffix(path, ".go") && entry.Name() != "Taskfile.yml") || strings.HasSuffix(path, "_test.go") || allowed[path] {
					return nil
				}
				content, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if hardcoded.Match(content) {
					rel, _ := filepath.Rel(repo, path)
					violations = append(violations, rel)
				}
				return nil
			})).To(Succeed())
		}
		Expect(violations).To(BeEmpty(), "use the shared paths package; legacy ~/.devex literals are forbidden in production code (only apps/cli/internal/skillpacks/lock.go may define PROJECT/.devex)")
	})
})
