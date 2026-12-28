package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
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

	It("leaves out a configured value that a request option overrides", func() {
		configured := map[string]any{"dry_run": true, "cask": true}
		b := &PluginBootstrap{pluginSettings: map[string]map[string]any{"package-manager-brew": configured}}
		req := sdk.NewRequest(sdk.CommandInstall)
		Expect(b.applyPluginSettings("package-manager-brew", &req, "dry_run")).To(Succeed())
		Expect(settingsOf(req)).To(Equal(map[string]any{"cask": true}))
		Expect(configured).To(HaveKey("dry_run"), "later requests still see it")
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

	It("refuses plugin-level sources denied by organization policy", func() {
		homeDir := GinkgoT().TempDir()
		teamDir := filepath.Join(homeDir, "team")
		Expect(os.MkdirAll(teamDir, 0o755)).To(Succeed())
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		prevSystem := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(homeDir, "missing-system-policy.yaml")
		security.ResetOrgPolicyCache()
		DeferCleanup(func() {
			security.SystemOrgPolicyPath = prevSystem
			security.ResetOrgPolicyCache()
		})

		policyYAML := "version: '1'\nname: acme\nsources:\n  allow:\n    - https://packages.corp.example/\n"
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte(policyYAML), 0o600)).To(Succeed())

		b := &PluginBootstrap{
			homeDir: homeDir,
			pluginSettings: map[string]map[string]any{
				"package-manager-apt": {
					"sources": []map[string]any{{
						"name":            "untrusted",
						"uri":             "https://evil.example/apt",
						"suites":          []string{"stable"},
						"components":      []string{"main"},
						"key_url":         "https://evil.example/key.gpg",
						"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
					}},
				},
			},
		}
		security.SetSchemaLoader(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		DeferCleanup(func() { security.SetSchemaLoader(nil) })
		ctx := context.Background()
		req := sdk.NewRequest(sdk.CommandInstall)
		Expect(b.applyPluginSettings("package-manager-apt", &req)).To(Succeed())
		err := b.checkOrgPolicySettings(ctx, "package-manager-apt", req.Settings)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("sources.allow"))
		Expect(err.Error()).To(ContainSubstring("https://evil.example/"))

		// Allowed URLs pass.
		b.pluginSettings["package-manager-apt"] = map[string]any{
			"sources": []map[string]any{{
				"name":            "corp",
				"uri":             "https://packages.corp.example/apt",
				"suites":          []string{"stable"},
				"components":      []string{"main"},
				"key_url":         "https://packages.corp.example/key.gpg",
				"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
			}},
		}
		reqAllowed := sdk.NewRequest(sdk.CommandInstall)
		Expect(b.applyPluginSettings("package-manager-apt", &reqAllowed)).To(Succeed())
		Expect(b.checkOrgPolicySettings(ctx, "package-manager-apt", reqAllowed.Settings)).To(Succeed())

		// Settings whose schema cannot be read are refused under source rules.
		Expect(b.checkOrgPolicySettings(ctx, "package-manager-unknown", reqAllowed.Settings)).To(MatchError(
			ContainSubstring("package-manager-unknown settings section")))
	})
})
