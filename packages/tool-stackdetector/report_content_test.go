package main_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	main "github.com/jameswlane/devex/packages/tool-stackdetector"
)

var _ = Describe("Report content", func() {
	var project string

	names := func(technologies []main.Technology) []string {
		result := make([]string, len(technologies))
		for i, technology := range technologies {
			result[i] = technology.Name
		}
		return result
	}

	BeforeEach(func() {
		project = GinkgoT().TempDir()
	})

	Describe("project size", func() {
		files := map[string]string{
			"main.go":             "package main\n\nfunc main() {}",
			"empty.py":            "",
			"config.yaml":         "a: 1\n",
			"README.md":           "# Demo\n",
			"vendor/dep/dep.go":   "package dep\n",
			".hidden/internal.go": "package hidden\n",
		}
		expected := main.ProjectSize{TotalFiles: 4, CodeFiles: 2, ConfigFiles: 1, DocumentFiles: 1, LinesOfCode: 3}

		It("counts files and lines of code, without dependencies and hidden folders", func() {
			writeProject(project, files)
			Expect(report(project).ProjectSize).To(Equal(expected))
		})

		DescribeTable("counts a project whose own folder has the name of an ignored one",
			func(name string) {
				folder := filepath.Join(project, name)
				writeProject(folder, files)
				Expect(report(folder).ProjectSize).To(Equal(expected))
			},
			Entry("hidden", ".dotfiles"), Entry("target", "target"), Entry("vendor", "vendor"), Entry("dist", "dist"),
		)

		It("counts the current folder, which is the default", func() {
			writeProject(project, files)
			GinkgoT().Chdir(project)
			Expect(report("").ProjectSize).To(Equal(expected))
		})

		It("counts a project behind a symbolic link", func() {
			if runtime.GOOS == "windows" {
				Skip("needs a symbolic link")
			}
			folder := filepath.Join(project, "real")
			writeProject(folder, files)
			link := filepath.Join(project, "link")
			Expect(os.Symlink(folder, link)).To(Succeed())
			Expect(report(link).ProjectSize).To(Equal(expected))
		})
	})

	DescribeTable("recommends CI only to a project without it",
		func(file string, recommended bool) {
			writeProject(project, map[string]string{file: "x"})
			matcher := ContainElement(ContainSubstring("continuous integration"))
			if recommended {
				Expect(report(project).Recommendations).To(matcher)
			} else {
				Expect(report(project).Recommendations).NotTo(matcher)
			}
		},
		Entry("without CI", "main.go", true),
		Entry("with a .github folder for other files", ".github/CODEOWNERS", true),
		Entry("with GitHub Actions", ".github/workflows/ci.yml", false),
		Entry("with GitLab CI", ".gitlab-ci.yml", false),
		Entry("with CircleCI", ".circleci/config.yml", false),
		Entry("with Jenkins", "Jenkinsfile", false),
	)

	It("finds CI in a folder whose name has special characters", func() {
		folder := filepath.Join(project, "demo [old]")
		writeProject(folder, map[string]string{".github/workflows/ci.yaml": "x"})
		Expect(report(folder).Recommendations).NotTo(ContainElement(ContainSubstring("continuous integration")))
	})

	It("detects every framework in package.json, in the same order each time", func() {
		writeProject(project, map[string]string{"package.json": `{
			"name": "express",
			"scripts": {"vue": "vite"},
			"dependencies": {"react": "19", "next": "16"},
			"devDependencies": {"@angular/core": "21"}
		}`})
		for range 20 {
			Expect(names(report(project).Technologies)).To(Equal([]string{"Angular", "Next.js", "Node.js", "React"}))
		}
	})

	It("reads a package.json that starts with a byte order mark", func() {
		writeProject(project, map[string]string{"package.json": "\xef\xbb\xbf" + `{"dependencies": {"vue": "3"}}`})
		result := report(project)
		Expect(names(result.Technologies)).To(ContainElement("Vue.js"))
		Expect(result.Issues).NotTo(ContainElement(ContainSubstring("package.json")))
	})

	DescribeTable("detects a tool from each name of its configuration file",
		func(file, technology string) {
			writeProject(project, map[string]string{file: ""})
			technologies := report(project).Technologies
			Expect(names(technologies)).To(Equal([]string{technology}))
			Expect(technologies[0].Files).To(Equal([]string{file}))
		},
		Entry(nil, "vite.config.js", "Vite"),
		Entry(nil, "vite.config.ts", "Vite"),
		Entry(nil, "webpack.config.cjs", "Webpack"),
		Entry(nil, "rollup.config.mjs", "Rollup"),
		Entry(nil, "tailwind.config.ts", "Tailwind CSS"),
		Entry(nil, ".eslintrc.json", "ESLint"),
		Entry(nil, "eslint.config.mjs", "ESLint"),
		Entry(nil, ".prettierrc", "Prettier"),
		Entry(nil, "prettier.config.js", "Prettier"),
	)

	It("merges the files of a technology that is found twice", func() {
		writeProject(project, map[string]string{"docker-compose.yml": "", "docker-compose.yaml": ""})
		technologies := report(project).Technologies
		Expect(technologies).To(HaveLen(1))
		Expect(technologies[0].Files).To(Equal([]string{"docker-compose.yaml", "docker-compose.yml"}))
	})

	DescribeTable("reports Poetry only for a project that uses it",
		func(content string, expected []string) {
			writeProject(project, map[string]string{"pyproject.toml": content})
			Expect(names(report(project).Technologies)).To(Equal(expected))
		},
		Entry("Poetry", "[tool.poetry]\nname = \"demo\"\n", []string{"Python", "Python (Poetry)"}),
		Entry("Poetry groups only", "[project]\nname = \"demo\"\n\n[tool.poetry.group.dev.dependencies]\n", []string{"Python", "Python (Poetry)"}),
		Entry("another build tool", "[build-system]\nrequires = [\"hatchling\"]\n", []string{"Python"}),
	)

	DescribeTable("names the primary language",
		func(files []string, language string) {
			for _, file := range files {
				writeProject(project, map[string]string{file: "{}"})
			}
			Expect(report(project).Summary.PrimaryLanguage).To(Equal(language))
		},
		Entry("JavaScript", []string{"package.json"}, "JavaScript"),
		Entry("TypeScript", []string{"package.json", "tsconfig.json"}, "TypeScript"),
		Entry("Go with Node.js tools", []string{"package.json", "go.mod"}, "Go"),
		Entry("Java", []string{"pom.xml"}, "Java"),
		Entry("Python", []string{"Pipfile"}, "Python"),
		Entry("Elixir", []string{"mix.exs"}, "Elixir"),
		Entry("none", []string{"Makefile"}, "Unknown"),
	)

	It("reads names and versions from requirements.txt", func() {
		writeProject(project, map[string]string{"requirements.txt": `# comment
-r base.txt
--index-url https://pypi.example.com
flask==3.0.0
requests[socks] == 2.32.0 ; python_version > "3.9"
django>=5.0
numpy
git+https://example.com/demo.git
`})
		dependency := func(name, version string) main.Dependency {
			return main.Dependency{Name: name, Version: version, Type: "direct", Source: "requirements.txt"}
		}
		Expect(report(project).Dependencies).To(Equal([]main.Dependency{
			dependency("flask", "3.0.0"), dependency("requests", "2.32.0"), dependency("django", ""),
			dependency("numpy", ""), dependency("git+https://example.com/demo.git", ""),
		}))
	})

	It("shows the size and the issues in text and YAML", func() {
		folder := filepath.Join(project, "demo #1") // starts a comment in YAML without quotes
		writeProject(folder, map[string]string{"main.go": "package main\n", ".gitignore": ""})
		for format, expected := range map[string][]string{
			"text": {"Lines of Code: 1\n", "- Missing README.md file\n"},
			"yaml": {"project_path: " + strconv.Quote(folder) + "\n", "  lines_of_code: 1\n", "issues:\n  - \"Missing README.md file\"\n"},
		} {
			output := filepath.Join(project, format)
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), main.NewStackDetectorPlugin(),
				sdktest.NewRequest("report").Settings(main.StackDetectorSettings{Path: folder, Format: format, Output: output}).Build(), nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(0))
			content, err := os.ReadFile(output)
			Expect(err).NotTo(HaveOccurred())
			for _, text := range expected {
				Expect(string(content)).To(ContainSubstring(text))
			}
		}
	})
})
