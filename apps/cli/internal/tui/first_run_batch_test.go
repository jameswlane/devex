//go:build !windows

package tui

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
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Batching on a first run, before the provider plugin is installed (#900)", func() {
	It("asks the plugin it downloads which apps are installed before batching them", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		// Keep ambient XDG paths from moving the plugin fixture out of home.
		for _, key := range []string{"DATA", "CONFIG", "CACHE", "STATE"} {
			GinkgoT().Setenv("DEVEX_"+key+"_DIR", filepath.Join(home, strings.ToLower(key)))
		}
		Expect(os.MkdirAll(sdk.PathsForHome(home).Plugins(), 0o750)).To(Succeed())

		// A registry serving package-manager-zbrew, which declares the item
		// schema and batch-install but is not installed yet.
		info, err := json.Marshal(sdk.PluginInfo{
			APIVersion:   sdk.APIVersion,
			Name:         "package-manager-zbrew",
			Version:      "1.0.0",
			Provides:     []string{"zbrew"},
			Schemas:      []string{"item", "settings"},
			Capabilities: []string{sdk.CapabilityBatchInstall},
			Commands:     []sdk.PluginCommand{{Name: sdk.CommandInstall}, {Name: sdk.CommandIsInstalled}},
		})
		Expect(err).NotTo(HaveOccurred())
		payload := []byte("#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n printf '%s\\n' '" + string(info) + "'\n exit 0\nfi\nexit 99\n")
		platformKey := runtime.GOOS + "-" + runtime.GOARCH
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/plugins/package-manager-zbrew":
				_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
					PluginInfo: sdk.PluginInfo{APIVersion: sdk.APIVersion, Name: "package-manager-zbrew", Version: "1.0.0"},
					Binaries: map[string]sdk.PlatformBinary{platformKey: {
						URL: "http://example.invalid/bin", Checksum: fmt.Sprintf("%x", sha256.Sum256(payload)), Size: int64(len(payload)),
					}},
				})
			case "/api/v1/plugins/package-manager-zbrew/download/" + platformKey:
				_, _ = w.Write(payload)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)

		pb, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())
		installers.InitializeWithPluginBootstrap(pb)
		DeferCleanup(installers.InitializeWithPluginBootstrap, (*bootstrap.PluginBootstrap)(nil))
		// Read the real manifest, not the pinned first-party ones.
		DeferCleanup(installers.SetProviderPluginInfoForTesting(nil))
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "zbrew", Plugin: "package-manager-zbrew", Platforms: []string{"linux", "macos"}}))

		var commands []string
		orig := runProviderRequest
		runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			commands = append(commands, req.Command)
			status := sdk.StatusInstalled // both formulas are already installed
			results := make([]sdk.Result, 0, len(req.Items))
			for _, id := range reqItemIDs(req) {
				results = append(results, sdk.Result{Item: id, Status: status})
			}
			return sdk.Response{Results: results}, nil
		}
		DeferCleanup(func() { runProviderRequest = orig })

		// Packages-only options: before the plugin is installed nothing marks
		// them as structured items.
		apps := []types.CrossPlatformApp{providerApp("jq", "zbrew", "jq"), providerApp("ripgrep", "zbrew", "ripgrep")}
		si := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		DeferCleanup(si.cancel)
		Expect(si.preparePackageRun(context.Background(), apps, apps, home)).To(Succeed())

		Expect(commands).To(Equal([]string{sdk.CommandIsInstalled}))
		Expect(si.batch.preinstalled).To(SatisfyAll(HaveKey("jq"), HaveKey("ripgrep")))
		Expect(si.batch.batchInstalled).To(BeEmpty())
	})
})
