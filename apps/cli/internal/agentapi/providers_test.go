package agentapi_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Open provider choices (#178)", func() {
	const tool = "Search Tool"
	const sandbox = "sandbox-helper"
	const root = "editor"
	var request agentapi.PlanRequest
	var settings config.CrossPlatformSettings
	ctx := context.Background()
	app := func(name, pkg string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Role: "system-packages", Install: []types.InstallOption{
			{Provider: "apt", Platforms: []string{"linux"}, Official: true, Config: types.ProviderConfig([]string{pkg}, nil)},
			{Provider: "snap", Platforms: []string{"linux"}, Config: types.ProviderConfig([]string{pkg + "-snap"}, nil)},
			{Provider: "dnf", Platforms: []string{"fedora"}, Config: types.ProviderConfig([]string{pkg}, nil)},
		}}
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}))
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		editor := app(root, root)
		editor.DependsOn = []string{"search-bin"}
		editor.Install[0].SandboxPrerequisites = []string{sandbox}
		shell := app("other", "other")
		shell.DependsOn = []string{tool}
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{editor, shell, app(tool, "search-bin"), app(sandbox, sandbox)}}
		request = agentapi.PlanRequest{Names: []string{root, "other"}, Repo: mocks.NewMockRepository()}
	})
	selectApps := func() (agentapi.SelectionResult, []agentapi.ProviderChoice) {
		selection, err := agentapi.SelectApplicationsWithWarnings(ctx, settings, request)
		Expect(err).NotTo(HaveOccurred())
		return selection, agentapi.OpenProviderChoices(ctx, selection, request)
	}
	It("lists only added apps in plan order, with their requesters and available channels", func() {
		_, choices := selectApps()
		available := []agentapi.PlanChannel{{Name: "apt", Official: true, Default: true}, {Name: "snap"}}
		Expect(choices).To(Equal([]agentapi.ProviderChoice{
			{Name: sandbox, RequiredBy: []string{root}, Channels: available, Default: "apt"},
			{Name: tool, RequiredBy: []string{root, "other"}, Channels: available, Default: "apt"},
		}))
		request.Names = append(request.Names, tool, sandbox)
		_, choices = selectApps()
		Expect(choices).To(BeEmpty())
	})
	It("merges answers with configured channels for both kinds of prerequisite", func() {
		viper.Set("channels", map[string]string{"search-bin": "snap"})
		request.AppChannels = map[string]string{sandbox: "snap"}
		selection, choices := selectApps()
		Expect(choices).To(BeEmpty())
		Expect(selection.Apps[0].SelectedChannel()).To(Equal("snap"))
		Expect(selection.Apps[1].SelectedChannel()).To(Equal("snap"))
		Expect(viper.GetStringMapString("channels")).NotTo(HaveKey(sandbox))
	})
	DescribeTable("leaves decisions to stack", func(stack map[string]any) {
		viper.Set("stack", stack)
		request.Channel = "apt"
		selection, choices := selectApps()
		Expect(choices).To(BeEmpty())
		Expect(selection.Apps[0].SelectedChannel()).To(Equal("snap"))
	}, Entry("role", map[string]any{"system-packages": "snap"}), Entry("default", map[string]any{"default": []any{"snap"}}))
	It("skips a recorded channel and a sandbox tool on PATH", func() {
		Expect(request.Repo.Set(inventory.ReceiptKey(tool), `{"channel":"snap","manager":"snap"}`)).To(Succeed())
		executable, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		Expect(testhelper.Symlink(executable, testhelper.Executable(filepath.Clean(settings.HomeDir), sandbox))).To(Succeed())
		selection, choices := selectApps()
		Expect(choices).To(BeEmpty())
		Expect(selection.Apps[1].SelectedChannel()).To(Equal("snap"))
	})
	It("does not offer unavailable options", func() {
		for i := range settings.ApplicationOverrides {
			a := &settings.ApplicationOverrides[i]
			a.Install = append(a.Install[:1], a.Install[2])
		}
		_, choices := selectApps()
		Expect(choices).To(BeEmpty())
	})
})
