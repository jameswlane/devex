//go:build !windows

package tui

import (
	"context"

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
		Expect(runInstallLanes(context.Background(), apps, func(context.Context, []types.CrossPlatformApp) error { order = append(order, "prepare"); return nil }, func(_ context.Context, _ int, app types.CrossPlatformApp) error {
			order = append(order, app.Name)
			return nil
		})).To(Succeed())
		Expect(order).To(Equal([]string{"prepare", "base", "consumer"}))
	})
})
