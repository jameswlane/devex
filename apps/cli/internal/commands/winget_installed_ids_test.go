package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// listedInstaller answers installed checks for the commands it holds.
type listedInstaller struct {
	types.BaseInstaller
	asked  []string
	listed map[string]bool
	failed map[string]error
}

func (l *listedInstaller) IsInstalled(command string) (bool, error) {
	l.asked = append(l.asked, command)
	return l.listed[command], l.failed[command]
}

var _ = Describe("Chrome under the ID winget gives Google's own installer (#1499)", func() {
	const (
		fromWinget = "winget install '--scope=machine' 'Google.Chrome'"
		fromGoogle = "winget install 'Google.Chrome.EXE'"
	)
	var chrome types.CrossPlatformApp

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "browsers", "google-chrome.yaml"))
		Expect(err).NotTo(HaveOccurred())
		chrome = types.CrossPlatformApp{}
		Expect(yaml.Unmarshal(data, &chrome)).To(Succeed())
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
		chrome, err = chrome.WithChannel("winget")
		Expect(err).NotTo(HaveOccurred())
	})

	It("keeps a winget receipt for status, upgrade and removal after the vendor becomes default (#1760)", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		repo := mocks.NewMockRepository()
		catalog := chrome
		catalog.SelectedOptionID = ""
		Expect(catalog.SelectedChannel()).To(Equal("vendor"))
		settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{catalog}}
		Expect(repo.SaveApp(chrome.ToLegacyAppConfig())).To(Succeed())
		Expect(repo.Set(inventory.ReceiptKey(chrome.Name), `{"manager":"winget","channel":"winget","packages":["Google.Chrome"]}`)).To(Succeed())

		result, err := agentapi.Status(context.Background(), settings, repo, agentapi.StatusRequest{Names: []string{chrome.Name}}, func(_ context.Context, app types.AppConfig) (bool, error) {
			Expect(app.InstallMethod).To(Equal("winget"))
			return true, nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(HaveExactElements(HaveField("Channel", "winget")))

		saved, err := channels.InstalledDefinition(repo, catalog)
		Expect(err).NotTo(HaveOccurred())
		ops, skipped, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{currentDownloadPin(catalog, saved)})
		Expect(failures).To(BeEmpty())
		Expect(skipped).To(BeEmpty())
		Expect(ops).To(HaveLen(1))
		Expect(ops[0].manager).To(Equal("winget"))
		Expect(ops[0].packages).To(Equal([]string{"Google.Chrome"}))
		Expect(ops[0].scope).To(Equal("machine"))
		removal, err := resolveUninstallApp(repo, settings, chrome.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(removal.InstallMethod).To(Equal("winget"))
		Expect(newRemovalTarget(context.Background(), removal).packages).To(Equal([]string{"Google.Chrome"}))
	})

	DescribeTable("is reported by status", func(listed map[string]bool, want bool, asked ...string) {
		installer := &listedInstaller{listed: listed}
		Expect(packagesOrCopyInstalled(context.Background(), installer, chrome.ToLegacyAppConfig())).To(Equal(want))
		Expect(installer.asked).To(Equal(asked))
	},
		Entry("from winget", map[string]bool{fromWinget: true}, true, fromWinget),
		Entry("from Google's installer", map[string]bool{fromGoogle: true}, true, fromWinget, fromGoogle),
		Entry("neither", nil, false, fromWinget, fromGoogle),
	)

	It("limits only the primary ID to the declared scope (#1619)", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"winget": {
			Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}},
		}}))
		original := nativeInstaller
		DeferCleanup(func() { nativeInstaller = original })
		var scopes []string
		nativeInstaller = func(ctx context.Context, _ string) types.BaseInstaller {
			scopes = append(scopes, installers.ItemScopeForTesting(ctx))
			return &listedInstaller{listed: map[string]bool{fromGoogle: true}}
		}
		app := chrome.ToLegacyAppConfig()
		app.InstallScope = "system"
		Expect(probeAppInstalled(context.Background(), app)).To(BeTrue())
		Expect(scopes).To(Equal([]string{"system", ""}))
	})

	It("is not reported absent when a check fails", func() {
		failure := errors.New("winget exit 1")
		for _, command := range []string{fromWinget, fromGoogle} {
			_, err := packagesOrCopyInstalled(context.Background(), &listedInstaller{failed: map[string]error{command: failure}}, chrome.ToLegacyAppConfig())
			Expect(err).To(MatchError(failure))
		}
	})

	It("is never installed, upgraded or uninstalled by that ID", func() {
		install, err := chrome.SelectedOption().ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(install).To(Equal(types.PackageInstallRequest{Packages: []string{"Google.Chrome"}, Options: []string{"--scope=machine"}}))
		Expect(chrome.SelectedOption().UsesStructuredItem(nil)).To(BeFalse(), "a whole catalog item would reach the plugin")

		upgrades, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{chrome})
		Expect(failures).To(BeEmpty())
		Expect(upgrades).To(HaveLen(1))
		Expect(upgrades[0].packages).To(Equal([]string{"Google.Chrome"}))
		Expect(upgrades[0].items).To(BeEmpty())

		removal := newRemovalTarget(context.Background(), chrome.ToLegacyAppConfig())
		Expect(removal.structured).To(BeFalse())
		Expect(removal.packages).To(Equal([]string{"Google.Chrome"}))
		Expect(removal.command).NotTo(ContainSubstring("Google.Chrome.EXE"))
	})
})
