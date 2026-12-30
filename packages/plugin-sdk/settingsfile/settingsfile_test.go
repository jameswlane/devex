package settingsfile_test

import (
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Replace", func() {
	const mine, wanted = "mine\n", "wanted\n"
	var dir, path string

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		path = filepath.Join(dir, "app.conf")
	})

	seed := func(file, content string, mode os.FileMode) {
		Expect(os.MkdirAll(filepath.Dir(file), 0o700)).To(Succeed())
		Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
		Expect(os.Chmod(file, mode)).To(Succeed())
	}
	link := func(to, from string) {
		Expect(os.MkdirAll(filepath.Dir(from), 0o700)).To(Succeed())
		Expect(os.Symlink(to, from)).To(Succeed())
	}
	names := func(folder string) []string {
		entries, err := os.ReadDir(folder)
		Expect(err).NotTo(HaveOccurred())
		found := []string{}
		for _, entry := range entries {
			found = append(found, entry.Name())
		}
		return found
	}
	replace := func() ([]sdk.Change, error) {
		var changes []sdk.Change
		var err error
		sdktest.CaptureStdout(GinkgoT(), func() { changes, err = settingsfile.Replace(path, wanted) })
		return changes, err
	}
	unixOnly := func() {
		if runtime.GOOS == "windows" {
			Skip("needs Unix links and permissions")
		}
	}
	notRoot := func() {
		unixOnly()
		if os.Geteuid() == 0 {
			Skip("root ignores permissions")
		}
	}

	It("saves a copy first, and changes nothing the second time", func() {
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{path: mine}, func() (sdk.Response, error) {
			changes, err := settingsfile.Replace(path, wanted)
			return sdk.Response{Results: []sdk.Result{{Status: settingsfile.Status(changes), Changes: changes}}}, err
		})
		Expect(settingsfiletest.Read(path)).To(Equal(wanted))
		Expect(names(dir)).To(HaveLen(2))
	})

	It("creates a missing file without a copy", func() {
		changes, err := replace()
		Expect(err).NotTo(HaveOccurred())
		Expect(changes).To(Equal([]sdk.Change{{Kind: "file", Action: "write", Name: path}}))
		Expect(settingsfiletest.Read(path)).To(Equal(wanted))
		Expect(names(dir)).To(Equal([]string{"app.conf"}))
	})

	It("replaces the file in one step instead of writing into it", func() {
		seed(path, mine, 0o600)
		same := filepath.Join(dir, "hard-link")
		Expect(os.Link(path, same)).To(Succeed())
		_, err := replace()
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(same)).To(Equal(mine))
	})

	DescribeTable("keeps what another program saves in the meantime",
		func(exists bool) {
			if exists {
				seed(path, mine, 0o600)
			}
			changes, err := settingsfile.Edit(path, func(string) string {
				seed(path, "saved by the desktop\n", 0o600)
				return wanted
			})
			Expect(err).To(MatchError(ContainSubstring("another program changed")))
			Expect(changes).To(BeEmpty())
			Expect(settingsfiletest.Read(path)).To(Equal("saved by the desktop\n"))
			Expect(names(dir)).To(Equal([]string{"app.conf"}))
		},
		Entry("in an existing file", true),
		Entry("in a new file", false),
	)

	It("keeps permissions that another program sets in the meantime", func() {
		unixOnly()
		seed(path, mine, 0o644)
		_, err := settingsfile.Edit(path, func(string) string {
			Expect(os.Chmod(path, 0o600)).To(Succeed())
			return wanted
		})
		Expect(err).To(MatchError(ContainSubstring("another program changed")))
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
	})

	DescribeTable("keeps the permissions of the file",
		func(mode os.FileMode) {
			unixOnly()
			seed(path, mine, mode)
			_, err := replace()
			Expect(err).NotTo(HaveOccurred())
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(mode))
		},
		Entry("private", os.FileMode(0o600)),
		Entry("writable for everyone, which the umask would change", os.FileMode(0o666)),
	)

	It("doesn't replace a read-only file", func() {
		notRoot()
		seed(path, mine, 0o400)
		_, err := replace()
		Expect(err).To(MatchError(os.ErrPermission))
		Expect(err).To(MatchError(ContainSubstring(path)))
		Expect(settingsfiletest.Read(path)).To(Equal(mine))
		Expect(names(dir)).To(Equal([]string{"app.conf"}))
	})

	It("doesn't replace the file when the copy can't be saved", func() {
		notRoot()
		realFile := filepath.Join(GinkgoT().TempDir(), "real.conf")
		seed(realFile, mine, 0o600)
		link(realFile, path)
		Expect(os.Chmod(dir, 0o500)).To(Succeed())
		DeferCleanup(os.Chmod, dir, os.FileMode(0o700))
		_, err := replace()
		Expect(err).To(MatchError(ContainSubstring("save a copy of")))
		Expect(settingsfiletest.Read(realFile)).To(Equal(mine))
		Expect(names(filepath.Dir(realFile))).To(Equal([]string{"real.conf"}))
	})

	DescribeTable("keeps a link, and changes the file it points to",
		func(to string, exists bool) {
			unixOnly()
			// The system reads current/../real.conf as profiles/real.conf.
			seed(filepath.Join(dir, "profiles", "day", "x"), "", 0o600)
			link("profiles/day", filepath.Join(dir, "current"))
			seed(filepath.Join(dir, "real.conf"), "not this one\n", 0o600)
			realFile := filepath.Join(dir, "profiles", "real.conf")
			if exists {
				seed(realFile, mine, 0o600)
			}
			link(to, path)
			_, err := replace()
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Readlink(path)).To(Equal(to))
			Expect(settingsfiletest.Read(realFile)).To(Equal(wanted))
			Expect(settingsfiletest.Read(filepath.Join(dir, "real.conf"))).To(Equal("not this one\n"))
			if exists {
				Expect(settingsfiletest.Copies(path)).To(HaveLen(1))
			}
			Expect(names(filepath.Dir(realFile))).To(Equal([]string{"day", "real.conf"}))
		},
		Entry("in another folder", "profiles/real.conf", true),
		Entry("through a linked folder", "current/../real.conf", true),
		Entry("that doesn't exist yet", "current/../real.conf", false),
	)

	It("refuses a link to something that isn't a file", func() {
		unixOnly()
		link(os.DevNull, path)
		_, err := replace()
		Expect(err).To(MatchError(ContainSubstring("not a regular file")))
	})

	It("refuses links that point to each other", func() {
		unixOnly()
		link(path, filepath.Join(dir, "other"))
		link(filepath.Join(dir, "other"), path)
		_, err := replace()
		Expect(err).To(MatchError(ContainSubstring("too many symbolic links")))
	})
})

var _ = Describe("NewBackup", func() {
	It("never reuses a file, also within one second", func() {
		dir := GinkgoT().TempDir()
		seen := map[string]bool{}
		for range 3 {
			path, err := settingsfile.NewBackup(dir, "app-", ".conf")
			Expect(err).NotTo(HaveOccurred())
			Expect(filepath.Base(path)).To(MatchRegexp(`^app-\d{4}-\d{2}-\d{2}-\d{6}(-\d)?\.conf$`))
			seen[path] = true
		}
		Expect(seen).To(HaveLen(3))
	})
})
