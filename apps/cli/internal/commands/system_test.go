package commands_test

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var docsLinkPattern = regexp.MustCompile(`https://docs\.devex\.sh/[^\s"'<>)\]]+`)

func expectDocsLinksExist(docsFS fs.FS, content, source string) []string {
	GinkgoHelper()
	links := docsLinkPattern.FindAllString(content, -1)
	for _, link := range links {
		slug := strings.Trim(strings.TrimPrefix(link, "https://docs.devex.sh/"), "/")
		Expect(slug).NotTo(BeEmpty(), "%s link %q should target a specific docs page", source, link)
		_, pageErr := fs.Stat(docsFS, slug+".mdx")
		_, indexErr := fs.Stat(docsFS, slug+"/index.mdx")
		Expect(pageErr == nil || indexErr == nil).To(BeTrue(),
			"%s link %q does not match a page under apps/docs/content/docs", source, link)
	}
	return links
}

var _ = Describe("System command documentation link", func() {
	docsFS := func() fs.FS {
		return os.DirFS(filepath.Join("..", "..", "..", "..", "apps", "docs", "content", "docs"))
	}

	It("prints a docs.devex.sh link that matches an existing docs page", func() {
		log.InitDefaultLogger(io.Discard)
		DeferCleanup(testhelper.SuppressLogs)

		var execErr error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := commands.NewSystemCmd(config.CrossPlatformSettings{})
			cmd.SetArgs([]string{})
			execErr = cmd.ExecuteContext(context.Background())
		})
		Expect(execErr).NotTo(HaveOccurred())
		Expect(expectDocsLinksExist(docsFS(), output, "devex system")).NotTo(BeEmpty())
	})

	It("keeps every docs.devex.sh link in desktop plugin READMEs pointing to an existing docs page", func() {
		packagesFS := os.DirFS(filepath.Join("..", "..", "..", "..", "packages"))
		entries, err := fs.ReadDir(packagesFS, ".")
		Expect(err).NotTo(HaveOccurred())

		checked := 0
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "desktop-") {
				continue
			}
			readmePath := entry.Name() + "/README.md"
			data, err := fs.ReadFile(packagesFS, readmePath)
			Expect(err).NotTo(HaveOccurred())
			expectDocsLinksExist(docsFS(), string(data), readmePath)
			checked++
		}
		Expect(checked).To(BeNumerically(">=", 9))
	})
})
