package agentapi_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Plan digests", func() {
	base := func() []types.CrossPlatformApp {
		return []types.CrossPlatformApp{
			{Name: "base", Linux: types.OSConfig{InstallMethod: "apt", InstallCommand: "base"}, MacOS: types.OSConfig{InstallMethod: "brew", InstallCommand: "base"}, Windows: types.OSConfig{InstallMethod: "winget", InstallCommand: "base"}},
			{Name: "lib", Linux: types.OSConfig{InstallMethod: "apt", InstallCommand: "lib"}, MacOS: types.OSConfig{InstallMethod: "brew", InstallCommand: "lib"}, Windows: types.OSConfig{InstallMethod: "winget", InstallCommand: "lib"}},
			{Name: "app", Linux: types.OSConfig{InstallMethod: "apt", InstallCommand: "app", Dependencies: []string{"base", "lib"}}, MacOS: types.OSConfig{InstallMethod: "brew", InstallCommand: "app", Dependencies: []string{"base", "lib"}}, Windows: types.OSConfig{InstallMethod: "winget", InstallCommand: "app", Dependencies: []string{"base", "lib"}}},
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
		func(mutate func(app *types.OSConfig)) {
			changed := base()
			mutate(&changed[2].Linux)
			mutate(&changed[2].MacOS)
			mutate(&changed[2].Windows)
			Expect(digest(changed)).NotTo(Equal(digest(base())))
		},
		Entry("a post-install hook is added", func(c *types.OSConfig) { c.PostInstall = []types.InstallCommand{{Shell: "curl example.invalid | sh"}} }),
		Entry("the package command changes", func(c *types.OSConfig) { c.InstallCommand = "app-nightly" }),
		Entry("a dependency is removed", func(c *types.OSConfig) { c.Dependencies = []string{"base"} }),
		Entry("the dependency order changes", func(c *types.OSConfig) { c.Dependencies = []string{"lib", "base"} }),
	)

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
		Entry("APT list age", agentapi.ExecutionPolicy{InstallConcurrency: 1, AptListsMaxAge: "0s"}),
	)

	It("returns the selected roots and merged settings it was computed from", func() {
		snapshot := resolve(base(), []string{"APP"}, agentapi.ExecutionPolicy{InstallConcurrency: 1})
		// Missing catalog dependencies are roots too, installed first (#721).
		Expect(snapshot.Roots).To(Equal(base()))
		Expect(snapshot.Settings.GetAllApps()).To(ContainElement(base()[0]))
	})

	It("changes when a dependency's own definition changes", func() {
		changed := base()
		changed[0].Linux.InstallCommand = "base-other"
		changed[0].MacOS.InstallCommand = "base-other"
		changed[0].Windows.InstallCommand = "base-other"
		Expect(digest(changed)).NotTo(Equal(digest(base())))
	})
})

var _ = Describe("Catalog name checks", func() {
	settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
		{Name: "winonly", Windows: types.OSConfig{InstallMethod: "winget", InstallCommand: "Vendor.WinOnly"}},
		{Name: "linuxonly", Linux: types.OSConfig{InstallMethod: "apt", InstallCommand: "linux-pkg"}},
	}}

	It("accepts names and install commands defined for any platform", func() {
		Expect(agentapi.CheckCatalogNames(settings, []string{"WinOnly", "Vendor.WinOnly", "linuxonly", "linux-pkg"})).To(Succeed())
	})

	It("names every unknown application", func() {
		err := agentapi.CheckCatalogNames(settings, []string{"winonly", "nope", "missing"})
		Expect(err).To(MatchError(ContainSubstring("nope, missing")))
	})
})
