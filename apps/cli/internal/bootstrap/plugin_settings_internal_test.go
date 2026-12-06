package bootstrap

import (
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Configured plugin settings", func() {
	settingsOf := func(req sdk.Request) map[string]any {
		if len(req.Settings) == 0 {
			return nil
		}
		var settings map[string]any
		Expect(json.Unmarshal(req.Settings, &settings)).To(Succeed())
		return settings
	}

	It("sends the plugin's own block with every request", func() {
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"cask": true},
		}}
		req := sdk.NewRequest(sdk.CommandInstall)
		Expect(b.applyPluginSettings("package-manager-brew", &req)).To(Succeed())
		Expect(settingsOf(req)).To(Equal(map[string]any{"cask": true}))
	})

	It("leaves a request alone when the plugin has no block", func() {
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"cask": true},
		}}
		req := sdk.NewRequest(sdk.CommandInstall)
		Expect(b.applyPluginSettings("package-manager-apt", &req)).To(Succeed())
		Expect(req.Settings).To(BeEmpty())
	})

	It("lets a flag typed on the command line win over a configured value", func() {
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"cask": true, "formula": false},
		}}
		req := sdk.NewRequest(sdk.CommandInstall)
		raw, err := sdk.MarshalSettings(map[string]any{"cask": false})
		Expect(err).ToNot(HaveOccurred())
		req.Settings = raw
		Expect(b.applyPluginSettings("package-manager-brew", &req)).To(Succeed())
		Expect(settingsOf(req)).To(Equal(map[string]any{"cask": false, "formula": false}))
	})

	It("lets a flag win over a configured key spelled in another case", func() {
		// The configuration loader lowercases keys; a flag keeps its spelling.
		// The plugin's decoder reads both as one field, so only the flag's
		// value may reach it.
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"apitoken": "from-config"},
		}}
		req := sdk.NewRequest(sdk.CommandInstall)
		raw, err := sdk.MarshalSettings(map[string]any{"apiToken": "from-flag"})
		Expect(err).ToNot(HaveOccurred())
		req.Settings = raw
		Expect(b.applyPluginSettings("package-manager-brew", &req)).To(Succeed())
		Expect(settingsOf(req)).To(Equal(map[string]any{"apiToken": "from-flag"}))
	})

	It("never forwards the settings the CLI reads itself", func() {
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"enabled": true, "cask": true},
		}}
		req := sdk.NewRequest(sdk.CommandInstall)
		Expect(b.applyPluginSettings("package-manager-brew", &req)).To(Succeed())
		Expect(settingsOf(req)).To(Equal(map[string]any{"cask": true}))
	})

	It("never forwards a flag naming a setting the CLI reads itself", func() {
		b := &PluginBootstrap{}
		req := sdk.NewRequest(sdk.CommandInstall)
		raw, err := sdk.MarshalSettings(map[string]any{"enabled": true, "cask": true})
		Expect(err).ToNot(HaveOccurred())
		req.Settings = raw
		Expect(b.applyPluginSettings("package-manager-brew", &req)).To(Succeed())
		Expect(settingsOf(req)).To(Equal(map[string]any{"cask": true}))
	})

	It("refuses to run a plugin the configuration disabled", func() {
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"enabled": false},
		}}
		req := sdk.NewRequest(sdk.CommandInstall)
		err := b.applyPluginSettings("package-manager-brew", &req)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("package-manager-brew is disabled"))
	})

	It("gives every bootstrap the configured blocks, however it was built", func() {
		// Commands build their own bootstrap; each one must still refuse a
		// plugin the user disabled.
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		SetConfiguredPluginSettings(map[string]map[string]any{
			"package-manager-brew": {"enabled": false},
		})
		DeferCleanup(func() { SetConfiguredPluginSettings(nil) })

		b, err := NewPluginBootstrap(true)
		Expect(err).ToNot(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandInstall)
		err = b.applyPluginSettings("package-manager-brew", &req)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("package-manager-brew is disabled"))
	})

	It("still lets a disabled plugin describe its configuration", func() {
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{
			"package-manager-brew": {"enabled": false},
		}}
		req := sdk.NewRequest(sdk.CommandSchema)
		Expect(b.applyPluginSettings("package-manager-brew", &req)).To(Succeed())
		Expect(req.Settings).To(BeEmpty())
	})
})
