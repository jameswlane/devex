package security

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

type scoopPolicyAdapter struct {
	store   *pluginschema.Store
	manager *sdk.ExecutableManager
}

func (a *scoopPolicyAdapter) Load(ctx context.Context, plugin string) (*pluginschema.Doc, error) {
	return a.store.Load(ctx, plugin)
}

func (a *scoopPolicyAdapter) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	return a.manager.ListPluginsWithContext(ctx)
}

func (a *scoopPolicyAdapter) RunInstalledPlugin(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return a.manager.Run(ctx, name, req, opts)
}

func (a *scoopPolicyAdapter) DescribePlugin(ctx context.Context, plugin string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Description, error) {
	return a.manager.DescribePluginWithOptions(ctx, plugin, req, opts)
}

var _ = Describe("Scoop source policy and README config validation (#113)", Ordered, func() {
	var (
		adapter     *scoopPolicyAdapter
		emptyPath   string
		fakeBinDir  string
		scoopPkgDir string
	)

	BeforeAll(func() {
		buildRoot, err := os.MkdirTemp("", "devex-scoop-policy-*")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = os.RemoveAll(buildRoot) })

		pluginDir := filepath.Join(buildRoot, "plugins")
		fakeBinDir = filepath.Join(buildRoot, "fakebin")
		emptyPath = filepath.Join(buildRoot, "empty-path")
		for _, dir := range []string{pluginDir, fakeBinDir, emptyPath} {
			Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		}

		binName := "devex-plugin-package-manager-scoop"
		fakeName := "scoop"
		if runtime.GOOS == "windows" {
			binName += ".exe"
			fakeName += ".exe"
		}
		scoopPkgDir, err = filepath.Abs(filepath.Join("..", "..", "..", "..", "packages", "package-manager-scoop"))
		Expect(err).NotTo(HaveOccurred())

		buildPlugin := exec.Command("go", "build", "-o", filepath.Join(pluginDir, binName), ".")
		buildPlugin.Dir = scoopPkgDir
		out, err := buildPlugin.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "build package-manager-scoop: %s", string(out))

		buildFake := exec.Command("go", "build", "-o", filepath.Join(fakeBinDir, fakeName), "./testdata/fakescoop")
		buildFake.Dir = scoopPkgDir
		out, err = buildFake.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), "build fakescoop: %s", string(out))

		manager := sdk.NewExecutableManager(pluginDir)
		Expect(manager.DiscoverPluginsWithContext(context.Background())).To(Succeed())

		adapter = &scoopPolicyAdapter{
			manager: manager,
		}
	})

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		adapter.store = pluginschema.NewStore(home, adapter)
		SetSchemaLoader(adapter)
		DeferCleanup(func() { SetSchemaLoader(nil) })
	})

	It("refuses explicit and built-in bucket URLs denied by organization policy", func() {
		ctx := context.Background()
		opts := sdk.PluginRunOptions{Env: []string{"PATH=" + emptyPath}}

		explicitSettings := map[string]any{
			"buckets": []any{map[string]any{
				"name": "custom",
				"url":  "https://evil.example/scoop-custom",
			}},
		}
		denyExplicit := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
		Expect(denyExplicit.CheckPluginSettings(ctx, "package-manager-scoop", explicitSettings)).To(MatchError(And(
			ContainSubstring("sources.deny"),
			ContainSubstring("https://evil.example/scoop-custom"),
		)))

		rawSettings, err := json.Marshal(explicitSettings)
		Expect(err).NotTo(HaveOccurred())
		rawItem, err := json.Marshal(map[string]any{"id": "tool", "packages": []string{"custom/tool"}})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.Request{
			APIVersion: sdk.APIVersion,
			Command:    sdk.CommandInstall,
			Settings:   rawSettings,
			Items:      []json.RawMessage{rawItem},
		}
		Expect(denyExplicit.CheckRequestDownloads(ctx, adapter, "package-manager-scoop", req, opts)).To(MatchError(And(
			ContainSubstring("sources.deny"),
			ContainSubstring("https://evil.example/scoop-custom"),
		)))

		builtinSettings, err := json.Marshal(map[string]any{
			"buckets": []any{map[string]any{"name": "extras"}},
		})
		Expect(err).NotTo(HaveOccurred())
		builtinItem, err := json.Marshal(map[string]any{"id": "lazygit", "packages": []string{"extras/lazygit"}})
		Expect(err).NotTo(HaveOccurred())
		builtinReq := sdk.Request{
			APIVersion: sdk.APIVersion,
			Command:    sdk.CommandEnsureInstalled,
			Settings:   builtinSettings,
			Items:      []json.RawMessage{builtinItem},
		}
		denyBuiltin := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://github.com/ScoopInstaller/Extras"}}}
		Expect(denyBuiltin.CheckRequestDownloads(ctx, adapter, "package-manager-scoop", builtinReq, opts)).To(MatchError(And(
			ContainSubstring("sources.deny"),
			ContainSubstring("https://github.com/ScoopInstaller/Extras"),
		)))

		allowOther := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://internal.corp.example/"}}}
		Expect(allowOther.CheckRequestDownloads(ctx, adapter, "package-manager-scoop", builtinReq, opts)).To(MatchError(And(
			ContainSubstring("sources.allow"),
			ContainSubstring("https://github.com/ScoopInstaller/Extras"),
		)))

		allowBuiltin := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://github.com/ScoopInstaller/"}}}
		Expect(allowBuiltin.CheckRequestDownloads(ctx, adapter, "package-manager-scoop", builtinReq, opts)).To(Succeed())
	})

	It("refuses an already-present denied bucket for install, update, and upgrade", func() {
		ctx := context.Background()
		stateDir := GinkgoT().TempDir()
		exportPayload, err := json.Marshal(map[string]any{
			"buckets": []map[string]any{
				{"Name": "main", "Source": "https://github.com/ScoopInstaller/Main"},
				{"Name": "hand", "Source": "https://denied.example/scoop-hand"},
			},
			"apps": []map[string]any{
				{"Name": "jq", "Version": "1.7.1", "Source": "main", "Info": ""},
			},
		})
		Expect(err).NotTo(HaveOccurred())

		script, err := json.Marshal([]map[string]any{{
			"args":      []string{"export"},
			"exit_code": 0,
			"stdout":    string(exportPayload) + "\n",
		}})
		Expect(err).NotTo(HaveOccurred())

		root, err := os.OpenRoot(stateDir)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = root.Close() }()
		Expect(root.WriteFile("script.json", script, 0o600)).To(Succeed())

		opts := sdk.PluginRunOptions{
			Env: []string{
				"PATH=" + fakeBinDir,
				"DEVEX_FAKE_SCOOP_DIR=" + stateDir,
			},
		}
		denyHand := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://denied.example/"}}}

		handItem, err := json.Marshal(map[string]any{"id": "tool", "packages": []string{"hand/tool"}})
		Expect(err).NotTo(HaveOccurred())
		jqItem, err := json.Marshal(map[string]any{"id": "jq", "packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())

		if runtime.GOOS == "windows" && sdk.NewPrivilegeResolver().Elevated {
			// An elevated Windows runner refuses user-scope scoop export; describe
			// falls back to main's known URL so policy still refuses denied sources.
			denyMain := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://github.com/ScoopInstaller/Main"}}}
			for name, req := range map[string]sdk.Request{
				"install": {APIVersion: sdk.APIVersion, Command: sdk.CommandInstall, Items: []json.RawMessage{jqItem}},
				"update":  {APIVersion: sdk.APIVersion, Command: "update"},
				"upgrade": {APIVersion: sdk.APIVersion, Command: sdk.CommandUpgrade, Items: []json.RawMessage{jqItem}},
			} {
				Expect(denyMain.CheckRequestDownloads(ctx, adapter, "package-manager-scoop", req, opts)).To(MatchError(And(
					ContainSubstring("sources.deny"),
					ContainSubstring("https://github.com/ScoopInstaller/Main"),
				)), name)
			}
			return
		}

		for name, req := range map[string]sdk.Request{
			"install": {APIVersion: sdk.APIVersion, Command: sdk.CommandInstall, Items: []json.RawMessage{handItem}},
			"update":  {APIVersion: sdk.APIVersion, Command: "update"},
			"upgrade": {APIVersion: sdk.APIVersion, Command: sdk.CommandUpgrade, Items: []json.RawMessage{jqItem}},
		} {
			Expect(denyHand.CheckRequestDownloads(ctx, adapter, "package-manager-scoop", req, opts)).To(MatchError(And(
				ContainSubstring("sources.deny"),
				ContainSubstring("https://denied.example/scoop-hand"),
			)), name)
		}
	})

	It("validates the Scoop README application and plugin settings examples against the real schema", func() {
		ctx := context.Background()
		doc, err := adapter.Load(ctx, "package-manager-scoop")
		Expect(err).NotTo(HaveOccurred())

		rawReadme, err := fs.ReadFile(os.DirFS(scoopPkgDir), "README.md")
		Expect(err).NotTo(HaveOccurred())

		var yamlBlocks []string
		var current []string
		inYAML := false
		for _, line := range strings.Split(string(rawReadme), "\n") {
			trimmed := strings.TrimSpace(line)
			if !inYAML && trimmed == "```yaml" {
				inYAML = true
				current = nil
				continue
			}
			if inYAML && trimmed == "```" {
				yamlBlocks = append(yamlBlocks, strings.Join(current, "\n"))
				inYAML = false
				continue
			}
			if inYAML {
				current = append(current, line)
			}
		}

		checkedSettings, checkedApp := 0, 0
		for _, block := range yamlBlocks {
			var parsed map[string]any
			Expect(yaml.Unmarshal([]byte(block), &parsed)).To(Succeed())
			if pluginsMap, ok := parsed["plugins"].(map[string]any); ok {
				if scoopSettings, ok := pluginsMap["package-manager-scoop"].(map[string]any); ok {
					Expect(pluginschema.ValidateShape(doc.Settings, scoopSettings)).To(BeEmpty())
					checkedSettings++
				}
			}
			if _, ok := parsed["install"]; ok {
				var app types.CrossPlatformApp
				Expect(yaml.Unmarshal([]byte(block), &app)).To(Succeed())
				Expect(app.Name).NotTo(BeEmpty())
				Expect(app.Description).NotTo(BeEmpty())
				Expect(app.Install).NotTo(BeEmpty())
				for _, opt := range app.Install {
					if opt.Provider == "scoop" {
						Expect(pluginschema.Validate(doc.Item, opt.Config)).To(BeEmpty())
						checkedApp++
					}
				}
			}
		}
		Expect(checkedSettings).To(BeNumerically(">=", 2))
		Expect(checkedApp).To(Equal(1))
	})
})
