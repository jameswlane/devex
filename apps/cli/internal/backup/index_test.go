package backup_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

var _ = Describe("Backup index", func() {
	var (
		manager *backup.BackupManager
		backups string
		index   string
		older   []string
	)

	create := func() (string, error) {
		metadata, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		if err != nil {
			return "", err
		}
		return metadata.ID, nil
	}

	BeforeEach(func() {
		// Outside the DevEx directories the backups are kept in base/backups.
		base := GinkgoT().TempDir()
		backups = filepath.Join(base, "backups")
		index = filepath.Join(backups, backup.MetadataFile)
		Expect(os.MkdirAll(filepath.Join(base, "config"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(base, "config", "config.yaml"), []byte("git: {}\n"), 0o600)).To(Succeed())
		manager = backup.NewBackupManager(base)
		older = make([]string, 0, 2)
		for range 2 {
			id, err := create()
			Expect(err).NotTo(HaveOccurred())
			older = append(older, id)
		}
	})

	listed := func() []string {
		list, err := manager.ListBackups("", 0)
		Expect(err).NotTo(HaveOccurred())
		ids := make([]string, len(list))
		for i, entry := range list {
			ids[i] = entry.ID
		}
		return ids
	}
	onDisk := func() []string {
		dirs, err := filepath.Glob(filepath.Join(backups, "backup-*"))
		Expect(err).NotTo(HaveOccurred())
		ids := make([]string, len(dirs))
		for i, dir := range dirs {
			ids[i] = filepath.Base(dir)
		}
		return ids
	}
	read := func(path string) ([]byte, error) {
		return fs.ReadFile(os.DirFS(backups), filepath.Base(path))
	}
	setAside := func() []string {
		kept, err := filepath.Glob(index + ".damaged-*")
		Expect(err).NotTo(HaveOccurred())
		return kept
	}
	damage := func(content string) func() {
		return func() { Expect(os.WriteFile(index, []byte(content), 0o600)).To(Succeed()) }
	}
	// A directory can't be read as a file on any platform, also not by root.
	makeUnreadable := func() {
		Expect(os.Remove(index)).To(Succeed())
		Expect(os.Mkdir(index, 0o750)).To(Succeed())
	}
	damageMetadata := func(id string) {
		Expect(os.WriteFile(filepath.Join(backups, id, "metadata.json"), []byte(`{"id": "back`), 0o600)).To(Succeed())
	}

	DescribeTable("lists every backup after the next one when the index is damaged",
		func(content string) {
			damage(content)()
			id, err := create()
			Expect(err).NotTo(HaveOccurred())
			Expect(listed()).To(ConsistOf(append(older, id)))
			Expect(setAside()).To(HaveLen(1))
			Expect(read(setAside()[0])).To(BeEquivalentTo(content))
		},
		Entry("cut off", `[{"id": "backup-2026`),
		Entry("empty", ""),
		Entry("not a list", "{}"),
		Entry("an entry without an ID", "[null]"),
	)

	It("lists every backup after the next one when the index is unreadable", func() {
		makeUnreadable()
		id, err := create()
		Expect(err).NotTo(HaveOccurred())
		Expect(listed()).To(ConsistOf(append(older, id)))
		Expect(setAside()).To(ConsistOf(BeADirectory()))
	})

	It("lists every backup after the next one when the index is missing", func() {
		Expect(os.Remove(index)).To(Succeed())
		id, err := create()
		Expect(err).NotTo(HaveOccurred())
		Expect(listed()).To(ConsistOf(append(older, id)))
		Expect(setAside()).To(BeEmpty())
	})

	// v0.95.27 and older wrote null when the last backup was deleted.
	It("treats a null index like a missing one", func() {
		damage("null")()
		Expect(listed()).To(BeEmpty())
		id, err := create()
		Expect(err).NotTo(HaveOccurred())
		Expect(listed()).To(ConsistOf(append(older, id)))
		Expect(setAside()).To(BeEmpty())
	})

	It("accepts what an interrupted backup left when there was no list", func() {
		Expect(os.Remove(index)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(backups, "backup-interrupted", "config"), 0o750)).To(Succeed())
		id, err := create()
		Expect(err).NotTo(HaveOccurred())
		Expect(listed()).To(ConsistOf(append(older, id)))
	})

	It("keeps every damaged index under its own name", func() {
		DeferCleanup(backup.FreezeClock(time.Date(2026, 12, 29, 12, 0, 0, 0, time.Local)))
		for _, content := range []string{"first", "second"} {
			damage(content)()
			_, err := create()
			Expect(err).NotTo(HaveOccurred())
		}
		kept := index + ".damaged-20261229-120000"
		Expect(read(kept)).To(BeEquivalentTo("first"))
		Expect(read(kept + "-1")).To(BeEquivalentTo("second"))
		Expect(listed()).To(ConsistOf(onDisk()))
	})

	It("rebuilds the list from configuration backups only", func() {
		damage("damaged")()
		Expect(os.MkdirAll(filepath.Join(backups, "git_20261229_120000", "config"), 0o750)).To(Succeed())
		Expect(os.Mkdir(filepath.Join(backups, ".devex-pull-1"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(backups, "notes.txt"), nil, 0o600)).To(Succeed())
		Expect(os.CopyFS(filepath.Join(backups, "copy"), os.DirFS(filepath.Join(backups, older[0])))).To(Succeed())
		Expect(os.Mkdir(filepath.Join(backups, "backup-interrupted"), 0o750)).To(Succeed())

		id, err := create()

		Expect(err).NotTo(HaveOccurred())
		Expect(listed()).To(ConsistOf(append(older, id)))
	})

	It("lists every backup after an import when the index is damaged", func() {
		damage("damaged")()
		staging, err := os.MkdirTemp(backups, ".devex-pull-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(staging, "metadata.json"), []byte(`{"id":"imported"}`), 0o600)).To(Succeed())
		_, err = manager.ImportBackup("imported", staging)
		Expect(err).NotTo(HaveOccurred())
		Expect(listed()).To(ConsistOf(append(older, "imported")))
	})

	DescribeTable("fails without touching the index when the list can't be rebuilt",
		func(prepare func(), message string) {
			damage("damaged")()
			prepare()

			_, err := create()

			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(read(index)).To(BeEquivalentTo("damaged"))
			Expect(setAside()).To(BeEmpty())
			Expect(onDisk()).To(ConsistOf(older), "the failed backup leaves nothing behind")
		},
		Entry("because an older backup has damaged metadata", func() { damageMetadata(older[0]) }, "metadata.json"),
		Entry("because an older backup has lost its metadata", func() {
			Expect(os.Remove(filepath.Join(backups, older[0], "metadata.json"))).To(Succeed())
		}, "metadata.json"),
		Entry("because a backup with another kind of name has lost its metadata", func() {
			Expect(os.MkdirAll(filepath.Join(backups, "imported", "config"), 0o750)).To(Succeed())
		}, "metadata.json"),
		Entry("because the new index can't be written", func() {
			DeferCleanup(backup.FailIndexWrites(errors.New("no space left on device")))
		}, "no space left on device"),
	)

	It("leaves nothing behind when the configuration can't be read", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs a folder this user can't read")
		}
		Expect(os.Mkdir(filepath.Join(filepath.Dir(backups), "config", "locked"), 0)).To(Succeed())
		_, err := create()
		Expect(err).To(MatchError(os.ErrPermission))
		Expect(onDisk()).To(ConsistOf(older))
	})

	Context("when deleting a backup", func() {
		DescribeTable("lists the backups that are left when the index can't be used",
			func(breakIndex func()) {
				breakIndex()
				Expect(manager.DeleteBackup(older[0])).To(Succeed())
				Expect(onDisk()).To(ConsistOf(older[1]))
				Expect(listed()).To(ConsistOf(older[1]))
				Expect(setAside()).To(HaveLen(1))
			},
			Entry("damaged", damage("damaged")),
			Entry("unreadable", makeUnreadable),
		)

		It("deletes nothing when the index can be neither read nor rebuilt", func() {
			makeUnreadable()
			damageMetadata(older[1])
			Expect(manager.DeleteBackup(older[0])).To(MatchError(And(
				ContainSubstring(older[0]+" was not deleted"), ContainSubstring(older[1]))))
			Expect(onDisk()).To(ConsistOf(older))
			Expect(index).To(BeADirectory())
		})

		It("needs no index", func() {
			Expect(os.Remove(index)).To(Succeed())
			Expect(manager.DeleteBackup(older[0])).To(Succeed())
			Expect(onDisk()).To(ConsistOf(older[1]))
			Expect(index).NotTo(BeAnExistingFile())
		})

		It("says that the next change repairs a damaged index it can't write", func() {
			damage("damaged")()
			restore := backup.FailIndexWrites(errors.New("no space left on device"))
			DeferCleanup(restore)
			Expect(manager.DeleteBackup(older[0])).To(MatchError(ContainSubstring("the next backup you create or delete rebuilds it")))
			restore()

			id, err := create()
			Expect(err).NotTo(HaveOccurred())
			Expect(listed()).To(ConsistOf(older[1], id))
		})

		It("says what is left when the index can't be written, and removes it on the next try", func() {
			restore := backup.FailIndexWrites(errors.New("no space left on device"))
			DeferCleanup(restore)
			Expect(manager.DeleteBackup(older[0])).To(MatchError(And(
				ContainSubstring("the backup list was not updated"), ContainSubstring("no space left on device"))))
			restore()

			Expect(manager.DeleteBackup(older[0])).To(Succeed())
			Expect(listed()).To(ConsistOf(older[1]))
			Expect(manager.DeleteBackup(older[0])).To(MatchError(ContainSubstring("not found")))
		})
	})
})
