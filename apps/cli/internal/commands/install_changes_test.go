package commands

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// cancelOn cancels when it sees text.
type cancelOn struct {
	text   string
	cancel context.CancelFunc
}

func (c cancelOn) Write(data []byte) (int, error) {
	if strings.Contains(string(data), c.text) {
		c.cancel()
	}
	return len(data), nil
}

var _ = Describe("Visual Studio install preview", func() {
	It("reports a cancellation while it describes an installed product", func() {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Present: []string{"IDE"}}
		}
		opt := types.InstallOption{Provider: "winget", Scope: "system", Config: map[string]any{"packages": []string{"Microsoft.VisualStudio.2022.BuildTools"}, "visual_studio": map[string]any{"components": []string{"android"}}}}
		app := types.CrossPlatformApp{Name: "IDE", Install: []types.InstallOption{opt}}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil, cancelOn{"Already installed: IDE", cancel}, nil)
		Expect(ctx.Err()).To(HaveOccurred(), "the preview never listed the app as installed")
		Expect(err).To(MatchError(context.Canceled))
	})

	It("rejects a plugin whose schema only knows packages", func() {
		ctx := context.Background()
		home := GinkgoT().TempDir()
		dir := filepath.Join(home, "plugins")
		Expect(testhelper.BuildOldWinget(ctx, dir)).To(Succeed())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DATA_DIR", home)
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		opt := types.InstallOption{Provider: "winget", Scope: "system", Config: map[string]any{"packages": []string{"Microsoft.VisualStudio.2022.BuildTools"}, "visual_studio": map[string]any{"components": []string{"android"}}}}
		app := types.CrossPlatformApp{Name: "IDE", Install: []types.InstallOption{opt}}
		d := newInstallDescriber(false, nil)
		d.prepare(ctx, []types.CrossPlatformApp{app})
		changes, err := d.describe(ctx, app)
		Expect(err).To(MatchError(ContainSubstring("does not understand \"visual_studio\"")))
		Expect(changes.actions).To(BeEmpty())
		Expect(changes.sideLines).To(ContainElement(ContainSubstring("devex plugin update package-manager-winget")))

		By("keeping the JSON plan, with the reason as a warning")
		snapshot := agentapi.ExecutionSnapshot{Roots: []types.CrossPlatformApp{app}}
		snapshot.Plan.Apps = []agentapi.PlannedApp{{Name: app.Name, UnknownEffects: true}}
		planned := []plannedInstall{{PlannedApp: snapshot.Plan.Apps[0]}}
		Expect(describePlannedInstalls(ctx, mocks.NewMockRepository(), &snapshot, planned, newInstallDescriber(false, nil))).To(Succeed())
		Expect(planned[0].UnknownEffects).To(BeTrue())
		Expect(planned[0].Changes).To(BeEmpty())
		Expect(snapshot.Plan.Warnings).To(ContainElement(And(ContainSubstring("preview IDE: "), ContainSubstring("devex plugin update package-manager-winget"))))

		By("showing the preview deadline even for an installed product (#1791)")
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Present: []string{"IDE"}}
		}
		expirePluginPreview()
		var out bytes.Buffer
		Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, mocks.NewMockRepository(), config.CrossPlatformSettings{}, nil, &out, nil)).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("Already installed: IDE"), ContainSubstring("did not answer within 30s")))

		By("refusing a channel switch that the old plugin would accept")
		previews, err := bootstrap.NewPreviewPlugins(false)
		Expect(err).NotTo(HaveOccurred())
		previews.Prepare(ctx, map[string][]string{"package-manager-winget": {""}})
		err = installers.CheckChannelInstall(ctx, app, nil, config.CrossPlatformSettings{HomeDir: home}, true, previews)
		Expect(err).To(MatchError(ContainSubstring("does not understand \"visual_studio\"")))
	})
})

var _ = Describe("Package verification in an install preview", func() {
	It("shows the checks even for a local package with no download", func() {
		action := sdk.PlannedAction{Kind: sdk.ActionPackage, Target: "tool.rpm", Scope: sdk.ScopeSystem, Detail: "verify a trusted RPM signature and SHA256 for tool.rpm"}
		Expect(sideChangeLine(sdk.CommandInstall, action, false)).To(Equal("Would " + action.Detail))
	})
})

var _ = Describe("PowerShell modules in an install preview", func() {
	It("names every module that is installed or removed", func() {
		for _, detail := range []string{
			"install PowerShell module posh-git 1.1.0 for PowerShell 7 (scope CurrentUser, repository PSGallery)",
			"uninstall DevEx-managed PowerShell module Old 1.0.0 from PowerShell 7 (scope CurrentUser)",
		} {
			action := sdk.PlannedAction{Kind: sdk.ActionPackage, Target: "module", Scope: sdk.ScopeUser, Detail: detail}
			Expect(sideChangeLine(powerShellModulesCommand, action, true)).To(Equal("Would " + detail))
			Expect(sideChangeLine(sdk.CommandInstall, action, true)).To(BeEmpty())
		}
	})

	It("fails when a module would, and keeps the other changes", func() {
		install := sdk.PlannedAction{Kind: sdk.ActionPackage, Detail: "install PowerShell module posh-git"}
		description := sdk.Description{Command: powerShellModulesCommand, Actions: []sdk.PlannedAction{
			{Kind: sdk.ActionPackage, Detail: "fail: PSGallery is not trusted"}, install, {Kind: sdk.ActionPackage, Detail: "fail: secret is missing"},
		}}
		redact := func(text string) string { return strings.ReplaceAll(text, "secret", "[REDACTED]") }
		actions, err := moduleRefusal(description, redact)
		Expect(actions).To(HaveExactElements(install))
		Expect(refusedReason(err)).To(Equal("PSGallery is not trusted; [REDACTED] is missing"))

		description.Actions = description.Actions[1:2]
		actions, err = moduleRefusal(description, redact)
		Expect(err).NotTo(HaveOccurred())
		Expect(actions).To(HaveExactElements(install))
		description = sdk.Description{Command: sdk.CommandInstall, Actions: []sdk.PlannedAction{{Detail: "fail: only text"}}}
		actions, err = moduleRefusal(description, redact)
		Expect(err).NotTo(HaveOccurred())
		Expect(actions).To(Equal(description.Actions))
	})
})

const installChangesConfig = `applications:
  - name: py
    description: Needs a system library
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: python}]}}
  - name: js
    description: Needs only mise
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: node}]}}
  - name: py2
    description: Needs the same system library
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: python2}]}}
  - name: private
    description: Its plugin names a URL with a password
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: credentials}]}}
  - name: checked
    description: Its download has a checksum file
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: checksummed}]}}
  - name: signed
    description: Its download has a signature
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: withsignature}]}}
  - name: signed2
    description: Its download is the same one
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: withsignature2}]}}
  - name: sourced
    description: Its package comes from another source
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: othersource}]}}
  - name: modules
    description: PowerShell modules, one of which would fail
    category: Development
    install:
      - provider: plugin
        platforms: [linux]
        scope: user
        plugin:
          packages: [package-manager-mise, powershell-modules, apply]
          options:
            uninstall_command: package-manager-mise powershell-modules remove
  - name: odd
    description: Its plugin has no description of it
    category: Development
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: undescribed}]}}
  - name: own
    description: Runs its own script
    category: Development
    install:
      - provider: script
        platforms: [linux]
        script: {options: {command: "true", uninstall_command: "true"}}
  - name: refused
    description: Its plugin refuses it
    category: Development
    install:
      - provider: mise
        platforms: [linux]
        hooks: {pre_install: [{shell: "echo before-refused"}], post_install: [{shell: "echo after-refused"}]}
        mise: {tools: [{tool: refused}]}
  - name: noted
    description: Its plugin notes that it fails
    category: Development
    install:
      - provider: mise
        platforms: [linux]
        hooks: {pre_install: [{shell: "echo before-noted"}], post_install: [{shell: "echo after-noted"}]}
        mise: {tools: [{tool: noted}]}
  - name: replaced
    description: Another source is in its way
    category: Development
    install:
      - provider: mise
        platforms: [linux]
        hooks: {pre_install: [{shell: "echo before-replaced"}], post_install: [{shell: "echo after-replaced"}]}
        mise: {tools: [{tool: replaced}]}
  - name: crashed
    description: Its plugin crashes
    category: Development
    install:
      - provider: mise
        platforms: [linux]
        hooks: {pre_install: [{shell: "echo before-crashed"}], post_install: [{shell: "echo after-crashed"}]}
        mise: {tools: [{tool: crashed}]}
  - name: dependent
    description: Needs an app that its plugin refuses
    category: Development
    depends_on: [refused]
    install:
      - {provider: mise, platforms: [linux], mise: {tools: [{tool: node}]}}
`

// describingPlugin is a mise plugin whose tools all need the activation line,
// and python a system library too. $HOME/.ready means both are there already.
const describingPlugin = `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-mise","version":"1.0.0","api_version":2,"supports_describe":true,"provides":["mise"],"schemas":["item"],"commands":[{"name":"install"},{"name":"ensure-installed"},{"name":"powershell-modules"}]}'
 exit 0
fi
request=$(cat "$2")
case "$request" in
*'"command":"schema"'*) echo '{"type":"result","item":"schema","status":"installed","data":{"properties":{"item":{"type":"object"}}}}' > "$4"; exit 0;;
*'"command":"describe"'*) ;;
*'"command":"is-installed"'*) exit 1;;
*) echo ran >> "$HOME/ran"; exit 1;;
esac
case "$request" in *undescribed*) exit 3;; *'"tool":"slow"'*) touch "$HOME/asked"; exec sleep 20;; esac
case "$request" in
*'"tool":"refused"'*)
 echo '{"type":"result","item":"refused","status":"failed","error":"tool URL https://me:hunter66@vendor.test/x?token=hunter77 must be pinned"}' > "$4"
 echo "Error: tool must be pinned" >&2
 exit 1;;
*'"tool":"crashed"'*) echo "Error: panic" >&2; exit 2;;
esac
notes=
case "$request" in
*'"tool":"node"'*) if [ -e "$HOME/.partial" ]; then notes=',"partial":true'; fi;;
*'"tool":"noted"'*) notes=',"notes":["noted would fail: its source is taken","other would fail: no"]';;
*'"tool":"replaced"'*) notes=',"notes":["source \"a\" duplicates DevEx source \"b\" at /etc/b.sources: installing replaced fails unless that source is removed first"]';;
*'"app":"Vended.app"'*) notes=',"notes":["Vended needs administrator rights: this account can not change /Applications"],"downloads":[{"url":"https://vendor.test/Vended.dmg?sig=hunter22","verification":{"sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},"detail":"must have a signature from ABCDE12345"}]';;
*'"app":"Own.app"'*) notes=',"downloads":[{"url":"https://vendor.test/Own.dmg","detail":"must have a signature from ABCDE12345"}]';;
esac
command=install
case "$request" in *'"target_command":"ensure-installed"'*) command=ensure-installed;; esac
actions='{"kind":"package","target":"tool","scope":"user","detail":"mise use --global"}'
case "$request" in *Vended.app*) actions='{"kind":"package","target":"Vended","scope":"system","detail":"install"}';;
*'"wsl":true'*) actions='{"kind":"package","target":"WSL","scope":"system","detail":"install it without a distribution"},{"kind":"shell","target":"VirtualMachinePlatform","scope":"system","detail":"turn on this Windows feature"}';; esac
case "$request" in *credentials*)
 actions="$actions,{\"kind\":\"file\",\"target\":\"$HOME/.bashrc\",\"scope\":\"user\",\"detail\":\"append https://me:hunter22@private.example/x?token=hunter33\"}";;
esac
case "$request" in *othersource*)
 actions="$actions,{\"kind\":\"repository\",\"target\":\"https://me:hunter66@packages.example/api/v2/?key=hunter77\",\"scope\":\"system\",\"detail\":\"package source for tool\"}"
 actions="$actions,{\"kind\":\"repository\",\"target\":\"/etc/apt/sources.list.d/tool.sources\",\"scope\":\"system\",\"detail\":\"Write source\"}";;
esac
downloads=
case "$request" in *checksummed*)
 downloads=',"downloads":[{"url":"https://vendor.test/tool.deb","verification":{"checksum_url":"https://me:hunter44@vendor.test/SHA256SUMS?sig=hunter55"}}]';;
*withsignature*)
 downloads=',"downloads":[{"url":"https://vendor.test/tool.deb","verification":{"signature_url":"https://me:hunter44@vendor.test/tool.deb.sig?sig=hunter55","fingerprint":"ABCD1234"}}]';;
esac
if [ ! -e "$HOME/.ready" ]; then
 actions="$actions,{\"kind\":\"file\",\"target\":\"$HOME/.bashrc\",\"scope\":\"user\",\"detail\":\"append mise activation\"}"
 case "$request" in *python*) actions="$actions,{\"kind\":\"package\",\"target\":\"libsqlite3-0\",\"scope\":\"system\",\"detail\":\"install native runtime dependency libsqlite3.so.0 with apt-get\"}";; esac
fi
case "$request" in *'"target_command":"powershell-modules"'*)
 command=powershell-modules
 actions='{"kind":"package","target":"Good@1.0.0","scope":"user","detail":"install PowerShell module Good 1.0.0"},{"kind":"package","target":"Bad","scope":"user","detail":"fail: Bad needs Other"}';;
esac
echo "{\"type\":\"result\",\"status\":\"planned\",\"data\":{\"schema_version\":1,\"plugin\":\"package-manager-mise\",\"command\":\"$command\",\"already_satisfied\":false,\"actions\":[$actions]$downloads$notes}}" > "$4"
`

var _ = Describe("What a dry run says an install changes beside the app (#1570)", func() {
	const library = "Would install native runtime dependency libsqlite3.so.0 with apt-get: libsqlite3-0\n"
	var (
		home, configFile, activation string
		version                      string // of the plugin in the registry
		out                          bytes.Buffer
		downloads                    atomic.Int32
	)

	execute := func(ctx context.Context, args ...string) (string, error) {
		out.Reset()
		viper.Reset()
		cmd := newRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, rootOptions{})
		cmd.SetOut(&out)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs(append([]string{"install", "--dry-run", "--non-interactive", "--config", configFile}, args...))
		err := cmd.ExecuteContext(ctx)
		return out.String(), err
	}
	run := func(args ...string) string {
		GinkgoHelper()
		output, err := execute(context.Background(), args...)
		Expect(err).NotTo(HaveOccurred(), output)
		return output
	}
	type jsonPlan struct {
		Apps     []plannedInstall `json:"apps"`
		Warnings []string         `json:"warnings"`
		Digest   string           `json:"digest"`
	}
	runJSON := func(args ...string) (plan jsonPlan, apps map[string]plannedInstall) {
		GinkgoHelper()
		Expect(json.Unmarshal([]byte(run(append(args, "--format", "json")...)), &plan)).To(Succeed())
		apps = map[string]plannedInstall{}
		for _, app := range plan.Apps {
			apps[app.Name] = app
		}
		return plan, apps
	}
	filesOutsideCache := func() (files []string) {
		GinkgoHelper()
		Expect(fs.WalkDir(os.DirFS(home), ".", func(path string, entry fs.DirEntry, err error) error {
			if entry != nil && entry.IsDir() && filepath.Join(home, path) == sdk.PathsForHome(home).Cache {
				return fs.SkipDir
			}
			if err == nil && !entry.IsDir() {
				files = append(files, path)
			}
			return err
		})).To(Succeed())
		return files
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("the fake plugin is a POSIX script")
		}
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04"}))
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		activation = "Would append mise activation to " + home + "/.bashrc\n"
		configFile = filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(configFile, []byte(installChangesConfig), 0o600)).To(Succeed())

		version = "1.0.0"
		downloads.Store(0)
		var registry *httptest.Server
		registry = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			plugin, provider := strings.Replace(describingPlugin, "1.0.0", version, 1), "mise"
			for _, other := range []string{"vendor", "windows-feature"} {
				if strings.Contains(r.URL.Path, other) {
					provider = other
					plugin = strings.NewReplacer("package-manager-mise", "package-manager-"+other, `["mise"]`, `["`+other+`"]`).Replace(plugin)
				}
			}
			switch r.URL.Path {
			case "/api/v1/plugins/package-manager-" + provider:
				_ = json.NewEncoder(w).Encode(sdk.PluginMetadata{
					PluginInfo: sdk.PluginInfo{Name: "package-manager-" + provider, Version: version},
					Binaries: map[string]sdk.PlatformBinary{runtime.GOOS + "-" + runtime.GOARCH: {
						URL: registry.URL + "/binary/" + provider, Checksum: fmt.Sprintf("%x", sha256.Sum256([]byte(plugin))), Size: int64(len(plugin)),
					}},
				})
			case "/binary/" + provider, "/api/v1/plugins/package-manager-" + provider + "/download/" + runtime.GOOS + "-" + runtime.GOARCH:
				downloads.Add(1)
				http.ServeContent(w, r, "", time.Time{}, strings.NewReader(plugin))
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
	})

	It("lists the system package and the startup line once, changing only DevEx's cache", func() {
		before := filesOutsideCache()
		text := run("py", "js")
		Expect(strings.Count(text, activation)).To(Equal(1), text)
		Expect(strings.Count(text, library)).To(Equal(1), text)
		Expect(text).NotTo(ContainSubstring("can't describe"))
		Expect(filesOutsideCache()).To(Equal(before))
		Expect(sdk.PathsForHome(home).Plugins()).NotTo(BeADirectory())

		// A later preview reuses the cached plugin, even offline.
		Expect(run("py", "js", "--offline")).To(Equal(text))
		Expect(downloads.Load()).To(Equal(int32(1)))
	})

	It("names the checksum file of a download, without its password", func() {
		const sums = "https://vendor.test/SHA256SUMS"
		Expect(run("checked")).To(And(
			ContainSubstring("Would check https://vendor.test/tool.deb against checksum file "+sums+"\n"),
			Not(ContainSubstring("hunter"))))
		_, apps := runJSON("checked", "js")
		Expect(apps["checked"].ChecksumFiles).To(Equal([]string{sums}))
		Expect(apps["js"].ChecksumFiles).To(BeEmpty())
		Expect(out.String()).NotTo(ContainSubstring("hunter"))
	})

	It("names the signature and signing key of a download, without its password", func() {
		const signature = "https://vendor.test/tool.deb.sig"
		Expect(run("signed")).To(And(
			ContainSubstring("Would check https://vendor.test/tool.deb against signature "+signature+" from key ABCD1234\n"),
			Not(ContainSubstring("hunter"))))
		Expect(strings.Count(run("signed", "signed2"), "against signature "+signature)).To(Equal(1))
		_, apps := runJSON("signed", "signed2", "js")
		Expect(apps["signed"].Signatures).To(Equal([]string{signature}))
		Expect(apps["signed2"].Signatures).To(Equal([]string{signature}))
		Expect(apps["js"].Signatures).To(BeEmpty())
		Expect(out.String()).NotTo(ContainSubstring("hunter"))
	})

	It("names the package source that a plugin reports", func() {
		text := run("sourced", "js")
		Expect(strings.Count(text, "Would use package source for tool: https://packages.example/api/v2/\n")).To(Equal(1), text)
		Expect(strings.Count(text, "Would use ")).To(Equal(1), "a source file is no address: %s", text)
		_, apps := runJSON("sourced", "js")
		Expect(apps["sourced"].Changes).To(ContainElement(HaveField("Target", "https://packages.example/api/v2/")))
		Expect(text + out.String()).NotTo(ContainSubstring("hunter"))
	})

	It("says where a vendor's download comes from and who it asks (#1741)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "darwin", Version: "15.0", Architecture: "arm64"}))
		Expect(os.WriteFile(configFile, []byte(`applications:
  - name: vended
    description: Comes from its vendor's download
    category: Development
    install:
      - provider: vendor
        platforms: [macos]
        vendor: {url: "https://vendor.test/Vended.dmg", publisher: ABCDE12345, app: Vended.app}
`), 0o600)).To(Succeed())
		Expect(run("vended")).To(And(
			MatchRegexp(`Would install vended.* \(scope: system\)\n`),
			ContainSubstring("Would check the SHA256 of https://vendor.test/Vended.dmg\n"),
			ContainSubstring("Would download https://vendor.test/Vended.dmg, which must have a signature from ABCDE12345\n"),
			ContainSubstring("Vended needs administrator rights: "),
		))
		_, apps := runJSON("vended")
		Expect(apps["vended"].Downloads).To(HaveExactElements("https://vendor.test/Vended.dmg, which must have a signature from ABCDE12345"))
		Expect(apps["vended"].Notes).To(ContainElement(HavePrefix("Vended needs administrator rights: ")))
	})

	It("names the Windows features that change (#1740)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Version: "11", Architecture: "amd64"}))
		Expect(os.WriteFile(configFile, []byte(`applications:
  - name: subsystem
    description: Runs Linux
    category: Development
    install:
      - provider: windows-feature
        platforms: [windows]
        windows-feature: {wsl: true}
`), 0o600)).To(Succeed())
		Expect(run("subsystem")).To(And(
			MatchRegexp(`Would install subsystem.* \(scope: system\)\n`),
			ContainSubstring("Would install it without a distribution: WSL\n"),
			ContainSubstring("Would turn on this Windows feature: VirtualMachinePlatform\n"),
		))
	})

	It("says what a vendor's download for another terminal installs (#1741)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "darwin", Version: "15.0", Architecture: "arm64"}))
		Expect(os.WriteFile(configFile, []byte(`applications:
  - name: own
    description: Comes from its vendor's download
    category: Development
    install:
      - provider: vendor
        platforms: [macos]
        vendor: {url: "https://vendor.test/Own.dmg", publisher: ABCDE12345, app: Own.app}
`), 0o600)).To(Succeed())
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			return tui.TerminalPlan{Other: []string{"own"}}
		}
		output, err := execute(context.Background(), "own")
		Expect(err).To(MatchError("some applications still need to be installed"))
		Expect(output).To(And(
			MatchRegexp(`Would install own.* \(scope: user, needs a regular terminal\)\n`),
			ContainSubstring("Would download https://vendor.test/Own.dmg, which must have a signature from ABCDE12345\n"),
		))
	})

	It("leaves out what is already there", func() {
		Expect(os.WriteFile(filepath.Join(home, ".ready"), nil, 0o600)).To(Succeed())
		text := run("py", "js")
		Expect(text).To(And(ContainSubstring("Would install py"), Not(ContainSubstring("libsqlite3")), Not(ContainSubstring("activation"))))
	})

	It("says which apps have changes it doesn't know", func() {
		text := run("js", "odd", "own")
		Expect(text).To(MatchRegexp(`Would install odd .*; its plugin can't describe its work\)`))
		Expect(text).To(MatchRegexp(`Would install own .*; what its script changes is unknown\)`))
		Expect(text).NotTo(MatchRegexp(`Would install js .*(describe|unknown)`))
	})

	installPlugin := func() {
		GinkgoHelper()
		plugins, err := bootstrap.NewPluginBootstrap(false)
		Expect(err).NotTo(HaveOccurred())
		_, err = plugins.EnsurePluginWithContext(context.Background(), "package-manager-mise")
		Expect(err).NotTo(HaveOccurred())
	}

	It("gives the plugin's reason for refusing an app, and fails (#1694)", func() {
		output, err := execute(context.Background(), "js", "dependent", "refused", "noted", "replaced")
		Expect(err).To(MatchError("these applications would fail: refused, dependent, noted, replaced"))
		Expect(output).To(And(
			ContainSubstring("Would install js "),
			ContainSubstring("refused would fail: tool URL [REDACTED_URL] must be pinned\n"),
			ContainSubstring("dependent would fail: dependency refused cannot be installed\n"),
			ContainSubstring("noted would fail: its source is taken\n"),
			ContainSubstring("replaced would fail: source \"a\" duplicates"),
		))
		// A pre-install hook runs before the plugin refuses the app.
		Expect(output).To(And(ContainSubstring("echo before-refused"), Not(ContainSubstring("echo after-"))))
		Expect(output).NotTo(Or(ContainSubstring("hunter"), MatchRegexp("Would install (refused|dependent|noted|replaced)")))
	})

	It("names the modules that change beside the one that would fail", func() {
		output, err := execute(context.Background(), "modules")
		Expect(err).To(MatchError("these applications would fail: modules"))
		Expect(output).To(ContainSubstring("Would install PowerShell module Good 1.0.0\nmodules would fail: Bad needs Other\n"))
		Expect(output).NotTo(ContainSubstring("Would install modules"))
	})

	It("refuses an app for another terminal that needs a refused one (#1694)", func() {
		installPlugin()
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			ready := slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool { return app.Name != "refused" })
			return tui.TerminalPlan{Ready: ready, Other: []string{"js", "dependent"}}
		}
		output, err := execute(context.Background(), "js", "dependent")
		Expect(err).To(MatchError("these applications would fail: refused, dependent"))
		Expect(output).To(And(
			ContainSubstring("dependent would fail: dependency refused cannot be installed\n"),
			MatchRegexp("(?m)^.*devex install .*js"),
			Not(MatchRegexp("(?m)^.*devex install .*dependent")),
		))
	})

	It("names the refusals in the JSON plan, and fails (#1694)", func() {
		output, err := execute(context.Background(), "js", "dependent", "--format", "json")
		Expect(err).To(MatchError("these applications would fail: refused, dependent"))
		var plan jsonPlan
		Expect(json.Unmarshal([]byte(output), &plan)).To(Succeed())
		apps := map[string]plannedInstall{}
		for _, app := range plan.Apps {
			apps[app.Name] = app
		}
		Expect(apps["js"].Refused).To(BeEmpty())
		Expect(apps["refused"].Refused).To(Equal("tool URL [REDACTED_URL] must be pinned"))
		Expect(apps["refused"].Effects).To(HaveExactElements("pre_install_hooks"))
		Expect(apps["dependent"].Effects).To(BeEmpty())
		Expect(apps["refused"].UnknownEffects).To(BeFalse())
		Expect(apps["refused"].Hooks).To(HaveExactElements(HaveField("Command", "echo before-refused")))
		Expect(apps["dependent"].Refused).To(Equal("dependency refused cannot be installed"))
		Expect(plan.Warnings).To(BeEmpty())
		Expect(plan.Digest).NotTo(BeEmpty())
	})

	It("keeps partial effects unknown in JSON (#1791)", func() {
		Expect(os.WriteFile(filepath.Join(home, ".partial"), nil, 0o600)).To(Succeed())
		_, apps := runJSON("js")
		Expect(apps["js"].UnknownEffects).To(BeTrue())
		Expect(apps["js"].Changes).NotTo(BeEmpty())
	})

	It("reports a slow install preview without refusing the app (#1791)", func() {
		expirePluginPreview()
		Expect(run("js")).To(ContainSubstring("the plugin did not answer within 30s. Try again"))
		plan, apps := runJSON("js")
		Expect(apps["js"].UnknownEffects).To(BeTrue())
		Expect(plan.Warnings).To(ContainElement("preview js: the plugin did not answer within 30s. Try again"))
	})

	It("keeps the note for a plugin that crashes instead of answering", func() {
		Expect(run("crashed")).To(MatchRegexp(`Would install crashed .*; its plugin can't describe its work\)`))
	})

	It("previews an application list of setup with its refusals, and fails (#1694)", func() {
		installPlugin()
		out.Reset()
		viper.Reset()
		cmd := newRootCmd("test", mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, rootOptions{})
		cmd.SetOut(&out)
		cmd.SetErr(GinkgoWriter)
		cmd.SetArgs([]string{"setup", "--dry-run", "--non-interactive", "--config", configFile})
		Expect(cmd.ExecuteContext(context.Background())).To(MatchError("these applications would fail: modules, refused, noted, replaced, dependent"))
		Expect(out.String()).To(And(ContainSubstring("Would install js "), ContainSubstring("refused would fail: tool URL [REDACTED_URL] must be pinned\n")))
	})

	It("downloads no plugin when told not to", func() {
		Expect(run("js", "--skip-plugin-download")).To(MatchRegexp(`Would install js .*can't describe its work\)`))
		Expect(downloads.Load()).To(BeZero())
	})

	It("asks the installed plugin instead of fetching one", func() {
		installPlugin()
		Expect(run("py")).To(And(ContainSubstring(library), ContainSubstring(activation)))
		Expect(downloads.Load()).To(Equal(int32(1)), "only the install above")
		Expect(filepath.Join(home, "ran")).NotTo(BeAnExistingFile())
	})

	It("leaves an installed plugin that is too old alone and asks a cached copy", func() {
		installPlugin()
		version = "2.0.0"
		plugins, err := bootstrap.NewPreviewPlugins(true)
		Expect(err).NotTo(HaveOccurred())
		for minVersion, asked := range map[string]string{"": "1.0.0", "1.0.0": "1.0.0", "2.0.0": "2.0.0"} {
			plugins.Prepare(context.Background(), map[string][]string{"package-manager-mise": {minVersion}})
			metadata, err := plugins.Metadata("package-manager-mise", minVersion)
			Expect(err).NotTo(HaveOccurred())
			Expect(metadata.Version).To(Equal(asked), "when %q is needed", minVersion)
		}
		plugins.Prepare(context.Background(), map[string][]string{"package-manager-mise": {"", "2.0.0", "1.0.0"}})
		metadata, err := plugins.Metadata("package-manager-mise", "2.0.0")
		Expect(err).NotTo(HaveOccurred())
		Expect(metadata.Version).To(Equal("2.0.0"), "the first app doesn't decide for the others")

		// Without a copy that satisfies all of them, the others still get an answer.
		plugins.Prepare(context.Background(), map[string][]string{"package-manager-mise": {"", "3.0.0"}})
		_, err = plugins.Metadata("package-manager-mise", "")
		Expect(err).NotTo(HaveOccurred())
		_, err = plugins.Metadata("package-manager-mise", "3.0.0")
		Expect(err).To(MatchError(bootstrap.ErrPluginNotInstalled))
	})

	It("doesn't fetch a plugin that the organization denies", func() {
		team := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", team)
		Expect(os.WriteFile(filepath.Join(team, "policy.yaml"), []byte("version: '1'\nplugins:\n  deny: [package-manager-mise]\n"), 0o600)).To(Succeed())
		security.ResetOrgPolicyCache()
		DeferCleanup(security.ResetOrgPolicyCache)
		plugins, err := bootstrap.NewPreviewPlugins(true)
		Expect(err).NotTo(HaveOccurred())
		plugins.Prepare(context.Background(), map[string][]string{"package-manager-mise": {""}})
		_, err = plugins.Describe(context.Background(), "package-manager-mise", sdk.NewRequest(sdk.CommandInstall))
		Expect(err).To(MatchError(ContainSubstring("plugins.deny")))
		Expect(downloads.Load()).To(BeZero())
	})

	It("reports the privileges of an app whose system package is listed earlier", func() {
		_, apps := runJSON("py", "py2")
		Expect(apps["py"].Changes).To(ContainElement(HaveField("Target", "libsqlite3-0")))
		Expect(apps["py2"].Changes).NotTo(ContainElement(HaveField("Target", "libsqlite3-0")))
		Expect(apps["py2"].Privileges).To(Equal("system"))
	})

	It("redacts sensitive values", func() {
		text := run("private")
		Expect(text).To(ContainSubstring("Would append [REDACTED_URL] to " + home + "/.bashrc\n"))
		_, apps := runJSON("private")
		Expect(apps["private"].Changes).To(ContainElement(HaveField("Detail", "append [REDACTED_URL]")))
		Expect(text + out.String()).NotTo(ContainSubstring("hunter"))
	})

	DescribeTable("stops when it is cancelled while a plugin answers", func(args ...string) {
		config := strings.Replace(installChangesConfig, "{tool: node}", "{tool: slow}", 1)
		Expect(os.WriteFile(configFile, []byte(config), 0o600)).To(Succeed())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			defer cancel()
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(home, "asked")); err == nil {
					return
				}
			}
		}()
		output, err := execute(ctx, append(args, "js")...)
		Expect(filepath.Join(home, "asked")).To(BeAnExistingFile())
		Expect(err).To(HaveOccurred())
		Expect(output).NotTo(Or(ContainSubstring("Would install"), ContainSubstring(`"digest"`)))
	},
		Entry("as text"),
		Entry("as JSON", "--format", "json"),
	)

	It("puts the changes in the JSON plan, outside its digest", func() {
		plan, apps := runJSON("py", "js", "odd")
		Expect(apps["py"].Changes).To(ContainElement(sdk.PlannedAction{
			Kind: sdk.ActionPackage, Target: "libsqlite3-0", Scope: sdk.ScopeSystem, Detail: "install native runtime dependency libsqlite3.so.0 with apt-get",
		}))
		Expect(strings.Count(out.String(), "append mise activation")).To(Equal(1))
		Expect(apps["py"].UnknownEffects).To(BeFalse())
		Expect(apps["py"].Privileges).To(Equal("system"))
		Expect(apps["js"].Privileges).To(Equal("user"))
		Expect(apps["odd"].UnknownEffects).To(BeTrue())
		Expect(apps["odd"].Privileges).To(Equal("unknown"))
		Expect(plan.Warnings).To(ContainElement("Plugin effects and required privileges are unknown for odd; no hooks were executed."))
		Expect(plan.Warnings).NotTo(ContainElement(agentapi.UnknownEffectsWarning))

		Expect(os.WriteFile(filepath.Join(home, ".ready"), nil, 0o600)).To(Succeed())
		ready, readyApps := runJSON("py", "js", "odd")
		Expect(readyApps["py"].Changes).NotTo(Equal(apps["py"].Changes))
		Expect(ready.Digest).To(Equal(plan.Digest))
	})
})

func expirePluginPreview() {
	original := installpreview.WithTimeout
	DeferCleanup(func() { installpreview.WithTimeout = original })
	installpreview.WithTimeout = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 0)
	}
}
