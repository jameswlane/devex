package installers

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type recordingPluginExecutor struct {
	ctx   context.Context
	name  string
	req   sdk.Request
	calls int
	resp  sdk.Response
	err   error
}

func (r *recordingPluginExecutor) RunPlugin(ctx context.Context, name string, req sdk.Request) (sdk.Response, error) {
	r.ctx, r.name, r.req = ctx, name, req
	r.calls++
	return r.resp, r.err
}

func decodePackagesItems(req sdk.Request) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(req.Items))
	for _, raw := range req.Items {
		var item sdk.PackagesItem
		Expect(json.Unmarshal(raw, &item)).To(Succeed())
		items = append(items, item)
	}
	return items
}

func itemIDs(req sdk.Request) []string {
	items := decodePackagesItems(req)
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	return ids
}

type localManifestExecutor struct{ recordingPluginExecutor }

func (*localManifestExecutor) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{
		"package-manager-local": {PluginInfo: sdk.PluginInfo{Name: "package-manager-local", APIVersion: sdk.APIVersion, Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}}},
	}
}

var _ = Describe("Plugin installation discovery", func() {
	It("never counts a package as installed when plugin information is unavailable", func() {
		DeferCleanup(SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{}))
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: &recordingPluginExecutor{}}
		present, err := installer.IsInstalled("git")
		Expect(present).To(BeFalse())
		Expect(err).To(MatchError(ContainSubstring("package-manager-apt")))
	})

	It("uses the installer executor's installed manifest to query a local plugin", func() {
		DeferCleanup(SetProviderPluginInfoForTesting(nil))
		executor := &localManifestExecutor{}
		executor.resp = sdk.Response{Results: []sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}}
		installer := &PluginBasedInstaller{method: "local", pluginBootstrap: executor}
		missing, err := installer.MissingPackages("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(missing).To(Equal([]string{"git"}))
		Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
	})

	It("forwards structured Docker Desktop cask items for install and uninstall", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "brew", pluginBootstrap: executor, ctx: context.Background()}
		providerCfg := map[string]any{"packages": []string{"docker"}, "cask": true}
		Expect(installer.InstallItem(context.Background(), "Docker", providerCfg)).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(executor.req.Items).To(HaveLen(1))
		var decoded map[string]any
		Expect(json.Unmarshal(executor.req.Items[0], &decoded)).To(Succeed())
		Expect(decoded).To(HaveKeyWithValue("id", "Docker"))
		Expect(decoded).To(HaveKeyWithValue("cask", true))
		Expect(decoded["packages"]).To(Equal([]any{"docker"}))

		_, err := installer.UninstallItem(context.Background(), "Docker", providerCfg)
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(executor.req.Items).To(HaveLen(1))
		decoded = nil
		Expect(json.Unmarshal(executor.req.Items[0], &decoded)).To(Succeed())
		Expect(decoded).To(HaveKeyWithValue("id", "Docker"))
		Expect(decoded).To(HaveKeyWithValue("cask", true))
		Expect(decoded["packages"]).To(Equal([]any{"docker"}))
	})

	It("sends an option's scope with a package install (#865)", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "pip", pluginBootstrap: executor, ctx: context.Background()}
		Expect(installer.InstallPackages(WithItemScope(context.Background(), "user"), "", []string{"tldr"}, nil)).To(Succeed())
		Expect(executor.name).To(Equal("package-manager-pip"))
		Expect(executor.req.Options.Scope).To(Equal("user"))
		Expect(itemIDs(executor.req)).To(Equal([]string{"tldr"}))
	})

	It("keeps winget catalog scope for status and removal unless a flag overrides it", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "winget", pluginBootstrap: executor, ctx: WithItemScope(context.Background(), "system")}
		for command, want := range map[string]string{"Google.Chrome": "system", "winget remove --scope=user Google.Chrome": "user"} {
			_, err := installer.IsInstalled(command)
			Expect(err).NotTo(HaveOccurred())
			Expect(executor.req.Options.Scope).To(Equal(want))
			_, err = installer.UninstallCommand(command)
			Expect(err).NotTo(HaveOccurred())
			Expect(executor.req.Options.Scope).To(Equal(want))
		}
	})
	It("asks for an installed app at the option's scope", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "flatpak", pluginBootstrap: executor, ctx: WithItemScope(context.Background(), "user")}
		_, err := installer.IsInstalledItem("Zen", map[string]any{"packages": []string{"app.zen_browser.zen"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.req.Options.Scope).To(Equal("user"))
		executor.req = sdk.Request{}
		_, err = installer.IsInstalled("app.zen_browser.zen")
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.req.Options.Scope).To(Equal("user"))
	})

	It("sends a batch install of several packages in a single plugin call", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: executor, ctx: context.Background()}

		Expect(installer.InstallPackages(context.Background(), "", []string{"git", "curl", "jq"}, nil)).To(Succeed())
		Expect(executor.calls).To(Equal(1))
		Expect(executor.name).To(Equal("package-manager-apt"))
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(itemIDs(executor.req)).To(Equal([]string{"git", "curl", "jq"}))
	})

	DescribeTable("checks requested packages and forwards the caller context", func(method string) {
		type ctxKey struct{}
		ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "caller"))
		defer cancel()
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: ctx}

		installed, err := installer.IsInstalled("sudo install -y git curl")
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(executor.name).To(Equal("package-manager-" + method))
		Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(itemIDs(executor.req)).To(Equal([]string{"git", "curl"}))
		Expect(executor.ctx.Value(ctxKey{})).To(Equal("caller"))
		_, hasDeadline := executor.ctx.Deadline()
		Expect(hasDeadline).To(BeTrue())
	}, Entry("APT", "apt"), Entry("DNF", "dnf"), Entry("YUM", "yum"))

	DescribeTable("preserves plugin discovery errors for package-specific probes",
		func(method, operation string) {
			probeErr := errors.New("plugin discovery failed")
			executor := &recordingPluginExecutor{err: probeErr}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: context.Background()}

			installed, err := installer.IsInstalled("git")
			Expect(installed).To(BeFalse())
			Expect(err).To(MatchError(ContainSubstring("installation check failed")))
			Expect(errors.Is(err, probeErr)).To(BeTrue())
			Expect(executor.req.Command).To(Equal(operation))
		},
		Entry("apt probe", "apt", "is-installed"),
		Entry("dnf probe", "dnf", "is-installed"),
		Entry("pacman probe", "pacman", "is-installed"),
		Entry("yum probe", "yum", "is-installed"),
		Entry("flatpak probe", "flatpak", "is-installed"),
		Entry("pip probe", "pip", "is-installed"),
		Entry("brew probe", "brew", "is-installed"),
		Entry("mas probe", "mas", "is-installed"),
		Entry("winget probe", "winget", "is-installed"),
		Entry("rpm probe", "rpm", "is-installed"),
	)

	It("names the absent packages via per-item results and leaves them out of the removal command", func() {
		executor := &recordingPluginExecutor{
			resp: sdk.Response{
				Results: []sdk.Result{
					{Item: "docker", Status: sdk.StatusInstalled},
					{Item: "docker-buildx", Status: sdk.StatusInstalled},
					{Item: "docker-compose", Status: sdk.StatusNotInstalled},
				},
			},
		}
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: executor, ctx: context.Background()}

		missing, err := installer.MissingPackages("apt install docker docker-buildx docker-compose")
		Expect(err).NotTo(HaveOccurred())
		Expect(missing).To(Equal([]string{"docker-compose"}))
		Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
		Expect(itemIDs(executor.req)).To(Equal([]string{"docker", "docker-buildx", "docker-compose"}))

		executor.resp = sdk.Response{}
		remaining, err := installer.WithoutPackages("apt install docker docker-buildx docker-compose", "apt install docker docker-buildx docker-compose", missing)
		Expect(err).NotTo(HaveOccurred())
		Expect(installer.Uninstall(remaining, nil)).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(itemIDs(executor.req)).To(Equal([]string{"docker", "docker-buildx"}))

		remaining, err = installer.WithoutPackages("cowsay sl figlet", "apt install 'cowsay' 'sl' 'figlet'", []string{"sl"})
		Expect(err).NotTo(HaveOccurred())
		Expect(remaining).To(Equal("apt install 'cowsay' 'figlet'"))

		remaining, err = installer.WithoutPackages("apt install docker", "apt install docker", []string{"docker"})
		Expect(err).NotTo(HaveOccurred())
		Expect(remaining).To(BeEmpty())
	})

	It("keeps a removal command that names other packages or options than the probe", func() {
		installer := &PluginBasedInstaller{method: "winget", pluginBootstrap: &recordingPluginExecutor{}, ctx: context.Background()}

		remaining, err := installer.WithoutPackages("winget uninstall One Two --scope=machine", "winget install '--scope=user' 'One' 'Two'", []string{"Two"})
		Expect(err).NotTo(HaveOccurred())
		Expect(remaining).To(Equal("winget uninstall One Two --scope=machine"))

		remaining, err = installer.WithoutPackages("winget uninstall Three Two One --scope=user", "winget install '--scope=user' 'One' 'Two' 'Three'", []string{"Two"})
		Expect(err).NotTo(HaveOccurred())
		Expect(remaining).To(Equal("winget install '--scope=user' 'Three' 'One'"))

		remaining, err = installer.WithoutPackages("winget uninstall One Two --scope=machine", "winget install '--scope=user' 'One' 'Two'", []string{"One", "Two"})
		Expect(err).NotTo(HaveOccurred())
		Expect(remaining).To(BeEmpty())
	})

	It("keeps the kind selector when it leaves out an absent zypper pattern", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "zypper", pluginBootstrap: executor, ctx: context.Background()}

		remaining, err := installer.WithoutPackages("zypper install '--type=pattern' 'one' 'two'", "zypper install '--type=pattern' 'one' 'two'", []string{"two"})
		Expect(err).NotTo(HaveOccurred())
		Expect(installer.Uninstall(remaining, nil)).To(Succeed())
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
			ID:       "one",
			Packages: []string{"one"},
			Options:  map[string]any{"type": "pattern"},
		}}))
	})

	DescribeTable("reports a package the plugin found absent as not installed, without an error",
		func(method string) {
			executor := &recordingPluginExecutor{
				resp: sdk.Response{
					Results: []sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}},
				},
			}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: context.Background()}

			installed, err := installer.IsInstalled("git")
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(BeFalse())
			Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
			Expect(itemIDs(executor.req)).To(Equal([]string{"git"}))
		},
		Entry("apt", "apt"),
		Entry("deb", "deb"),
		Entry("dnf", "dnf"),
		Entry("pacman", "pacman"),
		Entry("yum", "yum"),
		Entry("flatpak", "flatpak"),
		Entry("mise", "mise"),
		Entry("pip", "pip"),
		Entry("appimage", "appimage"),
		Entry("brew", "brew"),
		Entry("mas", "mas"),
		Entry("winget", "winget"),
		Entry("rpm", "rpm"),
	)

	It("leaves file identity resolution to the provider for probes and removal", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "rpm", pluginBootstrap: executor, ctx: context.Background()}
		file := "/tmp/tool-1.0-1.x86_64.rpm"
		_, err := installer.IsInstalled(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(itemIDs(executor.req)).To(Equal([]string{file}))
		Expect(installer.Uninstall(file, nil)).To(Succeed())
		Expect(itemIDs(executor.req)).To(Equal([]string{file}))
	})
	DescribeTable("skips the installed probe for plugins without an is-installed operation",
		func(method string) {
			DeferCleanup(SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{method: {}}))
			probeErr := errors.New("offline list failure")
			executor := &recordingPluginExecutor{err: probeErr}
			installer := &PluginBasedInstaller{method: method, pluginBootstrap: executor, ctx: context.Background()}

			installed, err := installer.IsInstalled("git")
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(BeTrue())
			Expect(executor.calls).To(BeZero())
		},
		Entry("list-only plugin", "list-only"),
	)

	It("allows removal when a list-only plugin's list operation would fail offline", func() {
		DeferCleanup(SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"list-only": {}}))
		executor := &recordingPluginExecutor{
			err: errors.New("offline metadata failure"),
		}
		installer := &PluginBasedInstaller{method: "list-only", pluginBootstrap: executor, ctx: context.Background()}

		// IsInstalled skips probe and treats package as present
		installed, err := installer.IsInstalled("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(executor.calls).To(BeZero())

		// Reset error for successful removal
		executor.err = nil
		err = installer.Uninstall("sudo remove -y git", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.name).To(Equal("package-manager-list-only"))
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(itemIDs(executor.req)).To(Equal([]string{"git"}))
	})

	It("keeps the checksum a download was checked against for the install record (#852)", func() {
		result := sdk.Result{Item: "Zoom Test", Status: sdk.StatusInstalled, Changes: []sdk.Change{{Kind: "package", Detail: map[string]any{"checksum": "sha256:abc"}}}}
		executor := &recordingPluginExecutor{resp: sdk.Response{Results: []sdk.Result{result}}}
		installer := &PluginBasedInstaller{method: "deb", pluginBootstrap: executor, ctx: context.Background()}
		install := func() (string, bool) {
			_ = installer.InstallItem(context.Background(), "Zoom Test", map[string]any{"url": "https://example.invalid/zoom.deb"})
			return TakeInstalledChecksum("deb", "zoom test")
		}

		_, ok := TakeInstalledChecksum("deb", "Zoom Test")
		Expect(ok).To(BeFalse())
		checksum, ok := install()
		Expect(ok).To(BeTrue())
		Expect(checksum).To(Equal("sha256:abc"))
		_, ok = TakeInstalledChecksum("deb", "Zoom Test")
		Expect(ok).To(BeFalse(), "a later install without a download must not get it")

		_ = installer.InstallItem(context.Background(), "Zoom Test", map[string]any{"url": "https://example.invalid/zoom.deb"})
		_, ok = TakeInstalledChecksum("apt", "Zoom Test")
		Expect(ok).To(BeFalse(), "another provider installs another file")

		executor.resp.Results[0].Changes = nil
		checksum, ok = install()
		Expect(ok).To(BeTrue(), "installed without a checksum")
		Expect(checksum).To(BeEmpty())

		executor.resp.Results[0].Status = sdk.StatusAlreadyInstalled
		_, ok = install()
		Expect(ok).To(BeFalse(), "nothing was downloaded")
	})

	It("forwards raw provider sections untouched for install, is-installed, and uninstall", func() {
		executor := &recordingPluginExecutor{
			resp: sdk.Response{Results: []sdk.Result{{Item: "GitHub CLI", Status: sdk.StatusInstalled}}},
		}
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: executor, ctx: context.Background()}

		providerSection := map[string]any{
			"packages": []string{"gh"},
			"sources": []map[string]any{{
				"name":            "github-cli",
				"uri":             "https://cli.github.com/packages",
				"suites":          []string{"stable"},
				"components":      []string{"main"},
				"key_url":         "https://cli.github.com/packages/githubcli-archive-keyring.gpg",
				"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
			}},
			"debconf":      []string{"gh gh/example boolean false"},
			"opaque_field": map[string]any{"nested": "kept-verbatim"},
		}

		Expect(installer.InstallItem(context.Background(), "GitHub CLI", providerSection)).To(Succeed())
		Expect(executor.name).To(Equal("package-manager-apt"))
		Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
		Expect(executor.req.Items).To(HaveLen(1))
		var decoded map[string]any
		Expect(json.Unmarshal(executor.req.Items[0], &decoded)).To(Succeed())
		Expect(decoded["id"]).To(Equal("GitHub CLI"))
		Expect(decoded["packages"]).To(Equal([]any{"gh"}))
		Expect(decoded["debconf"]).To(Equal([]any{"gh gh/example boolean false"}))
		Expect(decoded["opaque_field"]).To(Equal(map[string]any{"nested": "kept-verbatim"}))
		Expect(decoded["sources"]).To(HaveLen(1))

		installed, err := installer.IsInstalledItem("GitHub CLI", providerSection)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))

		executor.resp = sdk.Response{Results: []sdk.Result{{Item: "GitHub CLI", Status: sdk.StatusInstalled, Version: "2.65.0"}}}
		installed, version, err := installer.IsInstalledItemVersion("GitHub CLI", providerSection)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(version).To(Equal("2.65.0"))

		executor.resp = sdk.Response{Results: []sdk.Result{
			{Item: "pkg-a", Status: sdk.StatusInstalled, Version: "1.2.3"},
			{Item: "pkg-b", Status: sdk.StatusInstalled, Version: "4.5.6"},
		}}
		installed, version, err = installer.IsInstalledItemVersion("GitHub CLI", providerSection)
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(version).To(BeEmpty(), "multi-result responses must not pick an arbitrary package version")

		executor.resp = sdk.Response{Results: []sdk.Result{{Item: "gh", Status: sdk.StatusInstalled, Version: "2.65.0-1"}}}
		installed, version, err = installer.IsInstalledWithVersion("gh")
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(version).To(Equal("2.65.0-1"))

		executor.resp = sdk.Response{Results: []sdk.Result{
			{Item: "pkg-a", Status: sdk.StatusInstalled, Version: "1.2.3"},
			{Item: "pkg-b", Status: sdk.StatusInstalled, Version: "4.5.6"},
		}}
		installed, version, err = installer.IsInstalledWithVersion("pkg-a pkg-b")
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeTrue())
		Expect(version).To(BeEmpty(), "multi-package responses must leave version empty for binary fallback")

		executor.resp = sdk.Response{Results: []sdk.Result{{Item: "gh", Status: sdk.StatusNotInstalled, Version: "2.65.0-1"}}}
		installed, version, err = installer.IsInstalledWithVersion("gh")
		Expect(err).NotTo(HaveOccurred())
		Expect(installed).To(BeFalse())
		Expect(version).To(BeEmpty())
		executor.resp = sdk.Response{}

		_, err = installer.UninstallItem(context.Background(), "GitHub CLI", providerSection)
		Expect(err).NotTo(HaveOccurred())
		Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
		Expect(string(executor.req.Items[0])).To(ContainSubstring(`"key_fingerprint":"7F38BBB59D064DBCB3D84D725612B36462313325"`))

		req, err := BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{{
			Name:    "GitHub CLI",
			Install: []types.InstallOption{{Provider: "apt", Config: providerSection}},
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Items).To(HaveLen(1))
		Expect(string(req.Items[0])).To(ContainSubstring(`"opaque_field":{"nested":"kept-verbatim"}`))
	})
})

type schemaValidatingExecutor struct {
	pluginName     string
	version        string
	schemaJSON     json.RawMessage
	schemaErr      error
	store          *pluginschema.Store
	pluginSettings map[string]map[string]any
	runCalls       []sdk.Request
	runResp        sdk.Response
	runErr         error
	// runBinary, when set, runs requests through the real SDK transport.
	runBinary string
}

func (e *schemaValidatingExecutor) PluginSettings(pluginName string) map[string]any {
	if e.pluginSettings == nil {
		return nil
	}
	return e.pluginSettings[pluginName]
}

func newSchemaValidatingExecutor(homeDir, pluginName, version string, schemaJSON json.RawMessage, schemaErr error) *schemaValidatingExecutor {
	e := &schemaValidatingExecutor{
		pluginName: pluginName,
		version:    version,
		schemaJSON: schemaJSON,
		schemaErr:  schemaErr,
	}
	e.store = pluginschema.NewStore(homeDir, e)
	return e
}

func (e *schemaValidatingExecutor) Schemas() *pluginschema.Store { return e.store }

func (e *schemaValidatingExecutor) InstalledPlugins(_ context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{
		e.pluginName: {
			PluginInfo: sdk.PluginInfo{Name: e.pluginName, Version: e.version},
			Path:       "/fake/devex-plugin-" + e.pluginName,
		},
	}
}

func (e *schemaValidatingExecutor) RunInstalledPlugin(_ context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	if req.Command == sdk.CommandSchema {
		if e.schemaErr != nil {
			return sdk.Response{}, e.schemaErr
		}
		return sdk.Response{Results: []sdk.Result{{Item: "schema", Status: sdk.StatusInstalled, Data: e.schemaJSON}}}, nil
	}
	return sdk.Response{}, nil
}

func (e *schemaValidatingExecutor) RunPlugin(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
	e.runCalls = append(e.runCalls, req)
	if e.runBinary != "" {
		return sdk.RunBinary(ctx, e.runBinary, req, nil, sdk.PluginRunOptions{})
	}
	return e.runResp, e.runErr
}

var _ = Describe("Structured provider item schema validation before dispatch (Item 1)", func() {
	DescribeTable("reports repo_id when a plugin cannot update to a schema that accepts it (#1778)", func(plugin string) {
		schema := json.RawMessage(`{"properties":{"item":{"type":"object","additionalProperties":false,"properties":{"id":{"type":"string"}}}}}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), plugin, "1.0.0", schema, nil)
		checker := pluginschema.NewChecker(exec.Schemas())
		section := map[string]any{"repo_id": "gh-cli"}
		provider := strings.TrimPrefix(plugin, "package-manager-")
		Expect(checker.CheckProviderSection(context.Background(), "gh.yaml", "gh", provider, provider, section)).To(HaveLen(1))
		raw, err := BuildProviderItem("gh", section)
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandIsInstalled)
		req.Items = []json.RawMessage{raw}
		valid, _, failed, err := ValidateProviderRequest(context.Background(), exec, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(failed).To(HaveLen(1))
		Expect(valid.Items).To(BeEmpty())
		Expect(req.Items[0]).To(MatchJSON(`{"id":"gh","repo_id":"gh-cli"}`))
	},
		Entry("YUM", "package-manager-yum"),
		Entry("Zypper", "package-manager-zypper"),
	)

	It("fails items with unknown fields against an old cached plugin schema without dispatching them", func() {
		// Simulate an older package-manager-apt that only knows id, packages, and options.
		oldSchema := json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"item": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"id": {"type": "string"},
						"packages": {"type": "array", "items": {"type": "string"}},
						"options": {"type": "object"}
					}
				}
			}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.2.0", oldSchema, nil)
		exec.runResp = sdk.Response{Results: []sdk.Result{{Item: "jq", Status: sdk.StatusInstalled}}}

		jqItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		ghItem, err := BuildProviderItem("GitHub CLI", map[string]any{
			"packages": []string{"gh"},
			"sources":  []map[string]any{{"name": "github-cli"}},
		})
		Expect(err).NotTo(HaveOccurred())

		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{jqItem, ghItem}

		resp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", req, false)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`package-manager-apt 0.2.0 does not understand "sources"`))
		Expect(err.Error()).To(ContainSubstring("devex plugin update package-manager-apt"))

		// Only jq was dispatched to the old plugin; GitHub CLI was never sent.
		Expect(exec.runCalls).To(HaveLen(1))
		Expect(exec.runCalls[0].Items).To(HaveLen(1))
		Expect(string(exec.runCalls[0].Items[0])).To(ContainSubstring(`"id":"jq"`))

		jqRes, ok := resp.ResultFor("jq")
		Expect(ok).To(BeTrue())
		Expect(jqRes.Status).To(Equal(sdk.StatusInstalled))
		ghRes, ok := resp.ResultFor("GitHub CLI")
		Expect(ok).To(BeTrue())
		Expect(ghRes.Status).To(Equal(sdk.StatusFailed))
		Expect(ghRes.Error).To(ContainSubstring("devex plugin update package-manager-apt"))
	})

	It("fails all items without dispatching when the installed plugin publishes no item schema", func() {
		settingsOnlySchema := json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"properties": {
				"settings": {"type": "object", "properties": {"yes": {"type": "boolean"}}}
			}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.1.0", settingsOnlySchema, nil)
		installer := &PluginBasedInstaller{method: "apt", pluginBootstrap: exec, ctx: context.Background()}

		err := installer.InstallItem(context.Background(), "GitHub CLI", map[string]any{
			"packages": []string{"gh"},
			"sources":  []map[string]any{{"name": "github-cli"}},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("package-manager-apt 0.1.0"))
		Expect(err.Error()).To(ContainSubstring("publishes no item schema"))
		Expect(err.Error()).To(ContainSubstring("devex plugin update package-manager-apt"))
		Expect(exec.runCalls).To(BeEmpty())
	})

	It("rejects configured plugins.package-manager-apt.sources against an old plugin whose settings schema omits sources", func() {
		oldAptSchema := json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"item": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"id": {"type": "string"},
						"packages": {"type": "array", "items": {"type": "string"}}
					}
				},
				"settings": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"yes": {"type": "boolean"},
						"update": {"type": "boolean"},
						"skip_update": {"type": "boolean"}
					}
				}
			}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.2.0", oldAptSchema, nil)
		exec.pluginSettings = map[string]map[string]any{
			"package-manager-apt": {
				"sources": []map[string]any{{
					"name": "corp",
					"uri":  "https://packages.corp.example/apt",
				}},
			},
		}

		// With items (e.g., regular apt install): fails with update-the-plugin error and never dispatches.
		jqItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{jqItem}

		resp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", req, false)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`package-manager-apt 0.2.0 does not understand "sources"`))
		Expect(err.Error()).To(ContainSubstring("devex plugin update package-manager-apt"))
		Expect(exec.runCalls).To(BeEmpty())
		jqRes, ok := resp.ResultFor("jq")
		Expect(ok).To(BeTrue())
		Expect(jqRes.Status).To(Equal(sdk.StatusFailed))

		// With zero items (e.g., settings-only add-repository): also fails without dispatching.
		emptyReq := sdk.NewRequest("add-repository")
		_, err = dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", emptyReq, false)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(`package-manager-apt 0.2.0 does not understand "sources"`))
		Expect(err.Error()).To(ContainSubstring("devex plugin update package-manager-apt"))
		Expect(exec.runCalls).To(BeEmpty())
	})

	It("accepts string booleans from inline flags such as --update=false, as the SDK decodes them (round 4 item 9)", func() {
		aptSchema := json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"item": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"id": {"type": "string"},
						"packages": {"type": "array", "items": {"type": "string"}}
					}
				},
				"settings": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"update": {"type": "boolean"}
					}
				}
			}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.3.0", aptSchema, nil)

		jqItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{jqItem}
		req.Settings = json.RawMessage(`{"update":"false"}`)

		_, err = dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", req, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(exec.runCalls).To(HaveLen(1))

		// A string that is not a boolean is still rejected before dispatch.
		bad := sdk.NewRequest(sdk.CommandInstall)
		bad.Items = []json.RawMessage{jqItem}
		bad.Settings = json.RawMessage(`{"update":"maybe"}`)
		_, err = dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", bad, false)
		Expect(err).To(HaveOccurred())
		Expect(exec.runCalls).To(HaveLen(1))
	})

	It("keeps schema failures but reports no results for valid items when the plugin call for them returns nothing (round 4 item 4)", func() {
		oldSchema := json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"item": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"id": {"type": "string"},
						"packages": {"type": "array", "items": {"type": "string"}}
					}
				}
			}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.2.0", oldSchema, nil)
		exec.runErr = errors.New("plugin crashed: signal: killed")

		jqItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		ghItem, err := BuildProviderItem("GitHub CLI", map[string]any{
			"packages": []string{"gh"},
			"sources":  []map[string]any{{"name": "github-cli"}},
		})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest("add-repository")
		req.Items = []json.RawMessage{jqItem, ghItem}

		resp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", req, false)
		Expect(err).To(MatchError(ErrProviderNoResults))
		Expect(err.Error()).To(Equal("plugin crashed: signal: killed"))
		Expect(exec.runCalls).To(HaveLen(1))

		// The schema failure stays; jq, which the plugin never answered for,
		// gets no synthesized failure so the caller can retry it on its own.
		ghRes, ok := resp.ResultFor("GitHub CLI")
		Expect(ok).To(BeTrue())
		Expect(ghRes.Status).To(Equal(sdk.StatusFailed))
		Expect(ghRes.Error).To(ContainSubstring(`does not understand "sources"`))
		_, ok = resp.ResultFor("jq")
		Expect(ok).To(BeFalse())
		Expect(resp.Results).To(HaveLen(1))
	})

	It("keeps valid items retryable when the real plugin process crashes before reporting results (round 5)", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX shell plugin fixture")
		}
		oldSchema := json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"item": {
					"type": "object",
					"additionalProperties": false,
					"properties": {"id": {"type": "string"}, "packages": {"type": "array", "items": {"type": "string"}}}
				}
			}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.2.0", oldSchema, nil)
		crash := filepath.Join(GinkgoT().TempDir(), "crash.sh")
		Expect(os.WriteFile(crash, []byte("#!/bin/sh\necho 'panic: boom' >&2\nexit 2\n"), 0o700)).To(Succeed())
		exec.runBinary = crash

		jqItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		ghItem, err := BuildProviderItem("GitHub CLI", map[string]any{
			"packages": []string{"gh"},
			"sources":  []map[string]any{{"name": "github-cli"}},
		})
		Expect(err).NotTo(HaveOccurred())

		// Mixed: the schema failure stays, the crashed valid item gets no result.
		req := sdk.NewRequest("add-repository")
		req.Items = []json.RawMessage{jqItem, ghItem}
		resp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", req, false)
		Expect(err).To(MatchError(ErrProviderNoResults))
		Expect(resp.Results).To(HaveLen(1))
		_, ok := resp.ResultFor("jq")
		Expect(ok).To(BeFalse())

		// All valid: the SDK's synthesized failures are dropped and the error is
		// marked, so a batch caller retries jq on its own instead of failing it.
		only := sdk.NewRequest(sdk.CommandInstall)
		only.Items = []json.RawMessage{jqItem}
		onlyResp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", only, false)
		Expect(err).To(MatchError(ErrProviderNoResults))
		Expect(err).To(MatchError(ContainSubstring("panic: boom")))
		Expect(onlyResp.Results).To(BeEmpty())
	})

	It("marks a plugin call that fails without results when every item passes the schema gate (round 4 item 4)", func() {
		schema := json.RawMessage(`{
			"type": "object",
			"properties": {"item": {"type": "object", "properties": {"id": {"type": "string"}, "packages": {"type": "array"}}}}
		}`)
		exec := newSchemaValidatingExecutor(GinkgoT().TempDir(), "package-manager-apt", "0.3.0", schema, nil)
		exec.runErr = errors.New("exec: plugin not found")
		jqItem, err := BuildProviderItem("jq", map[string]any{"packages": []string{"jq"}})
		Expect(err).NotTo(HaveOccurred())
		req := sdk.NewRequest(sdk.CommandInstall)
		req.Items = []json.RawMessage{jqItem}

		resp, err := dispatchValidatedProviderRequest(context.Background(), exec, "package-manager-apt", req, false)
		Expect(err).To(MatchError(ErrProviderNoResults))
		Expect(err).To(MatchError(ContainSubstring("exec: plugin not found")))
		Expect(resp.Results).To(BeEmpty())
	})
})

var _ = Describe("Installer support", func() {
	It("supports only pinned providers in installer test mode", func() {
		EnableTestMode()
		DeferCleanup(DisableTestMode)
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "sample", Plugin: "package-manager-sample"}))
		Expect(IsInstallerSupported(context.Background(), "sample")).To(BeTrue())
		Expect(IsInstallerSupported(context.Background(), "apt")).To(BeFalse())
	})
})

type structuredRecordingExecutor struct {
	recordingPluginExecutor
	plugins map[string]sdk.PluginMetadata
}

func (s *structuredRecordingExecutor) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return s.plugins
}

type testPrivilegeAdapterFunc func(context.Context, sdk.ExecutionPlan, sdk.OperationIO) error

func (f testPrivilegeAdapterFunc) Run(ctx context.Context, plan sdk.ExecutionPlan, io sdk.OperationIO) error {
	return f(ctx, plan, io)
}

var _ = Describe("List refresh settings on the plain InstallApp path (#841)", func() {
	var (
		executor *structuredRecordingExecutor
		homeDir  string
		hookRuns int
	)

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}))
		DeferCleanup(providers.PinForTesting(
			providers.Provider{
				Name:         "apt",
				Plugin:       "package-manager-apt",
				Platforms:    []string{providers.Linux},
				CatalogKnown: true,
				Catalog:      sdk.CatalogPolicy{Structured: true, RefreshLists: true},
			},
			providers.Provider{
				Name:         "brew",
				Plugin:       "package-manager-brew",
				Platforms:    []string{providers.Linux, providers.MacOS},
				CatalogKnown: true,
				Catalog:      sdk.CatalogPolicy{Structured: true, RefreshLists: false},
			},
		))

		homeDir = GinkgoT().TempDir()
		hookRuns = 0
		origResolver, origAdapter := sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver, sdk.DefaultPrivilegeAdapter = origResolver, origAdapter
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: homeDir}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: homeDir}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}
		sdk.DefaultPrivilegeAdapter = testPrivilegeAdapterFunc(func(_ context.Context, _ sdk.ExecutionPlan, _ sdk.OperationIO) error {
			hookRuns++
			return nil
		})

		executor = &structuredRecordingExecutor{
			plugins: map[string]sdk.PluginMetadata{
				"package-manager-apt":  {PluginInfo: sdk.PluginInfo{Name: "package-manager-apt", APIVersion: sdk.APIVersion, Schemas: []string{"item"}}},
				"package-manager-brew": {PluginInfo: sdk.PluginInfo{Name: "package-manager-brew", APIVersion: sdk.APIVersion, Schemas: []string{"item"}}},
			},
		}
		origFactory := installerForMethod
		installerForMethod = func(ctx context.Context, method string) types.BaseInstaller {
			return &PluginBasedInstaller{method: method, ctx: ctx, pluginBootstrap: executor}
		}
		DeferCleanup(func() { installerForMethod = origFactory })
		EnableTestMode()
		DeferCleanup(DisableTestMode)
	})

	It("sends update: true and skip_update: false for a hooked apt app under WithProviderListsRefreshed", func() {
		app := types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "vendor-app"},
			InstallMethod:  "apt",
			ProviderConfig: map[string]any{"packages": []string{"vendor-pkg"}},
			PreInstall:     []types.InstallCommand{{Scope: "user", Shell: "add-vendor-repo"}},
		}
		ctx := WithProviderListsRefreshed(context.Background(), "apt")
		Expect(InstallApp(ctx, app, config.CrossPlatformSettings{HomeDir: homeDir}, nil)).To(Succeed())

		Expect(hookRuns).To(Equal(1))
		Expect(executor.calls).To(Equal(1))
		Expect(executor.name).To(Equal("package-manager-apt"))
		var got map[string]any
		Expect(json.Unmarshal(executor.req.Settings, &got)).To(Succeed())
		Expect(got).To(Equal(map[string]any{"update": true, "skip_update": false}))
	})

	It("does not force a refresh when a rollback reinstalls a hooked apt app without its hooks", func() {
		app := types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "vendor-app"},
			InstallMethod:  "apt",
			ProviderConfig: map[string]any{"packages": []string{"vendor-pkg"}},
			PreInstall:     []types.InstallCommand{{Scope: "user", Shell: "add-vendor-repo"}},
		}
		Expect(ReinstallPackage(context.Background(), app, nil)).To(Succeed())

		Expect(hookRuns).To(Equal(0))
		Expect(executor.calls).To(Equal(1))
		Expect(executor.req.Settings).To(BeEmpty())
	})

	It("still sends skip_update: true for an apt app without pre_install hooks", func() {
		app := types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "plain-app"},
			InstallMethod:  "apt",
			ProviderConfig: map[string]any{"packages": []string{"jq"}},
		}
		ctx := WithProviderListsRefreshed(context.Background(), "apt")
		Expect(InstallApp(ctx, app, config.CrossPlatformSettings{HomeDir: homeDir}, nil)).To(Succeed())

		Expect(hookRuns).To(Equal(0))
		Expect(executor.calls).To(Equal(1))
		var got map[string]any
		Expect(json.Unmarshal(executor.req.Settings, &got)).To(Succeed())
		Expect(got).To(Equal(map[string]any{"skip_update": true}))
	})

	It("does not send update for a hooked app whose provider does not refresh package lists", func() {
		app := types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "brew-app"},
			InstallMethod:  "brew",
			ProviderConfig: map[string]any{"packages": []string{"jq"}},
			PreInstall:     []types.InstallCommand{{Scope: "user", Shell: "prepare-brew"}},
		}
		Expect(InstallApp(context.Background(), app, config.CrossPlatformSettings{HomeDir: homeDir}, nil)).To(Succeed())

		Expect(hookRuns).To(Equal(1))
		Expect(executor.calls).To(Equal(1))
		Expect(executor.name).To(Equal("package-manager-brew"))
		Expect(executor.req.Settings).To(BeEmpty())
	})
})
