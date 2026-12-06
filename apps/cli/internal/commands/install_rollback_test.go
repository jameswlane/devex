package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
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

	It("prepares APT sources before installing each application in a rollback batch", func() {
		oldPrepare, oldAptSources, oldInstall := prepareApplicationInstallers, prepareAptSources, installApplication
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, prepareAptSources, installApplication = oldPrepare, oldAptSources, oldInstall
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }

		var events []string
		prepareAptSources = func(_ context.Context, app types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) error {
			events = append(events, "apt-sources:"+app.Name)
			return nil
		}
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			events = append(events, "install:"+app.Name)
			return nil
		}

		apps := []types.CrossPlatformApp{{
			Name: "Cursor",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"cursor"},
					"options": map[string]any{
						"apt_sources": []types.AptSource{{
							KeyName:    "/etc/apt/keyrings/cursor.gpg",
							SourceName: "/etc/apt/sources.list.d/cursor.list",
							SourceRepo: "deb [arch=amd64,arm64 signed-by=/etc/apt/keyrings/cursor.gpg] https://downloads.cursor.com/aptrepo stable main",
						}},
					},
				},
			}},
		}}
		var output bytes.Buffer
		repo := mocks.NewMockRepository()
		Expect(runRollbackBatch(context.Background(), &output, apps, repo, config.CrossPlatformSettings{ApplicationOverrides: apps}, nil)).To(Succeed())
		Expect(events).To(Equal([]string{"apt-sources:Cursor", "install:Cursor"}))

		// A source preparation failure aborts before installApplication runs.
		events = nil
		sourceErr := errors.New("prepare APT sources failed")
		prepareAptSources = func(context.Context, types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) error {
			events = append(events, "apt-sources:fail")
			return sourceErr
		}
		err := runRollbackBatch(context.Background(), &output, apps, repo, config.CrossPlatformSettings{ApplicationOverrides: apps}, nil)
		Expect(errors.Is(err, sourceErr)).To(BeTrue())
		Expect(events).To(Equal([]string{"apt-sources:fail"}))
	})

	It("rolls back a succeeded structured APT install when a later app in the batch fails", func() {
		if runtime.GOOS == "windows" {
			Skip("uses POSIX dpkg-query stub")
		}
		oldPrepare, oldAptSources, oldInstall, oldRollbackInstaller := prepareApplicationInstallers, prepareAptSources, installApplication, getBatchRollbackInstaller
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, prepareAptSources, installApplication, getBatchRollbackInstaller = oldPrepare, oldAptSources, oldInstall, oldRollbackInstaller
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))

		binDir := GinkgoT().TempDir()
		dpkgStub := filepath.Join(binDir, "dpkg-query")
		Expect(os.WriteFile(dpkgStub, []byte("#!/bin/sh\nexit 1\n"), 0o755)).To(Succeed()) //nolint:gosec // test executable
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		prepareAptSources = func(context.Context, types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) error {
			return nil
		}
		recorder := &recordingRollbackInstaller{}
		getBatchRollbackInstaller = func(_ context.Context, method string) types.BaseInstaller {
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
					Provider: "apt",
					Config:   map[string]any{"packages": []string{"jq"}},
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
		Expect(recorder.uninstalled).To(Equal([]string{"jq"}))
		Expect(output.String()).To(ContainSubstring("rollback app-0: completed"))
		Expect(output.String()).NotTo(ContainSubstring("rollback app-0: manual"))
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
