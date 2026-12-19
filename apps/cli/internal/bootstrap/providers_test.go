package bootstrap_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Providers from the plugin registry (#865)", func() {
	var (
		home        string
		registryURL string
		requests    atomic.Int32
		app         types.CrossPlatformApp
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		// The loader reads the process environment; the seeded cache is
		// written under ProfileEnv(home), which sets neither override.
		GinkgoT().Setenv("XDG_CACHE_HOME", "")
		GinkgoT().Setenv("DEVEX_CACHE_DIR", "")
		requests.Store(0)
		// A package-manager plugin the CLI has never heard of.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/registry" {
				http.NotFound(w, r)
				return
			}
			requests.Add(1)
			_ = json.NewEncoder(w).Encode(sdk.PluginRegistry{Plugins: map[string]sdk.PluginMetadata{
				"package-manager-fakepm": {
					PluginInfo: sdk.PluginInfo{
						Name: "package-manager-fakepm", APIVersion: sdk.APIVersion,
						Provides: []string{"fakepm"}, Roles: []string{"system-packages"}, Requires: []string{"fakepm-cli"},
					},
					Platforms: []string{"linux"},
					Type:      "package-manager",
				},
			}})
		}))
		DeferCleanup(server.Close)
		registryURL = server.URL
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
		bootstrap.ReloadProvidersForTesting()
		DeferCleanup(bootstrap.ReloadProvidersForTesting)
		app = types.CrossPlatformApp{Name: "Fake Tool", Install: []types.InstallOption{{
			Provider: "fakepm", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"fake-tool"}},
		}}}
	})

	It("makes a provider plugin added to the registry usable in catalog entries with no CLI change", func() {
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{app})).To(BeEmpty())
		Expect(config.ClassifyInstallMethod("fakepm")).To(Equal(config.MethodSupported))
		Expect(types.ProviderHasRole("fakepm", "system-packages")).To(BeTrue())
		Expect(app.ResolvedOption(app.Install[0]).DependsOn).To(Equal([]string{"fakepm-cli"}))

		onMac := app
		onMac.Install = []types.InstallOption{{Provider: "fakepm", Platforms: []string{"macos"}, Config: app.Install[0].Config}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{onMac})).To(ContainElement(HaveField("Message", ContainSubstring("incompatible with macos"))))

		Expect(requests.Load()).To(Equal(int32(1)), "the index is read once")
		var written []string
		Expect(filepath.Walk(home, func(path string, _ os.FileInfo, err error) error {
			if err == nil && path != home {
				written = append(written, path)
			}
			return err
		})).To(Succeed())
		Expect(written).To(BeEmpty(), "reading providers writes no plugin state")
	})

	It("reads the registry again when the cached index is stale, and falls back to it when the registry cannot be read", func() {
		path, err := testhelper.SeedProviderIndex(testhelper.ProfileEnv(home))
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(path) //nolint:gosec // test cache path
		Expect(err).NotTo(HaveOccurred())
		var cached sdk.PluginRegistry
		Expect(json.Unmarshal(data, &cached)).To(Succeed())
		cached.LastUpdated = time.Now().Add(-2 * time.Hour)
		data, err = json.Marshal(cached)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, data, 0o600)).To(Succeed())

		bootstrap.ReloadProvidersForTesting()
		Expect(config.ClassifyInstallMethod("fakepm")).To(Equal(config.MethodSupported), "a provider published after the cache was written")
		Expect(requests.Load()).To(Equal(int32(1)))

		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		bootstrap.ReloadProvidersForTesting()
		Expect(config.ClassifyInstallMethod("apt")).To(Equal(config.MethodSupported), "the stale cache still names apt")
	})

	It("reads providers from the cached index offline, and names a provider it does not declare", func() {
		viper.Set("offline", true)
		// With no index no provider can be checked, so none is rejected:
		// a first run offline still validates and installs through plugins.
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{app})).To(BeEmpty())
		Expect(channels.Stack{Roles: map[string]string{"runtimes": "mise"}}.Validate()).To(Succeed())
		Expect(requests.Load()).To(BeZero())

		_, err := testhelper.SeedProviderIndex(testhelper.ProfileEnv(home))
		Expect(err).NotTo(HaveOccurred())
		bootstrap.ReloadProvidersForTesting()
		Expect(config.ClassifyInstallMethod("apt")).To(Equal(config.MethodSupported))
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{app})).To(ContainElement(HaveField("Message",
			And(ContainSubstring(`unknown provider "fakepm"`), ContainSubstring("known providers: apk")))))
		Expect(requests.Load()).To(BeZero())
	})

	It("stops the first registry fetch when the caller's context ends, and fetches again later (#930)", func() {
		release := make(chan struct{})
		hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		DeferCleanup(hanging.Close)
		DeferCleanup(func() { close(release) })
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", hanging.URL)
		bootstrap.ReloadProvidersForTesting()

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		Expect(providers.Load(ctx)).To(MatchError(context.DeadlineExceeded))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second), "the fetch must not wait out its own 30s timeout")

		// The cancelled fetch cached nothing: the next lookup reads the registry.
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registryURL)
		Expect(config.ClassifyInstallMethod("fakepm")).To(Equal(config.MethodSupported))
		Expect(requests.Load()).To(Equal(int32(1)))
	})

	It("stops validation's registry fetch at the caller's deadline (#930)", func() {
		release := make(chan struct{})
		hanging := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		}))
		DeferCleanup(hanging.Close)
		DeferCleanup(func() { close(release) })
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", hanging.URL)
		bootstrap.ReloadProvidersForTesting()

		settings := config.CrossPlatformSettings{HomeDir: home}
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "fake.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("name: fake-tool\ndescription: Fake\ncategory: Development Tools\ninstall:\n  - provider: fakepm\n    platforms: [linux]\n"), 0o600)).To(Succeed())

		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := config.ValidateConfig(ctx, settings, false)
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(time.Since(start)).To(BeNumerically("<", 5*time.Second), "validation must not wait out the fetch's own 30s timeout")
	})

	It("recognizes a locally installed provider plugin before bootstrap initializes", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		_, err := testhelper.SeedProviderIndex(testhelper.ProfileEnv(home))
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("DEVEX_SKIP_PLUGIN_DOWNLOAD", "true")

		pluginDir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o755)).To(Succeed())
		pluginPath := filepath.Join(pluginDir, "devex-plugin-package-manager-localpm")
		script := `#!/bin/sh
if [ "$1" = "--plugin-info" ]; then
  printf '{"api_version":2,"name":"package-manager-localpm","version":"0.1.0","description":"local","provides":["localpm"],"roles":["local-tools"],"schemas":["item","settings"],"commands":[]}'
fi
`
		Expect(os.WriteFile(pluginPath, []byte(script), 0o755)).To(Succeed())

		bootstrap.ReloadProvidersForTesting()
		localApp := types.CrossPlatformApp{
			Name: "Local Tool",
			Role: "local-tools",
			Install: []types.InstallOption{{
				Provider: "localpm",
				Config:   map[string]any{"packages": []string{"local-tool"}},
			}},
		}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{localApp})).To(BeEmpty())
		Expect(config.ClassifyInstallMethod("localpm")).To(Equal(config.MethodSupported))
		Expect(types.ProviderHasRole("localpm", "local-tools")).To(BeTrue())
		Expect(requests.Load()).To(BeZero())
	})

	It("lets a stack select a provider only an installed plugin declares, offline (#976)", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		_, err := testhelper.SeedProviderIndex(testhelper.ProfileEnv(home))
		Expect(err).NotTo(HaveOccurred())
		viper.Set("offline", true)

		// A locally built js-packages plugin the registry index does not list.
		pluginDir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o755)).To(Succeed())
		script := `#!/bin/sh
if [ "$1" = "--plugin-info" ]; then
  printf '{"api_version":2,"name":"package-manager-localjs","version":"dev","description":"local","provides":["localjs"],"roles":["js-packages"],"requires":["Node.js"],"schemas":["item","settings"],"commands":[]}'
fi
`
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-package-manager-localjs"), []byte(script), 0o755)).To(Succeed())

		bootstrap.ReloadProvidersForTesting()
		Expect(channels.Stack{Roles: map[string]string{"js-packages": "localjs"}}.Validate()).To(Succeed())
		Expect(types.ProvidersWithRole("js-packages")).To(ContainElement("localjs"))
		Expect(types.ProviderRequirements("localjs")).To(Equal([]string{"Node.js"}))
		Expect(requests.Load()).To(BeZero())
	})

	It("resolves a vcs-host only an installed plugin declares, with its requirements, before bootstrap initializes (#960)", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell fixture")
		}
		_, err := testhelper.SeedProviderIndex(testhelper.ProfileEnv(home))
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("DEVEX_SKIP_PLUGIN_DOWNLOAD", "true")

		pluginDir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o755)).To(Succeed())
		script := `#!/bin/sh
if [ "$1" = "--plugin-info" ]; then
  printf '{"api_version":2,"name":"tool-localhost","version":"0.1.0","description":"local","provides":["localhost"],"roles":["vcs-host"],"requires":["local-cli"],"schemas":["settings"],"commands":[]}'
fi
`
		Expect(os.WriteFile(filepath.Join(pluginDir, "devex-plugin-tool-localhost"), []byte(script), 0o755)).To(Succeed())

		bootstrap.ReloadProvidersForTesting()
		// Requirements is asked first, as the setup plan's dependency walk
		// may: it must not depend on an earlier lookup loading the plugin.
		Expect(types.ProviderRequirements("localhost")).To(Equal([]string{"local-cli"}))
		p, ok := providers.VCSHost("localhost")
		Expect(ok).To(BeTrue())
		Expect(p.Requires).To(Equal([]string{"local-cli"}))
		Expect(requests.Load()).To(BeZero())
	})
})
