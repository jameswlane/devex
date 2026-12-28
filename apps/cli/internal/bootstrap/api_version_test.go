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
	"sync/atomic"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Plugin API version enforcement in bootstrap", func() {
	var (
		home      string
		pluginDir string
	)

	makePluginScript := func(name, version string, apiVersion int, body string) []byte {
		info, err := json.Marshal(sdk.PluginInfo{
			APIVersion:  apiVersion,
			Name:        name,
			Version:     version,
			Description: "version test plugin",
			Commands:    []sdk.PluginCommand{{Name: sdk.CommandInstall}},
		})
		Expect(err).NotTo(HaveOccurred())
		return []byte("#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n printf '%s\\n' '" + string(info) + "'\n exit 0\nfi\n" + body + "\n")
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		pluginDir = sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o750)).To(Succeed())
	})

	It("forwards the root --offline and --no-cache flags on every plugin request", func() {
		captured := filepath.Join(home, "request.json")
		script := makePluginScript("artifacts", "1.0.0", sdk.APIVersion, `cp "$2" `+captured)
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-artifacts"), script, 0o700)).To(Succeed())
		viper.Set("offline", true)
		viper.Set("no-cache", true)

		pb, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(pb.Initialize(context.Background())).To(Succeed())
		_, _ = pb.RunPlugin(context.Background(), "artifacts", sdk.NewRequest(sdk.CommandInstall))

		data, err := os.ReadFile(captured)
		Expect(err).NotTo(HaveOccurred())
		var req sdk.Request
		Expect(json.Unmarshal(data, &req)).To(Succeed())
		Expect(req.Options.Offline).To(BeTrue())
		Expect(req.Options.NoCache).To(BeTrue())
	})

	It("refuses a plugin whose api_version is newer than the CLI supports", func() {
		marker := filepath.Join(home, "ran")
		script := makePluginScript("future-plugin", "3.0.0", sdk.APIVersion+1, "touch "+marker)
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-future-plugin"), script, 0o700)).To(Succeed())

		pb, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(pb.Initialize(context.Background())).To(Succeed())

		_, err = pb.RunPlugin(context.Background(), "future-plugin", sdk.NewRequest(sdk.CommandInstall))
		var versionErr *sdk.PluginAPIVersionError
		Expect(errors.As(err, &versionErr)).To(BeTrue())
		Expect(versionErr.IsTooNew()).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("upgrade devex"))
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("says that a slow plugin timed out instead of replacing it", func() {
		path := filepath.Join(pluginDir, "devex-plugin-slow")
		slow := []byte("#!/bin/sh\nexec sleep 30\n")
		Expect(os.WriteFile(path, slow, 0o700)).To(Succeed())
		var requests atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			http.NotFound(w, r)
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
		pb, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		pb.GetManager().SetMetadataTimeout(50 * time.Millisecond)

		_, runErr := pb.RunPlugin(context.Background(), "slow", sdk.NewRequest(sdk.CommandInstall))
		_, previewErr := pb.RunInstalledPlugin(context.Background(), "slow", sdk.NewRequest(sdk.CommandInstall), sdk.PluginRunOptions{})
		for _, err := range []error{runErr, previewErr} {
			Expect(err).To(MatchError(ContainSubstring("plugin slow timed out")))
			Expect(err).NotTo(MatchError(ContainSubstring("outdated")))
		}
		Expect(requests.Load()).To(BeZero())
		Expect(os.ReadFile(path)).To(Equal(slow))
	})

	It("updates an API-compatible plugin missing catalog metadata before maintenance", func() {
		const name = "package-manager-other"
		old := makePluginScript(name, "1.0.0", sdk.APIVersion, "exit 99")
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-"+name), old, 0o700)).To(Succeed())
		payload := []byte(`#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-other","api_version":2,"version":"2.0.0","catalog":{"maintenance":["upgrade"]},"commands":[{"name":"upgrade"}]}'
else
 exit 99
fi
`)
		platformKey := runtime.GOOS + "-" + runtime.GOARCH
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/" + name:
				_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{PluginInfo: sdk.PluginInfo{Name: name, Version: "2.0.0", APIVersion: sdk.APIVersion}, Binaries: map[string]sdk.PlatformBinary{platformKey: {URL: "http://example.invalid/bin", Checksum: fmt.Sprintf("%x", sha256.Sum256(payload)), Size: int64(len(payload))}}})
			case "/api/v1/plugins/" + name + "/download/" + platformKey:
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
		pb, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		viper.Set("offline", true)
		_, err = pb.EnsureMaintenancePlugin(context.Background(), name)
		Expect(err).To(MatchError(ContainSubstring("devex plugin update package-manager-other")))
		viper.Set("offline", false)
		updated, err := pb.EnsureMaintenancePlugin(context.Background(), name)
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.Catalog).NotTo(BeNil())
		Expect(updated.Catalog.Maintenance).To(Equal([]string{"upgrade"}))
	})
	It("auto-updates an outdated plugin through the registry and succeeds once updated to v2", func() {
		oldScript := makePluginScript("upgradable", "1.0.0", 1, "exit 99")
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-upgradable"), oldScript, 0o700)).To(Succeed())

		newPayload := makePluginScript("upgradable", "2.0.0", sdk.APIVersion, `printf '%s\n' '{"type":"result","item":"git","status":"installed"}' >> "$4"`)
		checksum := fmt.Sprintf("%x", sha256.Sum256(newPayload))
		platformKey := runtime.GOOS + "-" + runtime.GOARCH

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			meta := sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{APIVersion: sdk.APIVersion, Name: "upgradable", Version: "2.0.0"},
				Binaries: map[string]sdk.PlatformBinary{
					platformKey: {URL: "http://example.invalid/bin", Checksum: checksum, Size: int64(len(newPayload))},
				},
			}
			switch r.URL.Path {
			case "/api/v1/plugins/upgradable":
				_ = json.NewEncoder(w).Encode(meta)
			case "/api/v1/plugins/upgradable/download/" + platformKey:
				_, _ = w.Write(newPayload)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)

		pb, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		// Discover without downloading required platform plugins.
		Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())

		item, err := sdk.MarshalItem(sdk.PackagesItem{ID: "git", Packages: []string{"git"}})
		Expect(err).NotTo(HaveOccurred())
		resp, err := pb.RunPlugin(context.Background(), "upgradable", sdk.Request{Command: sdk.CommandInstall, Items: []json.RawMessage{item}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
	})

	It("fails with an actionable error when an outdated plugin remains outdated after update", func() {
		oldScript := makePluginScript("stuck", "1.0.0", 0, "exit 99")
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-stuck"), oldScript, 0o700)).To(Succeed())

		stillOld := makePluginScript("stuck", "1.0.1", 1, "exit 99")
		checksum := fmt.Sprintf("%x", sha256.Sum256(stillOld))
		platformKey := runtime.GOOS + "-" + runtime.GOARCH

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			meta := sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{APIVersion: 1, Name: "stuck", Version: "1.0.1"},
				Binaries: map[string]sdk.PlatformBinary{
					platformKey: {URL: "http://example.invalid/bin", Checksum: checksum, Size: int64(len(stillOld))},
				},
			}
			switch r.URL.Path {
			case "/api/v1/plugins/stuck":
				_ = json.NewEncoder(w).Encode(meta)
			case "/api/v1/plugins/stuck/download/" + platformKey:
				_, _ = w.Write(stillOld)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)

		pb, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())

		_, err = pb.RunPlugin(context.Background(), "stuck", sdk.NewRequest(sdk.CommandInstall))
		var versionErr *sdk.PluginAPIVersionError
		Expect(errors.As(err, &versionErr)).To(BeTrue())
		Expect(versionErr.IsOutdated()).To(BeTrue())
		Expect(err.Error()).To(ContainSubstring("devex plugin update stuck"))
	})
})
