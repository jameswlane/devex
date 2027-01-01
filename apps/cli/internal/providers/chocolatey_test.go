package providers_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

const chocolatey = "package-manager-chocolatey"

type localProvider struct{ *sdk.ExecutableManager }

func (p localProvider) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	return p.ListPluginsWithContext(ctx)
}

func (p localProvider) RunInstalledPlugin(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return sdktest.RunBinary(ctx, p.InstalledPlugins(ctx)[name].Path, req, opts)
}

var _ = Describe("Chocolatey discovery and source policy", Ordered, func() {
	const (
		mirror    = "https://mirror.example.org/nuget/"
		community = "https://community.chocolatey.org/api/v2/"
	)
	var store *pluginschema.Store
	deny := security.OrgPolicy{Sources: security.PolicyRules{Deny: []string{community}}}
	private := security.OrgPolicy{Sources: security.PolicyRules{Allow: []string{mirror}}}
	public := security.OrgPolicy{Sources: security.PolicyRules{Allow: []string{community}}}

	BeforeAll(func(ctx SpecContext) {
		dir := GinkgoT().TempDir()
		packages, err := testhelper.PackagesDir()
		Expect(err).NotTo(HaveOccurred())
		build := exec.CommandContext(ctx, "go", "build", "-o", testhelper.Executable(dir, "devex-plugin-"+chocolatey), ".")
		build.Dir = filepath.Join(packages, chocolatey)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		store = pluginschema.NewStore(GinkgoT().TempDir(), localProvider{sdk.NewExecutableManager(dir)})
		_, err = store.Load(ctx, chocolatey)
		Expect(err).NotTo(HaveOccurred())
		security.SetSchemaLoader(store)
		DeferCleanup(func() { security.SetSchemaLoader(nil) })
	})

	It("dispatches Windows installs and leaves winget preferred", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		p, ok := providers.Lookup("chocolatey")
		Expect(ok).To(BeTrue())
		Expect(p.Plugin).To(Equal(chocolatey))
		Expect(p.Platforms).To(ConsistOf("windows"))
		Expect(p.Detect).To(ConsistOf("choco"))
		Expect(p.Catalog.Maintenance).To(ConsistOf("upgrade"))
		Expect(p.Catalog.UpgradeItem).To(BeTrue())
		winget, ok := providers.Lookup("winget")
		Expect(ok).To(BeTrue())
		Expect(p.Priority).To(BeNumerically(">", winget.Priority))
		Expect(p.Roles).To(Equal(winget.Roles))
		Expect(p.Catalog.SetupPlatforms).To(BeEmpty())
		Expect(filepath.WalkDir("../../config", func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			data, err := os.ReadFile(path)
			Expect(string(data)).NotTo(ContainSubstring("provider: chocolatey"), path)
			return err
		})).To(Succeed())
	})

	for _, where := range []string{"item", "settings", "flag", "options"} {
		It("checks both deny and allow for a source in "+where, func(ctx SpecContext) {
			source := map[string]string{"source": community}
			b := sdktest.NewRequest("install")
			b.Item(map[string]string{"id": "which"})
			var req sdk.Request
			switch where {
			case "item":
				req = b.Item(source).Build()
			case "settings":
				req = b.Settings(source).Build()
			case "options":
				req = b.Item(map[string]any{"options": source}).Build()
			case "flag":
				var err error
				req, err = sdk.RequestFromArgs("install", []string{"--source=" + community, "which"})
				Expect(err).NotTo(HaveOccurred())
			}
			check := func(p security.OrgPolicy) error {
				if err := p.CheckPluginSettings(ctx, chocolatey, req.Settings); err != nil {
					return err
				}
				return p.CheckPluginItems(ctx, chocolatey, req.Command, req.Items)
			}
			Expect(check(deny)).To(MatchError(ContainSubstring("community.chocolatey.org")))
			Expect(check(private)).To(MatchError(ContainSubstring("community.chocolatey.org")))
			Expect(check(public)).To(Succeed())
		})
	}
	for _, verb := range []string{"install", "ensure-installed", "upgrade", "search"} {
		It("checks the actual feed even without a source for "+verb, func(ctx SpecContext) {
			check := func(p security.OrgPolicy, source string) error {
				req := sdktest.NewRequest(verb).Item(map[string]string{"id": "which", "source": source}).Build()
				return p.CheckRequestDownloads(ctx, store, chocolatey, req, sdk.PluginRunOptions{})
			}
			for _, value := range []string{"", community} {
				Expect(check(deny, value)).To(MatchError(ContainSubstring("community.chocolatey.org")))
				Expect(check(private, value)).To(MatchError(ContainSubstring("community.chocolatey.org")))
				Expect(check(public, value)).To(Succeed())
				Expect(check(security.OrgPolicy{}, value)).To(Succeed())
			}
			Expect(check(private, mirror)).To(Succeed())
		})
	}
	It("never checks a default feed for inventory or removal", func(ctx SpecContext) {
		for _, cmd := range []string{"uninstall", "list", "is-installed"} {
			req := sdktest.NewRequest(cmd).Item(sdk.PackagesItem{ID: "which"}).Build()
			Expect(deny.CheckRequestDownloads(ctx, store, chocolatey, req, sdk.PluginRunOptions{})).To(Succeed())
		}
	})
})
