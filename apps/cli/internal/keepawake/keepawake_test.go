package keepawake

import (
	"context"
	"runtime"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("An install run", func() {
	var events []string
	BeforeEach(func() {
		events = nil
		DeferCleanup(RecordForTesting(func(event string) { events = append(events, event) }))
	})

	It("holds nothing when nothing is installed", func() {
		_, release := NewRun(context.Background())
		release()
		Expect(events).To(BeEmpty())
	})

	It("holds once for concurrent installs and nested runs, until the outer run ends", func() {
		outer, release := NewRun(context.Background())
		inner, releaseInner := NewRun(outer)
		var workers sync.WaitGroup
		for range 20 {
			workers.Go(func() { Start(inner) })
		}
		workers.Wait()
		releaseInner()
		Start(outer)
		Expect(events).To(Equal([]string{"awake"}))
		release()
		release()
		Start(outer)
		Expect(events).To(Equal([]string{"awake", "released"}))
	})

	It("holds nothing without a run or after cancellation", func() {
		Start(context.Background())
		ctx, cancel := context.WithCancel(context.Background())
		ctx, release := NewRun(ctx)
		defer release()
		cancel()
		Start(ctx)
		Expect(events).To(BeEmpty())
	})

	It("holds nothing when the setting is off", func() {
		viper.Set(Setting, false)
		ctx, release := NewRun(context.Background())
		defer release()
		Start(ctx)
		Expect(events).To(BeEmpty())
	})
})

var _ = Describe("The operating system", func() {
	It("is kept awake on macOS only", func() {
		Expect(hold != nil).To(Equal(runtime.GOOS == "darwin"))
	})
})
