//go:build !windows

package tui

import (
	"context"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/spf13/viper"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Shared lane progress", func() {
	It("keeps both active apps visible and counts each completion once", func() {
		apps := []types.CrossPlatformApp{providerApp("bat", "apt", "bat"), providerApp("node", "apt", "node")}
		model := NewModel(apps)
		model.Update(AppStartedMsg{AppName: "bat", AppIndex: 0})
		model.Update(AppStartedMsg{AppName: "node", AppIndex: 1})
		Expect(model.activeApps).To(HaveLen(2))
		model.Update(AppCompleteMsg{AppName: "node"})
		Expect(model.activeApps).To(HaveKey("bat"))
		Expect(model.currentApp).To(Equal(0))
		model.Update(AppCompleteMsg{AppName: "node"})
		Expect(model.completedApps).To(Equal(int64(1)))
		model.Update(AppCompleteMsg{AppName: "bat"})
		Expect(model.activeApps).To(BeEmpty())
		Expect(model.completedApps).To(Equal(int64(2)))
	})
})

var _ = Describe("Scheduled TUI installs", func() {
	It("prepares first and honors selected dependency order", func() {
		old := viper.Get("install-concurrency")
		viper.Set("install-concurrency", 2)
		defer viper.Set("install-concurrency", old)
		apps := []types.CrossPlatformApp{providerApp("consumer", "apt", "consumer"), providerApp("base", "apt", "base")}
		apps[0].DependsOn = []string{"base"}
		var order []string
		Expect(runInstallLanes(context.Background(), apps, func(context.Context, []types.CrossPlatformApp) error { order = append(order, "prepare"); return nil }, func(string) bool { return false }, func(_ context.Context, _ int, app types.CrossPlatformApp) error {
			order = append(order, app.Name)
			return nil
		})).To(Succeed())
		Expect(order).To(Equal([]string{"prepare", "base", "consumer"}))
	})

	// The paused interface reads no messages, so another lane would block on its
	// first log line while its installation timeout runs.
	DescribeTable("runs nothing beside an install that takes over the terminal", func(goos string, parallel bool) {
		viper.Set("install-concurrency", 2)
		DeferCleanup(func() { viper.Set("install-concurrency", nil) })
		original := brewTerminalOS
		DeferCleanup(func() { brewTerminalOS = original })
		brewTerminalOS = goos
		si := &StreamingInstaller{program: tea.NewProgram(NewModel(nil))}
		apps := []types.CrossPlatformApp{providerApp("jq", "brew", "jq"), providerApp("node", "mise", "node")}

		var active, most atomic.Int32
		Expect(runInstallLanes(context.Background(), apps, nil, si.handsOverTerminal, func(context.Context, int, types.CrossPlatformApp) error {
			now := active.Add(1)
			defer active.Add(-1)
			if now > most.Load() {
				most.Store(now)
			}
			time.Sleep(200 * time.Millisecond)
			return nil
		})).To(Succeed())
		Expect(most.Load() > 1).To(Equal(parallel))
	},
		Entry("macOS", "darwin", false),
		Entry("Linux", "linux", true),
	)
})
