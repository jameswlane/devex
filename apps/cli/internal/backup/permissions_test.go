package backup_test

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

// readerFunc runs a check when the content of a file is read.
type readerFunc func(p []byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

var _ = Describe("Restored files", func() {
	const special = fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky
	var (
		ownerOnly os.FileMode = 0o700
		everyone  os.FileMode = 0o777
		readable  os.FileMode = 0o755
		readOnly  os.FileMode = 0o500
		manager   *backup.BackupManager
		base      string
		configDir string
	)
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		configDir = filepath.Join(base, "config")
		manager = backup.NewBackupManager(base)
	})

	onlyWithPermissions := func() {
		if runtime.GOOS == "windows" {
			Skip("Windows has no such permissions")
		}
	}
	write := func(name, content string, mode os.FileMode) {
		path := filepath.Join(configDir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		Expect(os.Chmod(path, mode)).To(Succeed())
	}
	// modes lists the permissions of everything in the configuration.
	modes := func() map[string]os.FileMode {
		found := map[string]os.FileMode{}
		Expect(filepath.WalkDir(configDir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			name, err := filepath.Rel(configDir, path)
			found[filepath.ToSlash(name)] = info.Mode() & (special | fs.ModePerm)
			return err
		})).To(Succeed())
		return found
	}
	create := func(compress bool) string {
		metadata, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: compress})
		Expect(err).NotTo(HaveOccurred())
		return metadata.ID
	}
	// writeArchive makes a compressed backup that holds entries.
	writeArchive := func(entries ...*tar.Header) string {
		write("config.yaml", "git: {}\n", 0o600)
		id := create(true)
		dir, err := manager.BackupDir(id)
		Expect(err).NotTo(HaveOccurred())
		file, err := os.Create(filepath.Join(dir, "config.tar.gz"))
		Expect(err).NotTo(HaveOccurred())
		compressed := gzip.NewWriter(file)
		archive := tar.NewWriter(compressed)
		for _, header := range entries {
			Expect(archive.WriteHeader(header)).To(Succeed())
			_, err := archive.Write([]byte(strings.Repeat("x", int(header.Size))))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(archive.Close()).To(Succeed())
		Expect(compressed.Close()).To(Succeed())
		Expect(file.Close()).To(Succeed())
		return id
	}

	DescribeTable("have the permissions they had when they were backed up",
		func(compress, overExisting bool) {
			onlyWithPermissions()
			for name, mode := range map[string]os.FileMode{
				"private/token.yaml": 0o600, "scripts/run.sh": 0o755, "shared.yaml": 0o664,
				"open.yaml": 0o666, "fixed.yaml": 0o444, "own.sh": 0o700, "scripts/deep/er/x.yaml": 0o640,
			} {
				write(name, name, mode)
			}
			for name, mode := range map[string]os.FileMode{
				"private": 0o700, "scripts": 0o755, "scripts/deep": 0o775, "scripts/deep/er": 0o500, ".": 0o711,
			} {
				path := filepath.Join(configDir, name)
				Expect(os.Chmod(path, mode)).To(Succeed())
				DeferCleanup(func() { _ = os.Chmod(path, ownerOnly) })
			}
			before := modes()
			id := create(compress)

			Expect(os.Chmod(filepath.Join(configDir, "scripts/deep/er"), ownerOnly)).To(Succeed())
			if overExisting {
				for name := range before {
					Expect(os.Chmod(filepath.Join(configDir, name), everyone)).To(Succeed())
				}
			} else {
				Expect(os.RemoveAll(configDir)).To(Succeed())
			}

			Expect(manager.RestoreBackup(id, "")).To(Succeed())

			Expect(modes()).To(Equal(before))
			Expect(fs.ReadFile(os.DirFS(configDir), "private/token.yaml")).To(BeEquivalentTo("private/token.yaml"))
		},
		Entry("compressed, into a new folder", true, false),
		Entry("compressed, over existing files", true, true),
		Entry("uncompressed, into a new folder", false, false),
		Entry("uncompressed, over existing files", false, true),
	)

	DescribeTable("never get setuid, setgid or sticky", func(compress bool) {
		onlyWithPermissions()
		write("run.sh", "x", 0o755|special)
		Expect(modes()).To(HaveKeyWithValue("run.sh", 0o755|special))
		id := create(compress)
		Expect(os.RemoveAll(configDir)).To(Succeed())
		Expect(manager.RestoreBackup(id, "")).To(Succeed())
		Expect(modes()).To(HaveKeyWithValue("run.sh", os.FileMode(0o755)))
	},
		Entry("compressed", true),
		Entry("uncompressed", false),
	)

	DescribeTable("are readable only by the owner while they are written", func(existing bool) {
		onlyWithPermissions()
		path := filepath.Join(GinkgoT().TempDir(), "token.yaml")
		if existing {
			Expect(os.WriteFile(path, []byte("old"), 0o600)).To(Succeed())
			Expect(os.Chmod(path, readable)).To(Succeed())
		}
		var during []os.FileMode
		secret := strings.NewReader("secret")
		Expect(backup.WriteFile(filepath.Dir(path), filepath.Base(path), readerFunc(func(p []byte) (int, error) {
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			during = append(during, info.Mode().Perm())
			return secret.Read(p)
		}), (&tar.Header{Mode: 0o640, Size: secret.Size()}).FileInfo())).To(Succeed())
		Expect(during).To(HaveEach(os.FileMode(0o600)))
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o640)))
	},
		Entry("new", false),
		Entry("existing and readable by everyone", true),
	)

	DescribeTable("are written through a link the user has set up", func(compress bool) {
		onlyWithPermissions()
		linked := filepath.Join(base, "dotfiles", "git.yaml")
		Expect(os.MkdirAll(filepath.Dir(linked), 0o750)).To(Succeed())
		Expect(os.WriteFile(linked, []byte("backed up"), 0o600)).To(Succeed())
		write("config.yaml", "x", 0o644)
		Expect(os.Symlink(linked, filepath.Join(configDir, "git.yaml"))).To(Succeed())
		id := create(compress)
		Expect(os.WriteFile(linked, []byte("changed since"), 0o600)).To(Succeed())

		Expect(manager.RestoreBackup(id, "")).To(Succeed())

		Expect(os.Readlink(filepath.Join(configDir, "git.yaml"))).To(Equal(linked))
		Expect(fs.ReadFile(os.DirFS(filepath.Dir(linked)), "git.yaml")).To(BeEquivalentTo("backed up"))
	},
		Entry("compressed", true),
		Entry("uncompressed", false),
	)

	It("can't be reached through a private folder while a restore runs", func() {
		onlyWithPermissions()
		write("private/token.yaml", "x", 0o644)
		Expect(os.Chmod(filepath.Join(configDir, "private"), readable)).To(Succeed())
		Expect(os.Chmod(configDir, ownerOnly)).To(Succeed())
		Expect(manager.PrepareFolders(configDir, map[string]os.FileMode{".": 0o755, "private": 0o700, "new": 0o755})).To(Succeed())
		Expect(modes()).To(And(
			HaveKeyWithValue(".", ownerOnly),
			HaveKeyWithValue("private", ownerOnly),
			HaveKeyWithValue("new", ownerOnly),
		))
	})

	It("refuses a folder outside the target", func() {
		outside := filepath.Join(base, "outside")
		Expect(manager.PrepareFolders(configDir, map[string]os.FileMode{"../outside": 0o777})).To(MatchError(ContainSubstring("path traversal")))
		Expect(outside).NotTo(BeAnExistingFile())
	})

	It("are never written through a linked folder in the target", func() {
		onlyWithPermissions()
		outside := filepath.Join(base, "outside")
		dir := filepath.Join(base, "extracted")
		Expect(os.MkdirAll(outside, 0o700)).To(Succeed())
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(os.Symlink(outside, filepath.Join(dir, "sub"))).To(Succeed())
		write("sub/config.yaml", "x", 0o644)
		for _, compress := range []bool{true, false} {
			Expect(manager.ExtractBackup(create(compress), dir)).To(MatchError(ContainSubstring("escapes")))
		}
		Expect(manager.PrepareFolders(dir, map[string]os.FileMode{"sub": 0o777})).To(MatchError(ContainSubstring("escapes")))
		Expect(os.ReadDir(outside)).To(BeEmpty())
		info, err := os.Stat(outside)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(ownerOnly))
	})

	It("are not left behind in a read-only folder when a restore fails", func() {
		onlyWithPermissions()
		write("fixed/token.yaml", "x", 0o600)
		Expect(os.Chmod(filepath.Join(configDir, "fixed"), readOnly)).To(Succeed())
		id := create(true)
		Expect(os.Chmod(filepath.Join(configDir, "fixed"), ownerOnly)).To(Succeed())
		Expect(os.RemoveAll(configDir)).To(Succeed())
		DeferCleanup(backup.BeforeFreshRestore(func(target string) {
			Expect(os.Mkdir(target, 0o750)).To(Succeed())
		}))
		Expect(manager.RestoreBackup(id, "")).To(MatchError(ContainSubstring("run the restore again")))
		Expect(filepath.Glob(filepath.Join(base, ".config.restore-*"))).To(BeEmpty())
	})

	It("are not accepted when content is missing", func() {
		info := (&tar.Header{Mode: 0o600, Size: 3}).FileInfo()
		Expect(backup.WriteFile(base, "token.yaml", strings.NewReader("ab"), info)).To(MatchError(io.ErrUnexpectedEOF))
	})

	It("are not taken from an archive that is cut off", func() {
		write("config.yaml", strings.Repeat("x", 4096), 0o600)
		id := create(true)
		dir, err := manager.BackupDir(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Truncate(filepath.Join(dir, "config.tar.gz"), 60)).To(Succeed())
		Expect(os.RemoveAll(configDir)).To(Succeed())
		Expect(manager.RestoreBackup(id, "")).To(MatchError(io.ErrUnexpectedEOF))
		Expect(configDir).NotTo(BeAnExistingFile())
	})

	It("are kept in an archive that only the owner can read", func() {
		onlyWithPermissions()
		write("token.yaml", "x", 0o600)
		dir, err := manager.BackupDir(create(true))
		Expect(err).NotTo(HaveOccurred())
		info, err := os.Stat(filepath.Join(dir, "config.tar.gz"))
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
	})

	// testdata holds a backup made with the released v0.95.27.
	It("come from a backup of a released version too", func() {
		const id = "backup-20261229-210325"
		Expect(os.CopyFS(filepath.Join(base, "backups", id), os.DirFS(filepath.Join("testdata", id)))).To(Succeed())

		Expect(manager.RestoreBackup(id, "")).To(Succeed())

		Expect(fs.ReadFile(os.DirFS(configDir), "v1..old.yaml")).To(BeEquivalentTo("version: 1\n"))
		Expect(fs.ReadFile(os.DirFS(configDir), "system/private.yaml")).To(BeEquivalentTo("token: example\n"))
		onlyWithPermissions()
		Expect(modes()).To(Equal(map[string]os.FileMode{
			".": 0o750, "config.yaml": 0o644, "fixed.yaml": 0o444, "hooks": 0o750, "hooks/run.sh": 0o755,
			"shared.yaml": 0o664, "system": 0o750, "system/private.yaml": 0o600, "v1..old.yaml": 0o644,
		}))
	})

	It("leave an existing folder alone when the backup holds no folder permissions", func() {
		onlyWithPermissions()
		const id = "backup-20261229-210325"
		Expect(os.CopyFS(filepath.Join(base, "backups", id), os.DirFS(filepath.Join("testdata", id)))).To(Succeed())
		write("system/private.yaml", "old", 0o600)
		Expect(os.Chmod(filepath.Join(configDir, "system"), ownerOnly)).To(Succeed())
		Expect(manager.RestoreBackup(id, "")).To(Succeed())
		Expect(modes()).To(HaveKeyWithValue("system", ownerOnly))
	})

	DescribeTable("may have two dots in their name", func(name string) {
		write(name, "x", 0o600)
		id := create(true)
		Expect(os.RemoveAll(configDir)).To(Succeed())
		Expect(manager.RestoreBackup(id, "")).To(Succeed())
		Expect(filepath.Join(configDir, name)).To(BeARegularFile())
	},
		Entry("in the middle", "v1..old.yaml"),
		Entry("at the start", "..old.yaml"),
		Entry("in a folder", "v1..old/config.yaml"),
	)

	DescribeTable("are never written outside the target", func(name func() string) {
		id := writeArchive(&tar.Header{Name: name(), Mode: 0o600, Size: 1, Typeflag: tar.TypeReg})
		dir := filepath.Join(base, "extracted")
		Expect(manager.ExtractBackup(id, dir)).To(MatchError(ContainSubstring("security violation")))
		Expect(filepath.Glob(filepath.Join(base, "*escape*"))).To(BeEmpty())
	},
		Entry("a parent folder", func() string { return "../escape" }),
		Entry("a parent folder behind a real one", func() string { return "a/../../escape" }),
		Entry("a folder that starts with the target's name", func() string { return "../extracted-escape" }),
		Entry("the parent folder itself", func() string { return ".." }),
		Entry("an absolute path", func() string { return filepath.Join(base, "escape") }),
	)

	It("are never written through a link in the archive", func() {
		id := writeArchive(
			&tar.Header{Name: "link", Linkname: "..", Typeflag: tar.TypeSymlink},
			&tar.Header{Name: "hard", Linkname: "../config/config.yaml", Typeflag: tar.TypeLink},
			&tar.Header{Name: "link/escape", Mode: 0o600, Size: 1, Typeflag: tar.TypeReg},
		)
		dir := filepath.Join(base, "extracted")
		Expect(manager.ExtractBackup(id, dir)).To(Succeed())
		Expect(filepath.Join(base, "escape")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(dir, "hard")).NotTo(BeAnExistingFile())
	})
})
