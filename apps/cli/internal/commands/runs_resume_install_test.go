package commands

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// These run a real devex install and then a real resume. A run recorded by hand
// misses whatever the install changes before it takes the fingerprint.
var _ = Describe("Resuming a failed devex install (#1420)", func() {
	var (
		settings  config.CrossPlatformSettings
		failing   bool
		installed []string
	)
	script := func(id, command string) types.InstallOption {
		return types.InstallOption{ID: id, Provider: "script", Config: map[string]any{"options": map[string]any{"command": command}}}
	}
	app := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Description: name, Category: "Tools", Install: []types.InstallOption{
			script("first", name+"-first"), script("second", name+"-second"),
		}}
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "runs.db"))
		viper.Set("non-interactive", true)

		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = oldPrepare, oldInstall })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		failing, installed = true, nil
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			if failing {
				return errors.New("no network")
			}
			installed = append(installed, app.Name+":"+app.SelectedChannel())
			return nil
		}
		settings = config.CrossPlatformSettings{Catalog: &catalog.Result{Apps: []types.CrossPlatformApp{app("one"), app("two")}, Source: "registry"}}
	})

	lastRun := func() state.TemplateRun {
		GinkgoHelper()
		store, err := openTemplateStateStore()
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		runs, err := store.ListRuns(context.Background(), state.RunFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(HaveLen(1))
		return runs[0]
	}
	failInstall := func(names []string, channel string, verbose bool) string {
		GinkgoHelper()
		err := executeInstallWithOutputAndChannel(context.Background(), names, nil, channel, verbose, false, mocks.NewMockRepository(), settings, io.Discard, nil)
		Expect(err).To(MatchError(ContainSubstring("no network")))
		failing = false
		// The next command reads the catalog from the cache this one filled.
		cached := *settings.Catalog
		cached.Source, cached.Age = "cache", time.Minute
		settings.Catalog = &cached
		return lastRun().ID
	}
	resume := func(run string) error {
		cmd := newRunsResumeCmd(mocks.NewMockRepository(), settings, nil)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs([]string{run})
		return cmd.Execute()
	}

	DescribeTable("retries it with the same configuration",
		func(configured map[string]any, names []string, channel string, verbose bool, want ...string) {
			for key, value := range configured {
				viper.Set(key, value)
			}
			Expect(resume(failInstall(names, channel, verbose))).To(Succeed())
			Expect(installed).To(Equal(want))
		},
		Entry("named apps", nil, []string{"one", "two"}, "", false, "one:first", "two:first"),
		Entry("with --verbose", nil, []string{"one"}, "", true, "one:first"),
		Entry("with --channel", nil, []string{"one"}, "second", false, "one:second"),
		Entry("with a channel from channels:", map[string]any{"channels": map[string]any{"one": "second"}}, []string{"one", "two"}, "", false, "one:second", "two:first"),
		Entry("with an applications: list", map[string]any{"applications": []any{"two"}}, nil, "", false, "two:first"),
		Entry("with an app defined in applications:", map[string]any{"applications": []any{map[string]any{
			"name": "own", "description": "own", "category": "Tools",
			"install": []any{map[string]any{"id": "mine", "provider": "script", "script": map[string]any{"options": map[string]any{"command": "own"}}}},
		}}}, nil, "", false, "own:mine"),
	)

	It("retries a confirmed plan", func() {
		snapshot, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"one"}, Channel: "second"}, currentExecutionPolicy(), currentExecutionTrust())
		Expect(err).NotTo(HaveOccurred())
		Expect(executeSnapshotObserved(context.Background(), io.Discard, io.Discard, snapshot, mocks.NewMockRepository(), nil, nil)).To(MatchError(ContainSubstring("no network")))
		failing = false
		Expect(resume(lastRun().ID)).To(Succeed())
		Expect(installed).To(Equal([]string{"one:second"}))
	})

	It("resumes when the registry has a new app since", func() {
		viper.Set("applications", []any{"one"})
		run := failInstall(nil, "", false)
		settings.Catalog.Apps = append(settings.Catalog.Apps, app("three"))
		Expect(resume(run)).To(Succeed())
		Expect(installed).To(Equal([]string{"one:first"}))
	})

	DescribeTable("refuses a changed configuration",
		func(change func(), message string) {
			viper.Set("applications", []any{"one"})
			run := failInstall(nil, "", false)
			change()
			Expect(resume(run)).To(MatchError(ContainSubstring(message)))
			Expect(installed).To(BeEmpty())
		},
		Entry("another definition of the app", func() { settings.Catalog.Apps[0].Install[0] = script("first", "changed") }, "fingerprint differs"),
		Entry("another channel for the app", func() { viper.Set("channels", map[string]any{"one": "second"}) }, "fingerprint differs"),
		Entry("another stack", func() { viper.Set("stack", map[string]any{"default": []any{"script"}}) }, "fingerprint differs"),
		Entry("another applications: list", func() { viper.Set("applications", []any{"one", "two"}) }, "fingerprint differs"),
		Entry("another setting", func() { settings.DebugMode = true }, "fingerprint differs"),
		Entry("another DEVEX_CHANNEL", func() { viper.Set("channel", "second") }, `didn't use install channel "second"`),
	)
})
