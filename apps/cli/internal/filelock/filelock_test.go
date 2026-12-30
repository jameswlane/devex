package filelock_test

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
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

	It("waits in Acquire until released, or fails with ErrHeld on timeout or ctx.Err on cancel", func() {
		release, err := filelock.Try(lockPath)
		Expect(err).NotTo(HaveOccurred())
		var releaseOnce sync.Once
		unlock := func() { releaseOnce.Do(release) }
		defer unlock()

		_, err = filelock.Acquire(context.Background(), lockPath, 100*time.Millisecond)
		Expect(err).To(MatchError(filelock.ErrHeld))

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err = filelock.Acquire(ctx, lockPath, time.Hour)
		Expect(err).To(MatchError(context.DeadlineExceeded))

		time.AfterFunc(80*time.Millisecond, unlock)
		acquired, err := filelock.Acquire(context.Background(), lockPath, time.Second)
		Expect(err).NotTo(HaveOccurred())
		acquired()
	})

	It("never allows two goroutines to hold the lock at the same time", func() {
		var holders, taken, overlaps atomic.Int32
		var wg sync.WaitGroup
		stop := time.Now().Add(300 * time.Millisecond)
		for range 8 {
			wg.Go(func() {
				defer GinkgoRecover()
				for time.Now().Before(stop) {
					release, err := filelock.Try(lockPath)
					if err != nil {
						Expect(err).To(MatchError(filelock.ErrHeld))
						continue
					}
					if holders.Add(1) > 1 {
						overlaps.Add(1)
					}
					taken.Add(1)
					holders.Add(-1)
					release()
				}
			})
		}
		wg.Wait()
		Expect(overlaps.Load()).To(BeZero())
		Expect(taken.Load()).To(BeNumerically(">", 10))
		Expect(lockPath).NotTo(BeAnExistingFile())
	})
})
