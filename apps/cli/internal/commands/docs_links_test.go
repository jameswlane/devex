package commands_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// A link to the docs, or to a page of the website, which has none besides its
// home page.
var (
	docsLinkPattern    = regexp.MustCompile("https?://docs\\.devex\\.sh/[^\\s\"'`<>)\\]\\\\]*")
	websiteLinkPattern = regexp.MustCompile("https?://(?:www\\.)?devex\\.sh/[^\\s\"'`<>)\\]\\\\]+")
	headingPattern     = regexp.MustCompile(`(?m)^#{1,6} +(.+?) *$`)
	fencePattern       = regexp.MustCompile("(?ms)^ *```.*?^ *```")
)

var repoRoot = filepath.Join("..", "..", "..", "..")

// docsLinkProblem says why a link to the docs leads nowhere, or returns "".
func docsLinkProblem(link string) string {
	link = strings.TrimRight(link, ".,:;")
	_, page, _ := strings.Cut(link, "docs.devex.sh")
	page, anchor, _ := strings.Cut(page, "#")
	// The site redirects the older /docs/ addresses.
	page = strings.Trim(strings.TrimPrefix(page+"/", "/docs/"), "/")
	docs := filepath.Join(repoRoot, "apps", "docs", "content", "docs", filepath.FromSlash(page))
	content, err := os.ReadFile(docs + ".mdx")
	if err != nil {
		content, err = os.ReadFile(filepath.Join(docs, "index.mdx"))
	}
	if err != nil {
		return link + " doesn't match a page under apps/docs/content/docs"
	}
	if anchor == "" {
		return ""
	}
	for _, heading := range headingPattern.FindAllStringSubmatch(fencePattern.ReplaceAllString(string(content), ""), -1) {
		slug := regexp.MustCompile(`[^\p{L}\p{N} _-]`).ReplaceAllString(strings.ToLower(heading[1]), "")
		if strings.ReplaceAll(slug, " ", "-") == anchor {
			return ""
		}
	}
	return link + " doesn't match a heading of its page"
}

func expectDocsLinksExist(content, source string) []string {
	GinkgoHelper()
	links := docsLinkPattern.FindAllString(content, -1)
	for _, link := range links {
		Expect(docsLinkProblem(link)).To(BeEmpty(), source)
	}
	return links
}

var _ = Describe("Links to the docs", func() {
	// Everything DevEx ships: code, configuration, templates, help and READMEs.
	shipped := []string{".go", ".yaml", ".yml", ".json", ".md", ".mdx", ".ts", ".tsx", ".sh", ".ps1", ""}
	skippedDirs := []string{"node_modules", "bin", "dist", "coverage", "testdata", "__tests__", "tests"}

	It("lead to a page that exists, wherever DevEx has one", func() {
		var problems []string
		checked := 0
		for _, dir := range []string{"apps/cli", "apps/get", "apps/registry", "apps/web", "packages"} {
			root := filepath.Join(repoRoot, filepath.FromSlash(dir))
			Expect(filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				name := entry.Name()
				if entry.IsDir() {
					if slices.Contains(skippedDirs, name) || strings.HasPrefix(name, ".") {
						return filepath.SkipDir
					}
					return nil
				}
				if !entry.Type().IsRegular() || !slices.Contains(shipped, filepath.Ext(name)) || name == "CHANGELOG.md" ||
					strings.HasSuffix(name, "_test.go") || strings.Contains(name, ".test.") {
					return nil
				}
				content, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				for _, link := range docsLinkPattern.FindAllString(string(content), -1) {
					checked++
					if problem := docsLinkProblem(link); problem != "" {
						problems = append(problems, path+": "+problem)
					}
				}
				return nil
			})).To(Succeed())
		}
		Expect(problems).To(BeEmpty())
		Expect(checked).To(BeNumerically(">", 30), "the search must find the links")
	})

	It("are the homepages of the shipped templates", func() {
		checked := 0
		for _, dir := range []string{"assets", "config"} {
			Expect(filepath.WalkDir(filepath.Join(repoRoot, "apps", "cli", dir, "templates"), func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				content, err := os.ReadFile(path)
				Expect(err).NotTo(HaveOccurred())
				Expect(websiteLinkPattern.FindAllString(string(content), -1)).To(BeEmpty(), path)
				checked += len(docsLinkPattern.FindAllString(string(content), -1))
				return nil
			})).To(Succeed())
		}
		Expect(checked).To(Equal(5))
	})

	DescribeTable("are refused when they lead nowhere", func(link, problem string) {
		Expect(docsLinkProblem(link)).To(ContainSubstring(problem))
	},
		Entry("no such page", "https://docs.devex.sh/troubleshooting", "doesn't match a page"),
		Entry("no such heading", "https://docs.devex.sh/guides/customization#nothing", "doesn't match a heading"),
	)
})
