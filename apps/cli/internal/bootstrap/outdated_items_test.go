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

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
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
		downloads          int
	)

	// script is a plugin whose item schema declares the given properties. Any
	// other command records that this version ran.
	script := func(version, properties string) []byte {
		return fmt.Appendf(nil, `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"%[1]s","api_version":%[2]d,"version":"%[3]s","commands":[{"name":"install"},{"name":"uninstall"}]}'
elif grep -q '"command": *"schema"' "$2"; then
 echo '{"type":"result","item":"schema","status":"planned","data":{"properties":{"item":{"type":"object","additionalProperties":false,"properties":{%[4]s}}}}}' >> "$4"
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

		downloads = 0
		published = script("2.0.0", newFields)
		platformKey := runtime.GOOS + "-" + runtime.GOARCH
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/" + plugin:
				_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
					PluginInfo: sdk.PluginInfo{Name: plugin, Version: "2.0.0", APIVersion: sdk.APIVersion},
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
