package agentapi_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Application lookup by kebab-case name", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		settings = config.CrossPlatformSettings{
			HomeDir: GinkgoT().TempDir(),
			ApplicationOverrides: []types.CrossPlatformApp{
				{Name: "Claude Code", Install: []types.InstallOption{{Provider: "curlpipe", Platforms: []string{"linux"}, Config: map[string]any{"options": map[string]any{"url": "https://claude.ai/install.sh"}}}}},
				{Name: "Codex CLI", Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"codex"}}}}},
				{Name: "Node.js", Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "24"}}}}}},
			},
		}
	})

	It("turns names into catalog file names", func() {
		Expect(types.AppSlug("Claude Code")).To(Equal("claude-code"))
		Expect(types.AppSlug(" GitHub Copilot CLI ")).To(Equal("github-copilot-cli"))
		Expect(types.AppSlug("Node.js")).To(Equal("node-js"))
		Expect(types.AppSlug("--")).To(BeEmpty())
	})

	It("resolves kebab-case names alongside exact names and install commands", func() {
		apps, err := agentapi.ResolveAppsByName(settings, []string{"claude-code", "Codex-CLI", "node-js", "codex"})
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(apps))
		for _, app := range apps {
			names = append(names, app.Name)
		}
		Expect(names).To(Equal([]string{"Claude Code", "Codex CLI", "Node.js"}))
	})

	It("matches kebab-case only against catalog names, not install commands", func() {
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, types.CrossPlatformApp{
			Name: "Google Chrome", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"google-chrome-stable"}}}},
		})
		_, err := agentapi.ResolveAppsByName(settings, []string{"google chrome stable"})
		Expect(err).To(MatchError(ContainSubstring("applications not found: google chrome stable")))
		apps, err := agentapi.ResolveAppsByName(settings, []string{"google-chrome"})
		Expect(err).NotTo(HaveOccurred())
		Expect(apps[0].Name).To(Equal("Google Chrome"))
	})

	It("still reports names that match nothing", func() {
		_, err := agentapi.ResolveAppsByName(settings, []string{"claude"})
		Expect(err).To(MatchError(ContainSubstring("applications not found: claude")))
	})

	It("maps a kebab-case name to its catalog name", func() {
		Expect(settings.CanonicalAppName("claude-code")).To(Equal("Claude Code"))
		Expect(settings.CanonicalAppName("unknown-app")).To(Equal("unknown-app"))
	})
})
