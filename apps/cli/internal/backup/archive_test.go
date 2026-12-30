package backup_test

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

var errDiskFull = errors.New("no space left on device")

// fullDisk is an archive file on a disk with room for limit more bytes.
type fullDisk struct {
	io.WriteCloser
	limit    int
	closeErr error
}

func (d *fullDisk) Write(p []byte) (int, error) {
	if len(p) <= d.limit {
		d.limit -= len(p)
		return d.WriteCloser.Write(p)
	}
	n, _ := d.WriteCloser.Write(p[:d.limit])
	d.limit = 0
	return n, errDiskFull
}

func (d *fullDisk) Close() error { return errors.Join(d.WriteCloser.Close(), d.closeErr) }

// archiveEntry is a file in an archive that a spec writes itself.
type archiveEntry struct{ name, content string }

// replaceArchive replaces the archive of a compressed backup.
func replaceArchive(manager *backup.BackupManager, id string, entries ...archiveEntry) {
	GinkgoHelper()
	dir, err := manager.BackupDir(id)
	Expect(err).NotTo(HaveOccurred())
	file, err := os.Create(filepath.Join(dir, "config.tar.gz"))
	Expect(err).NotTo(HaveOccurred())
	compressed := gzip.NewWriter(file)
	archive := tar.NewWriter(compressed)
	for _, entry := range entries {
		Expect(archive.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o600, Size: int64(len(entry.content)), Typeflag: tar.TypeReg})).To(Succeed())
		_, err := io.WriteString(archive, entry.content)
		Expect(err).NotTo(HaveOccurred())
	}
	Expect(archive.Close()).To(Succeed())
	Expect(compressed.Close()).To(Succeed())
	Expect(file.Close()).To(Succeed())
}

var _ = Describe("Compressed backup", func() {
	var (
		manager *backup.BackupManager
		base    string
	)
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(base, "config"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(base, "config", "config.yaml"), []byte("git: {}\n"), 0o600)).To(Succeed())
		manager = backup.NewBackupManager(base)
	})
	create := func() (*backup.BackupMetadata, error) {
		return manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
	}

	DescribeTable("fails and leaves nothing behind when the archive is incomplete", func(limit int, closeErr error) {
		older, err := create()
		Expect(err).NotTo(HaveOccurred())
		var closed *fullDisk
		DeferCleanup(backup.ReplaceArchive(func(file io.WriteCloser) io.WriteCloser {
			closed = &fullDisk{WriteCloser: file, limit: limit, closeErr: closeErr}
			return closed
		}))

		_, err = create()

		Expect(err).To(MatchError(errDiskFull))
		Expect(closed.WriteCloser.Close()).To(MatchError(os.ErrClosed), "the archive file is closed")
		Expect(filepath.Glob(filepath.Join(base, "backups", "backup-*"))).To(ConsistOf(filepath.Join(base, "backups", older.ID)))
		Expect(manager.ListBackups("", 0)).To(ConsistOf(HaveField("ID", older.ID)))
	},
		Entry("because nothing fits on the disk", 0, nil),
		Entry("because its end doesn't fit", 40, nil),
		Entry("because closing the file fails", 1<<20, errDiskFull),
	)
})
