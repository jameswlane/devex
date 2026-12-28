package commands

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Catalog sections newer than the installed plugin", func() {
	const plugin = "package-manager-fake"

	var (
		installedPath string
		downloads     int
	)

	// script is a plugin whose item schema declares the given properties.
	script := func(version, properties string) []byte {
		return fmt.Appendf(nil, `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"%s","api_version":%d,"version":"%s","commands":[{"name":"install"}]}'
else
 echo '{"type":"result","item":"schema","status":"planned","data":{"properties":{"item":{"type":"object","additionalProperties":false,"properties":{%s}}}}}' >> "$4"
fi
`, plugin, sdk.APIVersion, version, properties)
	}
	newer := script("2.0.0", `"url":{"type":"string"},"install_env":{"type":"object"}`)

	installOld := func(version string) {
		Expect(os.WriteFile(installedPath, script(version, `"url":{"type":"string"}`), 0o700)).To(Succeed())
	}
	// install, update and upgrade check before they start the plugin runtime,
	// so the provider has nothing to return.
	check := func(section map[string]any) []string {
		checker := updatingPluginSchemaChecker(GinkgoT().TempDir(), func() *bootstrap.PluginBootstrap { return nil })
		var messages []string
		for _, app := range []string{"Goose", "Other"} {
			for _, finding := range checker.CheckProviderSection(context.Background(), "", app, "install[0].fake", "fake", section) {
				messages = append(messages, finding.Message)
			}
		}
		return messages
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		pluginDir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
		installedPath = filepath.Join(pluginDir, "devex-plugin-"+plugin)

		downloads = 0
		platformKey := runtime.GOOS + "-" + runtime.GOARCH
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/" + plugin:
				_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
					PluginInfo: sdk.PluginInfo{Name: plugin, Version: "2.0.0", APIVersion: sdk.APIVersion},
					Binaries:   map[string]sdk.PlatformBinary{platformKey: {URL: "http://example.invalid/bin", Checksum: fmt.Sprintf("%x", sha256.Sum256(newer)), Size: int64(len(newer))}},
				})
			case "/api/v1/plugins/" + plugin + "/download/" + platformKey:
				downloads++
				_, _ = w.Write(newer)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
	})

	newSection := map[string]any{"url": "https://example.com", "install_env": map[string]any{"CONFIGURE": "false"}}

	It("updates the plugin once and accepts the section", func() {
		installOld("1.0.0")
		Expect(check(newSection)).To(BeEmpty())
		Expect(downloads).To(Equal(1))
		Expect(os.ReadFile(installedPath)).To(Equal(newer))
	})

	It("still reports a field the updated plugin does not know", func() {
		installOld("1.0.0")
		messages := check(map[string]any{"bogus": true})
		Expect(messages).To(HaveLen(2))
		Expect(messages).To(HaveEach(And(ContainSubstring(`unknown field "bogus"`), Not(ContainSubstring("plugin update")))))
		Expect(downloads).To(Equal(1))
	})

	It("does not download when the section is valid", func() {
		installOld("1.0.0")
		Expect(check(map[string]any{"url": "https://example.com"})).To(BeEmpty())
		Expect(downloads).To(BeZero())
	})

	DescribeTable("keeps the plugin and names the fix", func(version, flag string) {
		viper.Set(flag, true)
		installOld(version)
		messages := check(newSection)
		Expect(messages).To(HaveLen(2))
		Expect(messages).To(HaveEach(ContainSubstring("devex plugin update " + plugin)))
		Expect(downloads).To(BeZero())
	},
		Entry("when downloads are disabled", "1.0.0", "skip-plugin-download"),
		Entry("offline", "1.0.0", "offline"),
		Entry("for a local build", "dev", "verbose"),
		Entry("when it is already current", "2.0.0", "verbose"),
	)

	It("accepts the section in a dry run without updating the plugin", func() {
		viper.Set("dry-run", true)
		installOld("1.0.0")
		Expect(check(newSection)).To(BeEmpty())
		Expect(downloads).To(BeZero())
		Expect(os.ReadFile(installedPath)).NotTo(Equal(newer))
	})

	It("does not update plugins for config validate", func() {
		installOld("1.0.0")
		running, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		checker := pluginSchemaChecker(GinkgoT().TempDir(), func() *bootstrap.PluginBootstrap { return running })
		Expect(checker.CheckProviderSection(context.Background(), "", "Goose", "install[0].fake", "fake", newSection)).To(HaveLen(1))
		Expect(downloads).To(BeZero())
	})
})
