package main_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	main "github.com/jameswlane/devex/packages/tool-stackdetector"
)

// restrict changes the permissions of a path until the spec ends. It skips the
// spec where permissions do not stop a read: on Windows, and for root.
func restrict(path string, mode os.FileMode) {
	GinkgoHelper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		Skip("file permissions do not stop this user from reading")
	}
	info, err := os.Stat(path)
	Expect(err).NotTo(HaveOccurred())
	Expect(os.Chmod(path, mode)).To(Succeed())
	DeferCleanup(os.Chmod, path, info.Mode().Perm())
}

func writeProject(dir string, files map[string]string) {
	GinkgoHelper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
}

// report runs the report command, as "devex detect" does, and returns its result.
func report(dir string) main.StackReport {
	GinkgoHelper()
	resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), main.NewStackDetectorPlugin(),
		sdktest.NewRequest("report").Settings(main.StackDetectorSettings{Format: "json", Path: dir}).Build(), nil, nil)
	Expect(err).NotTo(HaveOccurred())
	Expect(resp.Results).To(HaveLen(1))
	Expect(resp.Results[0].Error).To(BeEmpty())
	Expect(exitCode).To(Equal(0))
	var parsed main.StackReport
	Expect(json.Unmarshal(resp.Results[0].Data, &parsed)).To(Succeed())
	return parsed
}

var _ = Describe("A project that cannot be read", func() {
	var project string

	BeforeEach(func() {
		project = filepath.Join(GinkgoT().TempDir(), "demo")
		writeProject(project, map[string]string{
			"README.md":      "# Demo\n",
			".gitignore":     "bin\n",
			"go.mod":         "module example.com/demo\n",
			"main.go":        "package main\n\nfunc main() {}\n",
			"secret/keys.go": "package secret\n",
		})
	})

	DescribeTable("fails and names the folder",
		func(command string, mode os.FileMode, dryRun bool) {
			restrict(project, mode)
			other := GinkgoT().TempDir()

			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), main.NewStackDetectorPlugin(),
				sdktest.NewRequest(command).
					Item(main.StackDetectorItem{Path: project}).
					Item(main.StackDetectorItem{Path: other}).
					DryRun(dryRun).Build(), nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).NotTo(Equal(0))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Item).To(Equal(project))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Error).To(Equal("cannot read directory '" + project + "': permission denied"))
			Expect(resp.Results[0].Data).To(BeEmpty())
			Expect(resp.Results[1].Status).NotTo(Equal(sdk.StatusFailed))
		},
		Entry("detect, without any permission", "detect", os.FileMode(0), false),
		Entry("detect, without the read permission", "detect", os.FileMode(0o300), false),
		Entry("detect, without the search permission", "detect", os.FileMode(0o600), false),
		Entry("analyze, without any permission", "analyze", os.FileMode(0), false),
		Entry("analyze, without the read permission", "analyze", os.FileMode(0o300), false),
		Entry("analyze, without the search permission", "analyze", os.FileMode(0o600), false),
		Entry("report, without any permission", "report", os.FileMode(0), false),
		Entry("report, without the read permission", "report", os.FileMode(0o300), false),
		Entry("report, without the search permission", "report", os.FileMode(0o600), false),
		Entry("report, in a dry run", "report", os.FileMode(0), true),
	)

	It("accepts an empty folder", func() {
		Expect(main.NewStackDetectorPlugin().ValidateDirectory(GinkgoT().TempDir())).To(Succeed())
	})

	It("continues the count past an unreadable folder and names it", func() {
		restrict(filepath.Join(project, "secret"), 0)

		result := report(project)
		Expect(result.ProjectSize.TotalFiles).To(Equal(4))
		Expect(result.ProjectSize.CodeFiles).To(Equal(1))
		Expect(result.Issues).To(ConsistOf("The project size is incomplete, because these could not be read: secret"))
	})

	It("continues the count past an unreadable file and names it", func() {
		restrict(filepath.Join(project, "secret", "keys.go"), 0)

		result := report(project)
		Expect(result.ProjectSize.TotalFiles).To(Equal(5))
		Expect(result.ProjectSize.CodeFiles).To(Equal(2))
		Expect(result.ProjectSize.LinesOfCode).To(Equal(3))
		Expect(result.Issues).To(ConsistOf(ContainSubstring(filepath.Join("secret", "keys.go"))))
	})

	It("names only the first of many unreadable entries", func() {
		for _, name := range []string{"a", "b", "c", "d", "e"} {
			writeProject(project, map[string]string{name + "/x.go": "package x\n"})
			restrict(filepath.Join(project, name), 0)
		}
		Expect(report(project).Issues).To(ConsistOf(HaveSuffix("could not be read: a, b, c and 2 more")))
	})

	DescribeTable("says that a file it detects technologies from cannot be read",
		func(file string) {
			writeProject(project, map[string]string{file: "x"})
			restrict(filepath.Join(project, file), 0)
			Expect(report(project).Issues).To(ConsistOf("Could not read " + file + ": permission denied"))
		},
		Entry("package.json", "package.json"),
		Entry("requirements.txt", "requirements.txt"),
		Entry("pyproject.toml", "pyproject.toml"),
	)

	It("says that package.json is not valid", func() {
		writeProject(project, map[string]string{"package.json": `{"dependencies": {"react": `})
		Expect(report(project).Issues).To(ConsistOf(HavePrefix("Could not parse package.json: ")))
	})

	DescribeTable("does not read a manifest that could block the scan or that is outside the project",
		func(create func(path string), reason string) {
			if runtime.GOOS == "windows" {
				Skip("needs pipes and symbolic links")
			}
			for _, name := range []string{"package.json", "pyproject.toml", "requirements.txt"} {
				path := filepath.Join(project, name)
				create(path)
				done := make(chan main.StackReport, 1)
				go func() {
					defer GinkgoRecover()
					done <- report(project)
				}()
				var result main.StackReport
				Eventually(done).WithTimeout(10 * time.Second).Should(Receive(&result))
				Expect(result.Issues).To(ConsistOf("Could not read " + name + ": " + reason))
				Expect(os.Remove(path)).To(Succeed())
			}
		},
		Entry("a pipe", func(path string) { Expect(exec.Command("mkfifo", path).Run()).To(Succeed()) }, "not a regular file"),
		Entry("a link out of the project", func(path string) {
			outside := filepath.Join(GinkgoT().TempDir(), "private")
			Expect(os.WriteFile(outside, []byte("secret\n"), 0o600)).To(Succeed())
			Expect(os.Symlink(outside, path)).To(Succeed())
		}, "path escapes from parent"),
		Entry("a huge file", func(path string) {
			Expect(os.WriteFile(path, nil, 0o600)).To(Succeed())
			Expect(os.Truncate(path, 1<<30)).To(Succeed())
		}, "larger than 10 MiB"),
	)

	It("reads a manifest behind a link inside the project", func() {
		if runtime.GOOS == "windows" {
			Skip("needs a symbolic link")
		}
		writeProject(project, map[string]string{"shared/package.json": `{"dependencies": {"vue": "3"}}`})
		Expect(os.Symlink(filepath.Join("shared", "package.json"), filepath.Join(project, "package.json"))).To(Succeed())
		result := report(project)
		Expect(result.Issues).To(BeEmpty())
		Expect(result.Technologies).To(ContainElement(HaveField("Name", "Vue.js")))
	})

	It("names every file whose lookup fails", func() {
		if runtime.GOOS == "windows" {
			Skip("needs a symbolic link")
		}
		for _, name := range []string{"package.json", "Cargo.toml", "pom.xml"} {
			Expect(os.Symlink(name, filepath.Join(project, name))).To(Succeed())
		}
		Expect(report(project).Issues).To(ConsistOf(
			HavePrefix("Could not read package.json: "), HavePrefix("Could not read Cargo.toml: "), HavePrefix("Could not read pom.xml: ")))
	})

	It("does not call a file missing when its check fails", func() {
		if runtime.GOOS == "windows" {
			Skip("needs a symbolic link")
		}
		readme := filepath.Join(project, "README.md")
		Expect(os.Remove(readme)).To(Succeed())
		Expect(os.Symlink("README.md", readme)).To(Succeed())
		Expect(report(project).Issues).To(ConsistOf(HavePrefix("Could not read README.md: ")))

		Expect(os.Remove(readme)).To(Succeed())
		Expect(report(project).Issues).To(ConsistOf("Missing README.md file"))
	})
})
