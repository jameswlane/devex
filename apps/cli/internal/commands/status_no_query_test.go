package commands_test

import (
	"bytes"
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Status for apps without a package query", func() {
	const binary = "devex-653-probe"
	var (
		repo     types.Repository
		settings config.CrossPlatformSettings
	)

	runStatus := func(app string) (status.AppStatus, error) {
		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{"--app", app, "--format", "json"})
		err := cmd.Execute()
		var results []status.AppStatus
		Expect(json.Unmarshal(out.Bytes(), &results)).To(Succeed(), out.String())
		Expect(results).To(HaveLen(1))
		return results[0], err
	}

	BeforeEach(func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
			"snap":     {},
			"curlpipe": {Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}, Capabilities: []string{sdk.CapabilityRequiresInstalledBinary}},
		}))
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)
		// An empty PATH keeps a real binary of the same name out of the check.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())

		db := datastore.NewInMemorySQLite()
		DeferCleanup(func() { Expect(db.Close()).To(Succeed()) })
		repo = repository.NewRepository(db)
		settings = config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
			{
				Name:   "probe-agent",
				Verify: types.Verify{Binary: binary},
				Install: []types.InstallOption{{
					Provider: "curlpipe",
					Config:   map[string]any{"url": "https://example.com/install.sh"},
				}},
			},
			// A plugin release without an installed query.
			{
				Name: "no-query",
				Install: []types.InstallOption{{
					Provider: "snap",
					Config:   map[string]any{"packages": []string{"no-query"}},
				}},
			},
		}}
	})

	DescribeTable("reports built-in steps as unknown without a provider query", func(method string, packages []string) {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{}))
		settings.ApplicationOverrides = []types.CrossPlatformApp{{
			Name: "builtin-tool",
			Install: []types.InstallOption{{
				Provider: method,
				Config:   map[string]any{"packages": packages},
			}},
		}}
		result, err := runStatus("builtin-tool")
		Expect(err).NotTo(HaveOccurred())
		Expect(result.InstallMethod).To(Equal(method))
		Expect(result.Status).To(Equal("unknown"))
		Expect(result.Installed).To(BeFalse())
		Expect(result.Issues).To(ContainElement("unsupported"))
	}, Entry("plugin", types.InstallMethodPlugin, []string{"package-manager-mise", "ensure-installed"}),
		Entry("script", "script", []string{"setup.sh"}))

	It("reports an unavailable plugin as an error in JSON", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{}))
		Expect(repo.AddApp("no-query")).To(Succeed())
		result, err := runStatus("no-query")
		Expect(result.Status).To(Equal("error"))
		Expect(err).To(HaveOccurred())
		Expect(result.Installed).To(BeFalse())
		Expect(result.Issues).To(ContainElement("plugin_unavailable"))
	})

	It("uses an advertised installed query for snap", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"snap": {Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}}}))
		Expect(repo.AddApp("no-query")).To(Succeed())
		result, err := runStatus("no-query")
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Installed).To(BeTrue())
		// Plain status also runs health checks; the empty PATH can add a warning.
		Expect(result.Status).To(BeElementOf("healthy", "warning"))
	})

	It("requires installed_binary only when the query declares that constraint", func(ctx SpecContext) {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{
			"sample": {Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}, Capabilities: []string{sdk.CapabilityRequiresInstalledBinary}},
			"apt":    {Commands: []sdk.PluginCommand{{Name: sdk.CommandList}}},
		}))
		Expect(installers.HasInstalledQuery(ctx, "sample", nil)).To(BeFalse())
		Expect(installers.HasInstalledQuery(ctx, "sample", map[string]any{"installed_binary": "widget"})).To(BeTrue())
		Expect(installers.HasInstalledQuery(ctx, "apt", nil)).To(BeFalse())
	})

	It("reports a curlpipe app whose item declares no installed_binary as unknown, not installed", func() {
		// The curlpipe plugin answers is-installed from the item's
		// installed_binary; the app-level verify.binary is only a presence
		// hint and does not stand in for it.
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		Expect(repo.AddApp("probe-agent")).To(Succeed())

		result, err := runStatus("probe-agent")
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal("unknown"))
		Expect(result.Installed).To(BeFalse())
	})

	It("reports an app with no installed query and no installed_binary as unknown, not installed", func() {
		// Test mode provides an installer for snap whose IsInstalled always
		// says yes, as the real plugin installer does for methods without a
		// package query.
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		Expect(repo.AddApp("no-query")).To(Succeed())

		result, err := runStatus("no-query")
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Status).To(Equal("unknown"))
		Expect(result.Installed).To(BeFalse())
	})

	It("keeps --fix YAML output parseable for an app it cannot check", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		Expect(repo.AddApp("no-query")).To(Succeed())
		cmd := commands.NewStatusCmdWithPluginProvider(repo, settings, nil)
		cmd.SetArgs([]string{"--app", "no-query", "--fix", "--format", "yaml"})

		var err error
		output := captureStatusStdout(func() { err = cmd.Execute() })

		Expect(err).NotTo(HaveOccurred())
		var results []status.AppStatus
		Expect(yaml.Unmarshal([]byte(output), &results)).To(Succeed(), output)
		Expect(results).To(HaveLen(1))
		Expect(results[0].Status).To(Equal("unknown"))
	})
})
