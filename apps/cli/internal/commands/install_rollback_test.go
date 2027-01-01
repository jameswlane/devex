package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type failingRegistrationRepository struct{ types.Repository }

func (f failingRegistrationRepository) Set(string, string) error {
	return errors.New("tracking failure")
}

type recordingRollbackInstaller struct {
	uninstalled []string
}

func (r *recordingRollbackInstaller) Install(string, types.Repository) error { return nil }
func (r *recordingRollbackInstaller) Uninstall(command string, _ types.Repository) error {
	r.uninstalled = append(r.uninstalled, command)
	return nil
}
func (r *recordingRollbackInstaller) IsInstalled(string) (bool, error) { return false, nil }

var _ = Describe("Rollback application batches", func() {
	BeforeEach(func() { DeferCleanup(tui.SetDesktopStateForTesting(dockerdesktop.Ready)) })

	DescribeTable("retains normal registration and stops on failure", func(fail bool) {
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication = oldPrepare, oldInstall
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		original := errors.New("batch install failure")
		var calls []string
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			calls = append(calls, app.Name)
			if fail && app.Name == "second" {
				return original
			}
			return nil
		}
		apps := make([]types.CrossPlatformApp, 0, 3)
		for _, name := range []string{"first", "second", "third"} {
			apps = append(apps, types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: "docker", Config: map[string]any{"packages": []string{name}}}}})
		}
		settings := config.CrossPlatformSettings{ApplicationOverrides: apps}
		var output bytes.Buffer
		repo := mocks.NewMockRepository()
		err := runRollbackBatch(context.Background(), &output, apps, repo, settings, nil)
		if !fail {
			Expect(err).NotTo(HaveOccurred())
			Expect(calls).To(Equal([]string{"first", "second", "third"}))
			app, err := repo.GetApp("first")
			Expect(err).NotTo(HaveOccurred())
			Expect(app).NotTo(BeNil())
			definition, err := repo.Get("installed-app-definition:first")
			Expect(err).NotTo(HaveOccurred())
			Expect(definition).To(ContainSubstring("first"))
			receipt, err := repo.Get(inventory.ReceiptKey("first"))
			Expect(err).NotTo(HaveOccurred())
			Expect(receipt).To(SatisfyAll(ContainSubstring(`"manager":"docker"`), ContainSubstring(`"managed_by":"devex"`), ContainSubstring(`"machine_id"`)))
			return
		}
		Expect(errors.Is(err, original)).To(BeTrue())
		Expect(calls).To(Equal([]string{"first", "second"}))
		Expect(output.String()).To(ContainSubstring("manual"))
		Expect(output.String()).To(ContainSubstring("Lifecycle run:"))
	}, Entry("failure", true), Entry("success", false))
	It("records registration failures and requests compensation after package execution", func() {
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication = oldPrepare, oldInstall
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			return nil
		}
		apps := []types.CrossPlatformApp{{Name: "test", Install: []types.InstallOption{{Provider: "docker", Config: map[string]any{"packages": []string{"test"}}}}}}
		var output bytes.Buffer
		err := runRollbackBatch(context.Background(), &output, apps, failingRegistrationRepository{mocks.NewMockRepository()}, config.CrossPlatformSettings{ApplicationOverrides: apps}, nil)
		Expect(err).To(MatchError("tracking failure"))
		Expect(output.String()).To(ContainSubstring("manual"))
		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(context.Background(), state.RunFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		Expect(runs[0].Status).To(Equal(state.RunStatusFailed))
		Expect(runs[0].Error).To(Equal("tracking failure"))
	})

	It("marks an APT app with provider sources for manual rollback when a later app fails", func() {
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication = oldPrepare, oldInstall
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }

		secondErr := errors.New("second install failed")
		var events []string
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			events = append(events, "install:"+app.Name)
			if app.Name == "second" {
				return secondErr
			}
			return nil
		}

		apps := []types.CrossPlatformApp{
			{
				Name: "Cursor",
				Install: []types.InstallOption{{
					Provider: "apt",
					Config: map[string]any{
						"packages": []string{"cursor"},
						"sources": []map[string]any{{
							"name":            "cursor",
							"uri":             "https://downloads.cursor.com/aptrepo",
							"suites":          []string{"stable"},
							"components":      []string{"main"},
							"key_url":         "https://downloads.cursor.com/keys/anysphere.asc",
							"key_fingerprint": "380FF4BCDC34A4BD92A3565342A1772E62E492D6",
						}},
					},
				}},
			},
			{
				Name: "second",
				Install: []types.InstallOption{{
					Provider: "docker",
					Config:   map[string]any{"packages": []string{"second-img"}},
				}},
			},
		}
		var output bytes.Buffer
		repo := mocks.NewMockRepository()
		err := runRollbackBatch(context.Background(), &output, apps, repo, config.CrossPlatformSettings{ApplicationOverrides: apps}, nil)
		Expect(errors.Is(err, secondErr)).To(BeTrue())
		Expect(events).To(Equal([]string{"install:Cursor", "install:second"}))
		Expect(output.String()).To(ContainSubstring("rollback app-0: manual"))
	})

	It("rolls back a succeeded structured APT install when a later app in the batch fails (#1619)", func() {
		oldPrepare, oldInstall, oldRollbackInstaller := prepareApplicationInstallers, installApplication, getBatchRollbackInstaller
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, getBatchRollbackInstaller = oldPrepare, oldInstall, oldRollbackInstaller
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"apt": {
			Name:     "package-manager-apt",
			Catalog:  &sdk.CatalogPolicy{Reversible: true},
			Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}, {Name: sdk.CommandUninstall}},
		}}))

		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, method string, req sdk.Request) (sdk.Response, error) {
			Expect(method).To(Equal("apt"))
			Expect(req.Command).To(Equal(sdk.CommandIsInstalled))
			return sdk.Response{Results: []sdk.Result{{Item: "jq", Status: sdk.StatusNotInstalled}}}, nil
		}))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		recorder := &recordingRollbackInstaller{}
		getBatchRollbackInstaller = func(ctx context.Context, method string) types.BaseInstaller {
			Expect(installers.ItemScopeForTesting(ctx)).To(Equal("user"))
			if method == "apt" {
				return recorder
			}
			return nil
		}
		secondErr := errors.New("second install failed")
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			if app.Name == "second" {
				return secondErr
			}
			return nil
		}

		apps := []types.CrossPlatformApp{
			{
				Name: "jq",
				Install: []types.InstallOption{{
					Provider: "apt", Scope: "user",
					Config: map[string]any{"packages": []string{"jq"}},
				}},
			},
			{
				Name: "second",
				Install: []types.InstallOption{{
					Provider: "docker",
					Config:   map[string]any{"packages": []string{"second-img"}},
				}},
			},
		}
		var output bytes.Buffer
		repo := mocks.NewMockRepository()
		const marker = "installed-app-config:jq"
		Expect(repo.AddApp("jq")).To(Succeed())
		Expect(repo.Set(marker, "earlier.yaml")).To(Succeed())
		err := runRollbackBatch(context.Background(), &output, apps, repo, config.CrossPlatformSettings{ApplicationOverrides: apps}, nil)
		Expect(errors.Is(err, secondErr)).To(BeTrue())
		Expect(repo.Get(marker)).To(BeEmpty())
		Expect(repo.ListApps()).To(BeEmpty())
		Expect(recorder.uninstalled).To(Equal([]string{"jq"}))
		Expect(output.String()).To(ContainSubstring("rollback app-0: completed"))
		Expect(output.String()).NotTo(ContainSubstring("rollback app-0: manual"))
	})

	It("fails before pre-install hooks run under --rollback-on-failure when the provider plugin is missing (#934)", func() {
		oldPrepare := prepareApplicationInstallers
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers = oldPrepare
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)
		GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(home, "data"))
		GinkgoT().Setenv("DEVEX_CONFIG_DIR", filepath.Join(home, "config"))
		GinkgoT().Setenv("DEVEX_CACHE_DIR", filepath.Join(home, "cache"))
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "state"))
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		Expect(os.MkdirAll(sdk.PathsForHome(home).Plugins(), 0o750)).To(Succeed())

		pb, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(pb.GetManager().DiscoverPluginsWithContext(context.Background())).To(Succeed())
		DeferCleanup(installers.UsePluginBootstrap(pb))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }

		src := filepath.Join(home, "src")
		marker := filepath.Join(home, "rollback-hook-ran")
		Expect(os.WriteFile(src, []byte("hook"), 0o600)).To(Succeed())
		apps := []types.CrossPlatformApp{{
			Name: "ripgrep",
			Hooks: types.Hooks{
				PreInstall: []types.InstallCommand{{Copy: &types.CopyCommand{Source: src, Destination: marker}}},
			},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"ripgrep"}},
			}},
		}}
		var output bytes.Buffer
		err = runRollbackBatch(context.Background(), &output, apps, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: apps}, nil)
		Expect(err).To(MatchError(And(ContainSubstring("package-manager-apt"), ContainSubstring("not installed"))))
		Expect(marker).NotTo(BeAnExistingFile())
	})

})

var _ = Describe("Recorded rollback JSON", func() {
	It("emits only structured outcomes for a dry-run without executing compensation", func() {
		oldPath, oldDry := viper.Get(state.DBPathConfigKey), viper.Get("dry-run")
		DeferCleanup(func() { viper.Set(state.DBPathConfigKey, oldPath); viper.Set("dry-run", oldDry) })
		db := filepath.Join(GinkgoT().TempDir(), "state.db")
		viper.Set(state.DBPathConfigKey, db)
		viper.Set("dry-run", true)
		store, err := state.OpenBoltStore(db, 0o600)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.CreateRun(context.Background(), state.TemplateRun{ID: "json-run", TemplateID: "test", Status: state.RunStatusFailed})).To(Succeed())
		Expect(store.RecordOperation(context.Background(), state.OperationRecord{ID: "op", RunID: "json-run", TemplateID: "test", StepID: "manual", Outputs: map[string]any{"lifecycle_compensation": map[string]any{"kind": "manual", "manual": "restore service"}}})).To(Succeed())
		Expect(store.Close()).To(Succeed())
		cmd := NewRollbackCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{})
		var output bytes.Buffer
		cmd.SetOut(&output)
		cmd.SetArgs([]string{"--run", "json-run", "--format", "json"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(output.String()).To(MatchJSON(`[{"step_id":"manual","status":"manual","detail":"restore service"}]`))
	})
})
