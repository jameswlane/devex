package bootstrap_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Running a plugin that is older than a catalog field", func() {
	const plugin = "package-manager-fake"

	var (
		installedPath, ran string
		published          []byte
		publishedAPI       int
		settings           json.RawMessage
		downloads          int
	)

	// script is a plugin whose item schema declares the given properties. Any
	// other command records that this version ran.
	script := func(version, properties string) []byte {
		return fmt.Appendf(nil, `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"%[1]s","api_version":%[2]d,"version":"%[3]s","commands":[{"name":"install"},{"name":"uninstall"}]}'
elif grep -q '"command": *"schema"' "$2"; then
 echo '{"type":"result","item":"schema","status":"planned","data":{"properties":{"item":{"type":"object","additionalProperties":false,"properties":{%[4]s}},"settings":{"type":"object","additionalProperties":false,"properties":{}}}}}' >> "$4"
else
 echo %[3]s >> '%[5]s'
 echo '{"type":"result","item":"goose","status":"installed"}' >> "$4"
fi
`, plugin, sdk.APIVersion, version, properties, ran)
	}
	const oldFields = `"id":{"type":"string"},"url":{"type":"string"}`
	const newFields = oldFields + `,"install_env":{"type":"object"}`

	run := func(command, item string, dryRun bool) error {
		running, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(running.Initialize(context.Background())).To(Succeed())
		req := sdk.NewRequest(command)
		req.Items = []json.RawMessage{json.RawMessage(item)}
		req.Options.DryRun = dryRun
		req.Settings = settings
		valid, _, failed, err := installers.ValidateProviderRequest(context.Background(), running, plugin, req)
		if err != nil {
			return err
		}
		for _, result := range failed {
			return errors.New(result.Error)
		}
		_, err = running.RunPlugin(context.Background(), plugin, valid)
		return err
	}
	versionsRun := func() string {
		data, err := os.ReadFile(ran)
		if os.IsNotExist(err) {
			return ""
		}
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	install := func(version string) {
		Expect(os.WriteFile(installedPath, script(version, oldFields), 0o700)).To(Succeed())
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		ran = filepath.Join(home, "ran")
		pluginDir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
		installedPath = filepath.Join(pluginDir, "devex-plugin-"+plugin)

		downloads, publishedAPI, settings = 0, sdk.APIVersion, nil
		published = script("2.0.0", newFields)
		platformKey := runtime.GOOS + "-" + runtime.GOARCH
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/" + plugin:
				_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
					PluginInfo: sdk.PluginInfo{Name: plugin, Version: "2.0.0", APIVersion: publishedAPI},
					Binaries:   map[string]sdk.PlatformBinary{platformKey: {URL: "http://example.invalid/bin", Checksum: fmt.Sprintf("%x", sha256.Sum256(published)), Size: int64(len(published))}},
				})
			case "/api/v1/plugins/" + plugin + "/download/" + platformKey:
				downloads++
				_, _ = w.Write(published)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
	})

	const goose = `{"id":"goose","url":"https://example.com","install_env":{"CONFIGURE":"false"}}`

	checkSwitch := func(preview bool) error {
		GinkgoHelper()
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "fake", Plugin: plugin, CatalogKnown: true, ItemSchema: true}))
		running, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(running.Initialize(context.Background())).To(Succeed())
		DeferCleanup(installers.UsePluginBootstrap(running))
		security.SetSchemaLoader(running.Schemas())
		DeferCleanup(func() { security.SetSchemaLoader(nil) })
		app := types.CrossPlatformApp{Name: "goose", Install: []types.InstallOption{{
			Provider: "fake", Config: map[string]any{"url": "https://example.com", "install_env": map[string]any{"CONFIGURE": "false"}},
		}}}
		return installers.CheckChannelInstall(context.Background(), app, nil, config.CrossPlatformSettings{HomeDir: filepath.Dir(ran)}, preview, nil)
	}

	It("updates an older plugin before checking a real switch", func() {
		install("1.0.0")
		Expect(checkSwitch(false)).To(Succeed())
		Expect(versionsRun()).To(Equal("2.0.0\n"))
		Expect(downloads).To(Equal(1))
	})

	It("refuses a switch when the newest plugin still rejects the item", func() {
		install("2.0.0")
		Expect(checkSwitch(false)).To(MatchError(ContainSubstring("install_env")))
		Expect(versionsRun()).To(BeEmpty())
		Expect(downloads).To(BeZero())
	})

	DescribeTable("checks plugin policy before preparing a switch and source policy afterwards", func(preview, denied bool) {
		policy := "version: '1'\nsources:\n  deny: [https://blocked.example/]\n"
		if denied {
			policy += "plugins:\n  deny: [" + plugin + "]\n"
		}
		Expect(os.WriteFile(security.SystemOrgPolicyPath, []byte(policy), 0600)).To(Succeed())
		security.ResetOrgPolicyCache()
		err := checkSwitch(preview)
		switch {
		case denied:
			Expect(err).To(MatchError(ContainSubstring("plugins.deny")))
			Expect(downloads).To(BeZero())
		case preview:
			Expect(err).To(MatchError(bootstrap.ErrPluginNotInstalled))
			Expect(downloads).To(BeZero())
		default:
			Expect(err).NotTo(HaveOccurred())
			Expect(downloads).To(Equal(1))
		}
	}, Entry("missing plugin", false, false), Entry("missing in preview", true, false), Entry("denied", false, true))

	It("updates the plugin and runs the new release", func() {
		install("1.0.0")
		Expect(run(sdk.CommandInstall, goose, false)).To(Succeed())
		Expect(versionsRun()).To(Equal("2.0.0\n"))
		Expect(downloads).To(Equal(1))
	})

	It("leaves the plugin alone when it knows every field", func() {
		install("1.0.0")
		Expect(run(sdk.CommandInstall, `{"id":"goose","url":"https://example.com"}`, false)).To(Succeed())
		Expect(versionsRun()).To(Equal("1.0.0\n"))
		Expect(downloads).To(BeZero())
	})

	It("refuses a dry run without updating the plugin", func() {
		install("1.0.0")
		Expect(run(sdk.CommandInstall, goose, true)).To(MatchError(ContainSubstring("install_env")))
		Expect(downloads).To(BeZero())
	})

	It("refuses to run a release that still does not know the field", func() {
		published = script("2.0.0", oldFields)
		install("1.0.0")
		Expect(run(sdk.CommandInstall, goose, false)).To(MatchError(ContainSubstring("install_env")))
		Expect(versionsRun()).To(BeEmpty())
	})

	It("does not download the registry's release again when it is installed", func() {
		install("2.0.0")
		Expect(run(sdk.CommandInstall, goose, false)).To(MatchError(ContainSubstring("install_env")))
		Expect(versionsRun()).To(BeEmpty())
		Expect(downloads).To(BeZero())
	})

	It("stops when the downloaded release is still the old version", func(SpecContext) {
		published = script("1.0.0", oldFields)
		install("1.0.0")
		Expect(run(sdk.CommandInstall, goose, false)).To(MatchError(ContainSubstring("install_env")))
		Expect(downloads).To(BeNumerically("<=", 1))
	}, SpecTimeout(20*time.Second))

	It("keeps the working plugin when the newer release needs a newer DevEx", func() {
		publishedAPI = sdk.APIVersion + 1
		install("1.0.0")
		Expect(run(sdk.CommandInstall, goose, false)).To(MatchError(ContainSubstring("install_env")))
		Expect(downloads).To(BeZero())
	})

	It("does not update for a request whose settings are invalid", func() {
		settings = json.RawMessage(`{"bogus":true}`)
		install("1.0.0")
		Expect(run(sdk.CommandInstall, goose, false)).To(MatchError(ContainSubstring("bogus")))
		Expect(downloads).To(BeZero())
	})

	It("applies organization policy to a source only the new release marks", func() {
		Expect(os.WriteFile(security.SystemOrgPolicyPath, []byte("version: '1'\nsources:\n  deny: [https://blocked.example/]\n"), 0o600)).To(Succeed())
		security.ResetOrgPolicyCache()
		DeferCleanup(func() { security.SetSchemaLoader(nil) })
		published = script("2.0.0", oldFields+`,"mirror":{"type":"string","x-devex-source":"url"}`)
		install("1.0.0")
		Expect(run(sdk.CommandInstall, `{"id":"goose","mirror":"https://blocked.example/x"}`, false)).To(MatchError(ContainSubstring("sources.deny")))
		Expect(versionsRun()).To(BeEmpty())
	})

	DescribeTable("refuses to run, and names the fix, when it may not update",
		func(version, flag string) {
			viper.Set(flag, true)
			install(version)
			Expect(run(sdk.CommandInstall, goose, false)).To(MatchError(And(ContainSubstring("install_env"), ContainSubstring("devex plugin update "+plugin))))
			Expect(versionsRun()).To(BeEmpty())
			Expect(downloads).To(BeZero())
		},
		Entry("offline", "1.0.0", "offline"),
		Entry("with --skip-plugin-download", "1.0.0", "skip-plugin-download"),
		Entry("for a local build", "dev", "verbose"),
	)
})
