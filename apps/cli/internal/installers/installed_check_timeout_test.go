//go:build !windows

package installers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Installed check timeout and missing plugin preflight (#1329, #934)", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		ResetUnansweredPluginsForTesting()
		DeferCleanup(ResetUnansweredPluginsForTesting)
	})

	Describe("silent plugin timeout (#1329)", func() {
		It("times out a silent real script plugin whose child holds output open, names the plugin, and returns immediately on retry", func() {
			viper.Reset()
			DeferCleanup(viper.Reset)
			home := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			for _, key := range []string{"DATA", "CONFIG", "CACHE", "STATE"} {
				GinkgoT().Setenv("DEVEX_"+key+"_DIR", filepath.Join(home, strings.ToLower(key)))
			}

			pluginsDir := sdk.PathsForHome(home).Plugins()
			Expect(os.MkdirAll(pluginsDir, 0o750)).To(Succeed())

			infoJSON, err := json.Marshal(sdk.PluginInfo{
				APIVersion: sdk.APIVersion,
				Name:       "package-manager-apt",
				Version:    "1.0.0",
				Provides:   []string{"apt"},
				Commands:   []sdk.PluginCommand{{Name: sdk.CommandInstall}, {Name: sdk.CommandIsInstalled}},
			})
			Expect(err).NotTo(HaveOccurred())

			// A real script plugin that answers --plugin-info, then on any
			// request spawns a child holding stdout/stderr open and hangs.
			script := "#!/bin/sh\n" +
				"if [ \"$1\" = --plugin-info ]; then\n" +
				"  printf '%s\\n' '" + string(infoJSON) + "'\n" +
				"  exit 0\n" +
				"fi\n" +
				"sleep 60 &\n" +
				"sleep 60\n"
			pluginPath := filepath.Join(pluginsDir, "devex-plugin-package-manager-apt")
			Expect(os.WriteFile(pluginPath, []byte(script), 0o750)).To(Succeed())

			pb, err := bootstrap.NewPluginBootstrap(true)
			Expect(err).NotTo(HaveOccurred())
			Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())
			DeferCleanup(UsePluginBootstrap(pb))

			origTimeout := InstalledCheckTimeout
			InstalledCheckTimeout = func(int) time.Duration { return 150 * time.Millisecond }
			DeferCleanup(func() { InstalledCheckTimeout = origTimeout })

			installer := &PluginBasedInstaller{
				method:          "apt",
				pluginBootstrap: pb,
				ctx:             context.Background(),
			}

			start := time.Now()
			_, err = installer.MissingPackages("jq")
			elapsed := time.Since(start)
			Expect(errors.Is(err, ErrInstalledCheckTimeout)).To(BeTrue(), "expected ErrInstalledCheckTimeout, got %v", err)
			Expect(err.Error()).To(And(ContainSubstring("package-manager-apt"), ContainSubstring("150ms")))
			// SDK WaitDelay is 2s, so even with the background sleep holding
			// stdout/stderr open, cleanup must finish well before the 60s sleep.
			Expect(elapsed).To(BeNumerically("<", 10*time.Second))
			Expect(UnansweredPlugins()).To(Equal([]string{"package-manager-apt"}))

			// Second check on the same plugin returns immediately without waiting again.
			secondStart := time.Now()
			_, secondErr := installer.IsInstalledItem("jq", map[string]any{"packages": []string{"jq"}})
			Expect(errors.Is(secondErr, ErrInstalledCheckTimeout)).To(BeTrue())
			Expect(secondErr.Error()).To(ContainSubstring("package-manager-apt"))
			Expect(time.Since(secondStart)).To(BeNumerically("<", 100*time.Millisecond))
		})

		It("gives up on a single package query, so recording an installed version cannot hang", func() {
			origTimeout := InstalledCheckTimeout
			InstalledCheckTimeout = func(int) time.Duration { return 50 * time.Millisecond }
			DeferCleanup(func() { InstalledCheckTimeout = origTimeout })
			calls := 0
			previous := providerRequestRunnerForTesting
			DeferCleanup(func() { providerRequestRunnerForTesting = previous })
			providerRequestRunnerForTesting = func(ctx context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
				calls++
				select {
				case <-ctx.Done():
					return sdk.Response{}, ctx.Err()
				case <-time.After(5 * time.Second):
					return sdk.Response{}, errors.New("the query had no limit")
				}
			}

			for range 2 {
				_, err := QueryPackageResult(context.Background(), "apt", sdk.CommandIsInstalled, "jq")
				Expect(err).To(MatchError(ErrInstalledCheckTimeout))
			}
			Expect(calls).To(Equal(1))
			Expect(UnansweredPlugins()).To(Equal([]string{"package-manager-apt"}))
		})

		It("returns parent context cancellation or expiration without recording the plugin as unanswered", func() {
			origTimeout := InstalledCheckTimeout
			InstalledCheckTimeout = func(int) time.Duration { return 5 * time.Second }
			DeferCleanup(func() { InstalledCheckTimeout = origTimeout })

			cancelCtx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			err := RunInstalledCheck(cancelCtx, "package-manager-apt", 1, func(queryCtx context.Context) error {
				<-queryCtx.Done()
				return queryCtx.Err()
			})
			Expect(errors.Is(err, context.Canceled)).To(BeTrue(), "expected context.Canceled, got %v", err)
			Expect(errors.Is(err, ErrInstalledCheckTimeout)).To(BeFalse())
			Expect(UnansweredPlugins()).To(BeEmpty())

			deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer deadlineCancel()
			err = RunInstalledCheck(deadlineCtx, "package-manager-dnf", 1, func(queryCtx context.Context) error {
				<-queryCtx.Done()
				return queryCtx.Err()
			})
			Expect(errors.Is(err, context.DeadlineExceeded)).To(BeTrue(), "expected context.DeadlineExceeded, got %v", err)
			Expect(errors.Is(err, ErrInstalledCheckTimeout)).To(BeFalse())
			Expect(UnansweredPlugins()).To(BeEmpty())
		})
	})

	Describe("missing provider plugin before pre-install hooks (#934)", func() {
		It("fails before pre-install hooks run when the provider plugin is missing and downloads are disabled", func() {
			viper.Reset()
			DeferCleanup(viper.Reset)
			home := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			for _, key := range []string{"DATA", "CONFIG", "CACHE", "STATE"} {
				GinkgoT().Setenv("DEVEX_"+key+"_DIR", filepath.Join(home, strings.ToLower(key)))
			}
			Expect(os.MkdirAll(sdk.PathsForHome(home).Plugins(), 0o750)).To(Succeed())

			pb, err := bootstrap.NewPluginBootstrap(true)
			Expect(err).NotTo(HaveOccurred())
			Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())
			DeferCleanup(UsePluginBootstrap(pb))

			marker := filepath.Join(GinkgoT().TempDir(), "pre-hook-ran")
			app := types.CrossPlatformApp{
				Name: "ripgrep",
				Hooks: types.Hooks{
					PreInstall: []types.InstallCommand{{Scope: "user", Shell: "echo ran > " + marker}},
				},
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"ripgrep"}},
				}},
			}

			err = InstallCrossPlatformApp(context.Background(), app, config.CrossPlatformSettings{HomeDir: home}, nil)
			Expect(err).To(MatchError(And(
				ContainSubstring("package-manager-apt"),
				ContainSubstring("not installed"),
			)))
			Expect(marker).NotTo(BeAnExistingFile())

			By("refusing a plugin the configuration disabled")
			pb.SetPluginSettings(map[string]map[string]any{"package-manager-apt": {"enabled": false}})
			err = InstallCrossPlatformApp(context.Background(), app, config.CrossPlatformSettings{HomeDir: home}, nil)
			Expect(err).To(MatchError(ContainSubstring("plugin package-manager-apt is disabled")))
			Expect(marker).NotTo(BeAnExistingFile())
		})
	})
})
