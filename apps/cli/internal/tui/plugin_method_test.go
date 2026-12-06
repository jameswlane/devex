package tui

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("plugin install method in the streaming installer (#757)", func() {
	It("runs the app's plugin command instead of a shell command", func() {
		original := runPluginCommand
		DeferCleanup(func() { runPluginCommand = original })
		var commands []string
		hasDeadline := false
		runPluginCommand = func(ctx context.Context, command string) error {
			commands = append(commands, command)
			_, hasDeadline = ctx.Deadline()
			return nil
		}

		installer := &StreamingInstaller{repo: &MockRepository{}, ctx: context.Background(), config: DefaultInstallerConfig()}
		opt := types.InstallOption{
			Provider:  types.InstallMethodPlugin,
			Platforms: []string{"linux", "macos"},
			Config:    map[string]any{"options": map[string]any{"command": "package-manager-mise ensure-installed"}},
		}
		app := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{opt}}

		Expect(installer.executeInstallCommand(context.Background(), app, &opt)).To(Succeed())
		Expect(commands).To(Equal([]string{"package-manager-mise ensure-installed"}))
		Expect(hasDeadline).To(BeTrue(), "the plugin step runs under the installation timeout")
	})
})
