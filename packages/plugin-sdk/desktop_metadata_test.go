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
	"go.yaml.in/yaml/v3"
)

var _ = Describe("Desktop plugin metadata supports", func() {
	It("matches command-backed supports keys and keeps sdk_version consistent across desktop plugins", func() {
		_, source, _, ok := runtime.Caller(0)
		Expect(ok).To(BeTrue())
		packagesFS := os.DirFS(filepath.Clean(filepath.Join(filepath.Dir(source), "..")))

		entries, err := fs.ReadDir(packagesFS, ".")
		Expect(err).NotTo(HaveOccurred())

		checks := []struct {
			key     string
			pattern *regexp.Regexp
		}{
			{"install", regexp.MustCompile(`\.Handle\(\s*(?:sdk\.CommandInstall|"install(?:-|\"))`)},
			{"applets", regexp.MustCompile(`\.Handle\(\s*"[^"]*applets?"`)},
			{"extensions", regexp.MustCompile(`\.Handle\(\s*"[^"]*extensions?"`)},
			{"widgets", regexp.MustCompile(`\.Handle\(\s*"[^"]*widgets?"`)},
			{"tiling", regexp.MustCompile(`\.Handle\(\s*"[^"]*tiling"`)},
			{"activities", regexp.MustCompile(`\.Handle\(\s*"[^"]*(?:activity|activities)"`)},
		}

		var expectedSDKVersion string
		checked := 0
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "desktop-") {
				continue
			}
			raw, err := fs.ReadFile(packagesFS, entry.Name()+"/metadata.yaml")
			Expect(err).NotTo(HaveOccurred())

			var meta struct {
				SDKVersion string          `yaml:"sdk_version"`
				Supports   map[string]bool `yaml:"supports"`
			}
			Expect(yaml.Unmarshal(raw, &meta)).To(Succeed(), entry.Name())
			Expect(meta.SDKVersion).NotTo(BeEmpty(), "%s metadata.yaml sdk_version should be set", entry.Name())
			if expectedSDKVersion == "" {
				expectedSDKVersion = meta.SDKVersion
			} else {
				Expect(meta.SDKVersion).To(Equal(expectedSDKVersion),
					"%s metadata.yaml sdk_version should match other desktop plugins", entry.Name())
			}

			files, err := fs.ReadDir(packagesFS, entry.Name())
			Expect(err).NotTo(HaveOccurred())
			var sources strings.Builder
			for _, f := range files {
				if f.IsDir() || !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
					continue
				}
				src, err := fs.ReadFile(packagesFS, entry.Name()+"/"+f.Name())
				Expect(err).NotTo(HaveOccurred())
				sources.Write(src)
			}
			body := sources.String()

			for _, check := range checks {
				want := check.pattern.MatchString(body)
				Expect(meta.Supports[check.key]).To(Equal(want),
					"%s metadata.yaml supports.%s should be %v", entry.Name(), check.key, want)
			}
			checked++
		}
		Expect(checked).To(BeNumerically(">=", 9))
	})
})
