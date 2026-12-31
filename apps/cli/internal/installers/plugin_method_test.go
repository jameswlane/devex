package installers

import (
	"context"
	"encoding/json"
	"errors"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("plugin install method (#757)", func() {
	It("dispatches quoted plugin settings and operands as whole words", func() {
		name, version, req, err := BuildPluginCommandRequest(`tool-demo@1.2.3 install --label="two words" 'some item'`)
		Expect(err).NotTo(HaveOccurred())
		Expect(name).To(Equal("tool-demo"))
		Expect(version).To(Equal("1.2.3"))
		Expect(req.Settings).To(MatchJSON(`{"label":"two words"}`))
		Expect(req.Items).To(ConsistOf(MatchJSON(`{"id":"some item","packages":["some item"]}`)))
	})

	It("runs the plugin command an app's install_command names", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "plugin", pluginBootstrap: executor, ctx: context.Background()}

		Expect(installer.Install("package-manager-mise ensure-installed", nil)).To(Succeed())
		Expect(executor.name).To(Equal("package-manager-mise"))
		Expect(executor.req.Command).To(Equal(sdk.CommandEnsureInstalled))
		Expect(executor.req.Settings).To(BeEmpty())
	})

	It("parses flags into underscore-keyed settings for plugin commands", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "plugin", pluginBootstrap: executor, ctx: context.Background()}

		Expect(installer.Install("package-manager-docker@0.1.9 ensure-installed --add-user --channel=stable --scope=machine", nil)).To(Succeed())
		Expect(executor.name).To(Equal("package-manager-docker"))
		Expect(executor.req.Command).To(Equal(sdk.CommandEnsureInstalled))
		Expect(executor.req.Options.Scope).To(Equal("machine"))
		var settings map[string]any
		Expect(json.Unmarshal(executor.req.Settings, &settings)).To(Succeed())
		Expect(settings).To(Equal(map[string]any{
			"add_user": true,
			"channel":  "stable",
		}))
	})

	It("runs a configured uninstall_command the same way", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "plugin", pluginBootstrap: executor, ctx: context.Background()}

		Expect(installer.Uninstall("tool-example remove --keep-config", nil)).To(Succeed())
		Expect(executor.name).To(Equal("tool-example"))
		Expect(executor.req.Command).To(Equal("remove"))
		var settings map[string]any
		Expect(json.Unmarshal(executor.req.Settings, &settings)).To(Succeed())
		Expect(settings).To(Equal(map[string]any{"keep_config": true}))
	})

	It("refuses a command that doesn't name a plugin and a command", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "plugin", pluginBootstrap: executor, ctx: context.Background()}

		for _, command := range []string{"", "package-manager-mise", "../evil ensure-installed", "package-manager-mise --describe"} {
			Expect(installer.Install(command, nil)).To(HaveOccurred(), command)
		}
		Expect(executor.name).To(BeEmpty())
	})

	It("updates a plugin older than the step's minimum version before running it", func() {
		executor := &versionedPluginExecutor{}
		installer := &PluginBasedInstaller{method: "plugin", pluginBootstrap: executor, ctx: context.Background()}

		Expect(installer.Uninstall("package-manager-docker@0.1.9 remove-engine", nil)).To(Succeed())
		Expect(executor.ensured).To(Equal([]string{"package-manager-docker@0.1.9"}))
		Expect(executor.name).To(Equal("package-manager-docker"))
		Expect(executor.req.Command).To(Equal("remove-engine"))

		executor = &versionedPluginExecutor{ensureErr: errors.New("plugin package-manager-docker 0.1.8 is older than the required 0.1.9")}
		installer.pluginBootstrap = executor
		Expect(installer.Install("package-manager-docker@0.1.9 ensure-installed --add-user", nil)).To(MatchError(ContainSubstring("older than the required 0.1.9")))
		Expect(executor.name).To(BeEmpty())
	})
})

// versionedPluginExecutor records plugin runs and minimum-version checks.
type versionedPluginExecutor struct {
	recordingPluginExecutor
	ensured   []string
	ensureErr error
}

func (e *versionedPluginExecutor) EnsurePluginVersionWithContext(_ context.Context, name, minVersion string) (sdk.PluginMetadata, error) {
	e.ensured = append(e.ensured, name+"@"+minVersion)
	return sdk.PluginMetadata{}, e.ensureErr
}
