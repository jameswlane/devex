package commands

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Previewing changes to a folder", func() {
	var (
		dir string
		out bytes.Buffer
	)
	write := func(name, content string) {
		GinkgoHelper()
		path := filepath.Join(dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	read := func(name string) string {
		GinkgoHelper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	BeforeEach(func() {
		dir = filepath.Join(GinkgoT().TempDir(), "config")
		temp := GinkgoT().TempDir()
		for _, name := range []string{"TMPDIR", "TMP", "TEMP"} { // Windows uses TMP
			GinkgoT().Setenv(name, temp)
		}
		out.Reset()
		write("same.yaml", "same")
		write("edit.yaml", "old")
		write("sub/gone.yaml", "gone")
	})

	It("lists what the writer adds, replaces and deletes, and leaves the folder alone", func() {
		Expect(previewTree(&out, dir, func(dir string) error {
			return errors.Join(
				os.WriteFile(filepath.Join(dir, "edit.yaml"), []byte("new"), 0o600),
				os.WriteFile(filepath.Join(dir, "new.yaml"), nil, 0o600),
				os.RemoveAll(filepath.Join(dir, "sub")))
		})).To(Succeed())
		Expect(out.String()).To(Equal(fmt.Sprintf(
			"Would write 1 file(s):\n  %s\nWould replace 1 file(s):\n  %s\nWould delete 1 file(s):\n  %s\n",
			filepath.Join(dir, "new.yaml"), filepath.Join(dir, "edit.yaml"), filepath.Join(dir, "sub", "gone.yaml"))))
		Expect(read("edit.yaml")).To(Equal("old"))
		Expect(read("sub/gone.yaml")).To(Equal("gone"))
		Expect(os.ReadDir(os.TempDir())).To(BeEmpty())
	})

	It("says so when nothing would change, and starts a missing folder empty", func() {
		Expect(previewTree(&out, filepath.Join(dir, "missing"), func(string) error { return nil })).To(Succeed())
		Expect(out.String()).To(Equal("Would change no files in " + filepath.Join(dir, "missing") + "\n"))
		Expect(filepath.Join(dir, "missing")).NotTo(BeADirectory())
	})

	It("fails as the writer does, and names the real folder", func() {
		err := previewTree(&out, dir, func(dir string) error {
			_, err := os.ReadFile(filepath.Join(dir, "missing.yaml"))
			return err
		})
		Expect(err).To(MatchError(os.ErrNotExist))
		Expect(err).To(MatchError(ContainSubstring(filepath.Join(dir, "missing.yaml"))))
	})

	It("never writes through a link, and ends a loop of links", func() {
		if runtime.GOOS == "windows" {
			Skip("creating links needs a privilege on Windows")
		}
		linked := filepath.Join(GinkgoT().TempDir(), "linked.yaml")
		Expect(os.WriteFile(linked, []byte("old"), 0o600)).To(Succeed())
		Expect(os.Symlink(linked, filepath.Join(dir, "link.yaml"))).To(Succeed())
		Expect(os.Symlink(dir, filepath.Join(dir, "sub", "loop"))).To(Succeed())
		Expect(os.Symlink(filepath.Join(dir, "nowhere"), filepath.Join(dir, "broken"))).To(Succeed())
		Expect(previewTree(&out, dir, func(dir string) error {
			return os.WriteFile(filepath.Join(dir, "link.yaml"), []byte("new"), 0o600)
		})).To(Succeed())
		Expect(out.String()).To(Equal("Would replace 1 file(s):\n  " + filepath.Join(dir, "link.yaml") + "\n"))
		Expect(os.ReadFile(linked)).To(BeEquivalentTo("old"))
	})

	DescribeTable("previews one file", func(name string, match, problem string) {
		err := previewFile(&out, filepath.Join(dir, name))
		if problem != "" {
			Expect(err).To(MatchError(ContainSubstring(problem)))
			Expect(out.String()).To(BeEmpty())
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(Equal(match + filepath.Join(dir, name) + "\n"))
	},
		Entry("that is new", "new.yaml", "Would write ", ""),
		Entry("that is there", "edit.yaml", "Would replace ", ""),
		Entry("that is a folder", "sub", "", "it is a folder"),
		Entry("in a missing folder", "missing/new.yaml", "", "can't write"),
		Entry("in a file", "edit.yaml/new.yaml", "", "edit.yaml"),
	)

	It("names twenty files and counts the rest", func() {
		paths := make([]string, maxPreviewedFiles+3)
		for i := range paths {
			paths[i] = fmt.Sprint("file", i)
		}
		printFileList(&out, "Would write", paths)
		Expect(out.String()).To(And(HavePrefix("Would write 23 file(s):\n"), HaveSuffix("  file19\n  and 3 more\n")))
	})
})
