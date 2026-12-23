package agentapi_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// forgettingRepository tracks an app for its first forgetAfter lookups, then
// forgets it, as if it were uninstalled while a plan resolves. With
// forgetAfter 0 it only counts the lookups.
type forgettingRepository struct {
	*mocks.MockRepository
	forget      string
	forgetAfter int
	lookups     int
}

func (r *forgettingRepository) GetApp(name string) (*types.AppConfig, error) {
	app, err := r.MockRepository.GetApp(name)
	if name == r.forget {
		r.lookups++
		if err == nil && r.lookups == r.forgetAfter {
			Expect(r.DeleteApp(name)).To(Succeed())
		}
	}
	return app, err
}

var _ = Describe("Plan digests", func() {
	multiOS := func(name string, deps ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:      name,
			DependsOn: deps,
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{name}}},
				{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{name}}},
				{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{name}}},
			},
		}
	}
	base := func() []types.CrossPlatformApp {
		return []types.CrossPlatformApp{
			multiOS("base"),
			multiOS("lib"),
			multiOS("app", "base", "lib"),
		}
	}
	resolve := func(apps []types.CrossPlatformApp, names []string, policy agentapi.ExecutionPolicy) agentapi.ExecutionSnapshot {
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), ApplicationOverrides: apps}
		snapshot, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: names}, policy, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.Digest).To(MatchRegexp(`^sha256:[0-9a-f]{64}$`))
		return snapshot
	}
	digest := func(apps []types.CrossPlatformApp) string {
		return resolve(apps, []string{"app"}, agentapi.ExecutionPolicy{InstallConcurrency: 1}).Digest
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		// A base or lib on the host PATH would drop that dependency (#721).
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	It("is stable for the same configuration", func() {
		Expect(digest(base())).To(Equal(digest(base())))
	})

	DescribeTable("changes whenever an executed definition changes",
		func(mutate func(app *types.CrossPlatformApp)) {
			changed := base()
			mutate(&changed[2])
			Expect(digest(changed)).NotTo(Equal(digest(base())))
		},
		Entry("a post-install hook is added", func(app *types.CrossPlatformApp) {
			app.Hooks.PostInstall = []types.InstallCommand{{Shell: "curl example.invalid | sh"}}
		}),
		Entry("the package command changes", func(app *types.CrossPlatformApp) {
			for i := range app.Install {
				app.Install[i].Config = map[string]any{"packages": []string{"app-nightly"}}
			}
		}),
		Entry("a dependency is removed", func(app *types.CrossPlatformApp) { app.DependsOn = []string{"base"} }),
		Entry("the dependency order changes", func(app *types.CrossPlatformApp) { app.DependsOn = []string{"lib", "base"} }),
	)

	It("changes when another catalog app takes over a dependency between the same roots (#810)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		bin := GinkgoT().TempDir()
		shim := "shared"
		if runtime.GOOS == "windows" {
			shim += ".cmd"
		}
		Expect(os.WriteFile(filepath.Join(bin, shim), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
		lib := multiOS("lib")
		lib.Install = append(lib.Install, types.InstallOption{ID: "alt", Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"shared"}}})
		app := multiOS("app", "shared")
		policy := agentapi.ExecutionPolicy{InstallConcurrency: 4}
		waits := resolve([]types.CrossPlatformApp{lib, app}, []string{"lib", "app"}, policy)
		owner := multiOS("owner")
		owner.Install[0].Config = map[string]any{"packages": []string{"shared"}}
		free := resolve([]types.CrossPlatformApp{lib, app, owner}, []string{"lib", "app"}, policy)
		Expect(free.Plan).To(Equal(waits.Plan))
		Expect(free.Digest).NotTo(Equal(waits.Digest))
	})

	It("runs the roots in the planned order, dependencies first", func() {
		// The missing dependency base installs first, and lib moves before
		// app, which depends on it (#721).
		confirmed := resolve(base(), []string{"app", "lib"}, agentapi.ExecutionPolicy{InstallConcurrency: 1})
		Expect(confirmed.RootNames()).To(Equal([]string{"base", "lib", "app"}))
		Expect(confirmed.RootNames()).To(Equal(confirmed.Plan.DependencyOrder))
		narrowed := resolve(base(), []string{"lib"}, agentapi.ExecutionPolicy{InstallConcurrency: 1})
		Expect(narrowed.Digest).NotTo(Equal(confirmed.Digest))
	})

	DescribeTable("binds the execution policy",
		func(policy agentapi.ExecutionPolicy) {
			confirmed := resolve(base(), []string{"app"}, agentapi.ExecutionPolicy{InstallConcurrency: 1})
			Expect(resolve(base(), []string{"app"}, policy).Digest).NotTo(Equal(confirmed.Digest))
		},
		Entry("rollback on failure", agentapi.ExecutionPolicy{InstallConcurrency: 1, RollbackOnFailure: true}),
		Entry("concurrency", agentapi.ExecutionPolicy{InstallConcurrency: 4}),
		Entry("offline", agentapi.ExecutionPolicy{InstallConcurrency: 1, Offline: true}),
		Entry("cache bypass", agentapi.ExecutionPolicy{InstallConcurrency: 1, NoCache: true}),
		Entry("plugin downloads", agentapi.ExecutionPolicy{InstallConcurrency: 1, SkipPluginDownload: true}),
	)

	It("returns the selected roots and merged settings it was computed from", func() {
		snapshot := resolve(base(), []string{"APP"}, agentapi.ExecutionPolicy{InstallConcurrency: 1})
		// Missing catalog dependencies are roots too, installed first (#721).
		roots := base()
		for i := range roots {
			// Selection records what each root's dependencies resolved to (#810).
			roots[i].DependencyApps = append([]string{}, roots[i].DependsOn...)
		}
		Expect(snapshot.Roots).To(Equal(roots))
		Expect(snapshot.Settings.GetAllApps()).To(ContainElement(base()[0]))
	})

	It("plans and executes one selection when host state changes while resolving", func() {
		// A dependency tracked for the first selection and gone for a second
		// must not leave the digested plan and the executed roots apart (#811).
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), ApplicationOverrides: base()}
		counter := &forgettingRepository{MockRepository: mocks.NewMockRepository(), forget: "base"}
		Expect(counter.AddApp("base")).To(Succeed())
		_, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}, Repo: counter})
		Expect(err).NotTo(HaveOccurred())
		Expect(counter.lookups).To(BeNumerically(">", 0))
		// base is forgotten once one whole selection has looked it up.
		repo := &forgettingRepository{MockRepository: mocks.NewMockRepository(), forget: "base", forgetAfter: counter.lookups}
		Expect(repo.AddApp("base")).To(Succeed())
		snapshot, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}, Repo: repo}, agentapi.ExecutionPolicy{InstallConcurrency: 1}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snapshot.Plan.DependencyOrder).To(Equal([]string{"lib", "app"}))
		Expect(snapshot.RootNames()).To(Equal(snapshot.Plan.DependencyOrder))
	})

	It("changes when a dependency's own definition changes", func() {
		changed := base()
		for i := range changed[0].Install {
			changed[0].Install[i].Config = map[string]any{"packages": []string{"base-other"}}
		}
		Expect(digest(changed)).NotTo(Equal(digest(base())))
	})
})

var _ = Describe("Catalog name checks", func() {
	settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
		{Name: "winonly", Install: []types.InstallOption{{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"Vendor.WinOnly"}}}}},
		{Name: "linuxonly", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"linux-pkg"}}}}},
	}}

	It("accepts names and install commands defined for any platform", func() {
		Expect(agentapi.CheckCatalogNames(settings, []string{"WinOnly", "Vendor.WinOnly", "linuxonly", "linux-pkg"})).To(Succeed())
	})

	It("names every unknown application", func() {
		err := agentapi.CheckCatalogNames(settings, []string{"winonly", "nope", "missing"})
		Expect(err).To(MatchError(ContainSubstring("nope, missing")))
	})
})
