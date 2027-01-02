package filelock_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
)

var _ = Describe("Filelock", func() {
	var lockPath string

	BeforeEach(func() {
		lockPath = filepath.Join(GinkgoT().TempDir(), "test.lock")
	})

	It("blocks a second Try with ErrHeld until released and removes the lock file", func() {
		release, err := filelock.Try(lockPath)
		Expect(err).NotTo(HaveOccurred())

		_, err = filelock.Try(lockPath)
		Expect(err).To(MatchError(filelock.ErrHeld))

		release()
		Expect(lockPath).NotTo(BeAnExistingFile())

		release2, err := filelock.Try(lockPath)
		Expect(err).NotTo(HaveOccurred())
		release2()
	})

	It("takes only an existing file in TryExisting", func() {
		_, err := filelock.TryExisting(lockPath)
		Expect(err).To(MatchError(fs.ErrNotExist))
		Expect(lockPath).NotTo(BeAnExistingFile())

		release, err := filelock.Try(lockPath)
		Expect(err).NotTo(HaveOccurred())
		_, err = filelock.TryExisting(lockPath)
		Expect(err).To(MatchError(filelock.ErrHeld))
		release()

		Expect(os.WriteFile(lockPath, nil, 0o600)).To(Succeed())
		release, err = filelock.TryExisting(lockPath)
		Expect(err).NotTo(HaveOccurred())
		release()
		Expect(lockPath).NotTo(BeAnExistingFile())
	})

	It("waits in Acquire until released, or fails with ErrHeld on timeout or ctx.Err on cancel", func() {
		release, err := filelock.Try(lockPath)
		Expect(err).NotTo(HaveOccurred())
		var releaseOnce sync.Once
		unlock := func() { releaseOnce.Do(release) }
		defer unlock()

		_, err = filelock.Wait(lockPath, 100*time.Millisecond)
		Expect(err).To(MatchError(filelock.ErrHeld))

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err = filelock.Acquire(ctx, lockPath, time.Hour)
		Expect(err).To(MatchError(context.DeadlineExceeded))

		time.AfterFunc(80*time.Millisecond, unlock)
		acquired, err := filelock.Wait(lockPath, time.Second)
		Expect(err).NotTo(HaveOccurred())
		acquired()
	})
})
