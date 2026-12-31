package backup_test

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Backup parts", func() {
	var (
		dirs    devexpaths.Dirs
		user    string
		manager *backup.BackupManager
	)
	write := func(dir, name, content string) {
		GinkgoHelper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	read := func(dir, name string) string {
		GinkgoHelper()
		content, err := fs.ReadFile(os.DirFS(dir), name)
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}
	create := func(compress bool, parts ...backup.Part) string {
		GinkgoHelper()
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: compress, Parts: parts})
		Expect(err).NotTo(HaveOccurred())
		return saved.ID
	}
	file := func(part backup.Part, path string) backup.File { return backup.File{Part: part, Path: path} }

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs = devexpaths.ForHome(home)
		user = filepath.Join(dirs.Config, "config")
		manager = backup.NewBackupManager(dirs.Config)
		write(user, "system/git.yaml", "user: 1\n")
		write(dirs.Defaults(), "applications/a.yaml", "default: 1\n")
		write(dirs.Config, "config.yaml", "setting: 1\n")
		write(dirs.Config, "other.yaml", "other: 1\n")
	})

	DescribeTable("are all restored, each to its own folder", func(compress bool) {
		id := create(compress, backup.EveryPart()...)
		write(user, "system/git.yaml", "user: 2\n")
		write(dirs.Defaults(), "applications/a.yaml", "default: 2\n")
		write(dirs.Config, "config.yaml", "setting: 2\n")
		write(dirs.Config, "other.yaml", "other: 2\n")

		Expect(manager.RestoreBackup(id, "")).To(Succeed())

		Expect(read(user, "system/git.yaml")).To(Equal("user: 1\n"))
		Expect(read(dirs.Defaults(), "applications/a.yaml")).To(Equal("default: 1\n"))
		Expect(read(dirs.Config, "config.yaml")).To(Equal("setting: 1\n"))
		Expect(read(dirs.Config, "other.yaml")).To(Equal("other: 2\n"), "it isn't part of any backup")

		By("keeping what the restore replaced")
		saved, err := manager.ListBackups("pre-restore", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(HaveLen(1))
		Expect(manager.RestoreBackup(saved[0].ID, "")).To(Succeed())
		Expect(read(dirs.Defaults(), "applications/a.yaml")).To(Equal("default: 2\n"))
		Expect(read(dirs.Config, "config.yaml")).To(Equal("setting: 2\n"))
	},
		Entry("compressed", true),
		Entry("uncompressed", false),
	)

	DescribeTable("are read without the files nobody asked for", func(compress bool) {
		id := create(compress, backup.EveryPart()...)
		wanted := file(backup.PartDefaults, "applications/a.yaml")
		var offered []backup.File
		Expect(manager.ReadBackupFiles(id, func(f backup.File) bool {
			offered = append(offered, f)
			return f == wanted
		})).To(Equal(map[backup.File][]byte{wanted: []byte("default: 1\n")}))
		Expect(offered).To(ConsistOf(wanted, file(backup.PartUser, "system/git.yaml"), file(backup.PartSettings, "config.yaml")))
	},
		Entry("compressed", true),
		Entry("uncompressed", false),
	)

	It("are not read through a link that leads out of the backup", func() {
		id := create(false)
		dir, err := manager.BackupDir(id)
		Expect(err).NotTo(HaveOccurred())
		stored := filepath.Join(dir, "config", "system", "git.yaml")
		Expect(os.Remove(stored)).To(Succeed())
		if err := os.Symlink(filepath.Join(dirs.Config, "other.yaml"), stored); err != nil {
			Skip("this system can't create links: " + err.Error())
		}
		_, err = manager.ReadBackupFiles(id, func(backup.File) bool { return true })
		Expect(err).To(MatchError(ContainSubstring("git.yaml")))
	})

	It("are only the user configuration unless a command asks for more", func() {
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(manager.BackupChecksums(saved.ID)).To(And(HaveLen(1), HaveKey(file(backup.PartUser, "system/git.yaml"))))
	})

	It("of a backup that add of an older version made are the applications, not the user configuration", func() {
		// That version copied the data directory's configuration into the
		// place of the user configuration.
		id := create(true)
		dir, err := manager.BackupDir(id)
		Expect(err).NotTo(HaveOccurred())
		var metadata map[string]any
		Expect(json.Unmarshal([]byte(read(dir, "metadata.json")), &metadata)).To(Succeed())
		metadata["type"] = "pre-add"
		delete(metadata, "parts")
		data, err := json.Marshal(metadata)
		Expect(err).NotTo(HaveOccurred())
		write(dir, "metadata.json", string(data))
		replaceArchive(manager, id, archiveEntry{"applications/a.yaml", "default: 0\n"})

		Expect(manager.RestoreBackup(id, "")).To(Succeed())

		Expect(read(dirs.Defaults(), "applications/a.yaml")).To(Equal("default: 0\n"))
		Expect(filepath.Join(user, "applications")).NotTo(BeADirectory())
	})

	It("without the user configuration can't be extracted as one", func() {
		id := create(true, backup.PartDefaults)
		Expect(manager.ExtractBackup(id, GinkgoT().TempDir())).To(MatchError(ContainSubstring("doesn't hold the user configuration")))
	})

	DescribeTable("fail to restore when one is missing, and change nothing", func(compress bool, stored string) {
		id := create(compress, backup.EveryPart()...)
		dir, err := manager.BackupDir(id)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.RemoveAll(filepath.Join(dir, stored))).To(Succeed())
		write(user, "system/git.yaml", "user: 2\n")

		Expect(manager.RestoreBackup(id, "")).NotTo(Succeed())
		Expect(read(user, "system/git.yaml")).To(Equal("user: 2\n"))
	},
		Entry("compressed", true, "defaults.tar.gz"),
		Entry("uncompressed", false, "defaults"),
		Entry("a single file", false, "defaults/applications/a.yaml"),
	)

	It("hold the defaults also when both directories are one", func() {
		GinkgoT().Setenv("DEVEX_DATA_DIR", dirs.Config)
		manager = backup.NewBackupManager(dirs.Config)
		for _, parts := range [][]backup.Part{{backup.PartDefaults}, backup.EveryPart()} {
			write(user, "system/git.yaml", "user: 1\n")
			id := create(true, parts...)
			write(user, "system/git.yaml", "user: 2\n")
			Expect(manager.RestoreBackup(id, "")).To(Succeed())
			Expect(read(user, "system/git.yaml")).To(Equal("user: 1\n"))
		}
	})

	It("get single files back without touching the others", func() {
		id := create(true, backup.EveryPart()...)
		write(user, "system/git.yaml", "user: 2\n")
		write(dirs.Defaults(), "applications/a.yaml", "default: 2\n")
		write(dirs.Defaults(), "new/b.yaml", "b\n")
		previous := create(true, backup.EveryPart()...)

		Expect(manager.RestoreFiles(id, previous,
			[]backup.File{file(backup.PartDefaults, "applications/a.yaml")},
			[]backup.File{file(backup.PartDefaults, "new/b.yaml")})).To(Succeed())

		Expect(read(dirs.Defaults(), "applications/a.yaml")).To(Equal("default: 1\n"))
		Expect(filepath.Join(dirs.Defaults(), "new")).NotTo(BeADirectory())
		Expect(read(user, "system/git.yaml")).To(Equal("user: 2\n"))
	})

	It("get their files from before back when restoring single files fails halfway", func() {
		id := create(true, backup.EveryPart()...)
		write(user, "system/git.yaml", "user: 2\n")
		write(dirs.Defaults(), "applications/a.yaml", "default: 2\n")
		previous := create(true, backup.EveryPart()...)
		failed := false
		DeferCleanup(backup.BeforeRestoring(dirs.Defaults(), filepath.Join("applications", "a.yaml"), func() error {
			if failed {
				return nil
			}
			failed = true
			return os.ErrPermission
		}))

		err := manager.RestoreFiles(id, previous, []backup.File{
			file(backup.PartUser, "system/git.yaml"), file(backup.PartDefaults, "applications/a.yaml"),
		}, nil)

		Expect(err).To(MatchError(ContainSubstring("every file from before was put back")))
		Expect(read(user, "system/git.yaml")).To(Equal("user: 2\n"))
		Expect(read(dirs.Defaults(), "applications/a.yaml")).To(Equal("default: 2\n"))
	})

	Context("with links", func() {
		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("creating links needs extra rights on Windows")
			}
		})

		It("hold the files of a configuration folder that is a link", func() {
			dotfiles := filepath.Join(GinkgoT().TempDir(), "dotfiles")
			Expect(os.Rename(user, dotfiles)).To(Succeed())
			Expect(os.Symlink(dotfiles, user)).To(Succeed())
			id := create(true)
			write(dotfiles, "system/git.yaml", "user: 2\n")

			Expect(manager.RestoreBackup(id, "")).To(Succeed())

			Expect(read(dotfiles, "system/git.yaml")).To(Equal("user: 1\n"))
			Expect(os.Readlink(user)).To(Equal(dotfiles))
		})

		It("aren't restored from a link in the backup", func() {
			id := create(false)
			dir, err := manager.BackupDir(id)
			Expect(err).NotTo(HaveOccurred())
			secret := filepath.Join(GinkgoT().TempDir(), "secret")
			write(filepath.Dir(secret), "secret", "user: 0\n")
			stored := filepath.Join(dir, "config", "system", "git.yaml")
			Expect(os.Remove(stored)).To(Succeed())
			Expect(os.Symlink(secret, stored)).To(Succeed())

			Expect(manager.RestoreBackup(id, "")).To(MatchError(ContainSubstring("isn't a regular file")))
			Expect(read(user, "system/git.yaml")).To(Equal("user: 1\n"))
		})

		It("say which linked folder in the configuration they can't hold", func() {
			linked := filepath.Join(user, "linked")
			Expect(os.Symlink(GinkgoT().TempDir(), linked)).To(Succeed())
			_, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
			Expect(err).To(MatchError(ContainSubstring(linked + " is a link to a folder")))
		})
	})
})
