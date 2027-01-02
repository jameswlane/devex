package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

type maintenanceRecorder struct {
	unsafe     bool
	legacy     bool
	calls      []string
	items      []json.RawMessage
	fail       string
	unattended bool
	results    []sdk.Result
}

func (r *maintenanceRecorder) EnsureMaintenancePlugin(_ context.Context, name string) (sdk.PluginMetadata, error) {
	info := sdk.PluginInfo{Name: name, APIVersion: sdk.APIVersion, Commands: []sdk.PluginCommand{{Name: "update"}, {Name: "upgrade"}}}
	if r.unsafe {
		info.Catalog = &sdk.CatalogPolicy{}
	} else if !r.legacy {
		info.Catalog = &sdk.CatalogPolicy{Maintenance: []string{"update", "upgrade"}}
	}
	return sdk.PluginMetadata{PluginInfo: info}, nil
}

func (r *maintenanceRecorder) RunPluginWithIO(ctx context.Context, name string, req sdk.Request, _ sdk.OperationIO) (sdk.Response, error) {
	parts := []string{name, req.Command}
	if req.Options.Scope != "" {
		parts = append(parts, "--scope="+req.Options.Scope)
	}
	r.items = append(r.items, req.Items...)
	for _, raw := range req.Items {
		var item sdk.PackagesItem
		if json.Unmarshal(raw, &item) == nil && item.ID != "" {
			parts = append(parts, item.ID)
		}
	}
	r.calls = append(r.calls, strings.Join(parts, " "))
	original := sdk.DefaultPrivilegeAdapter
	adapter := &maintenancePlanRecorder{}
	sdk.DefaultPrivilegeAdapter = adapter
	defer func() { sdk.DefaultPrivilegeAdapter = original }()
	if err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Name: "devex-test-not-executed", Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem}}, sdk.OperationIO{}); err != nil {
		return sdk.Response{}, err
	}
	r.unattended = adapter.unattended

	if name == r.fail {
		return sdk.Response{}, errors.New("manager failed")
	}
	return sdk.Response{Results: r.results}, nil
}

// schemaRecorder is a maintenanceRecorder whose installed plugins publish an
// item schema that knows only "id" and "package".
type schemaRecorder struct {
	*maintenanceRecorder
	// replacedByUnsafe updates a plugin that rejects an item to one that
	// accepts it and no longer declares safe maintenance.
	replacedByUnsafe bool
}

func (r schemaRecorder) UpdatePluginForItems(context.Context, string, string, sdk.Request) (bool, error) {
	if !r.replacedByUnsafe || r.unsafe {
		return false, nil
	}
	r.unsafe = true
	return true, nil
}

func (r schemaRecorder) InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata {
	meta, _ := r.EnsureMaintenancePlugin(ctx, "package-manager-npm")
	meta.Version = "0.1.4"
	if r.replacedByUnsafe && r.unsafe {
		meta.Version = "0.2.0"
	}
	return map[string]sdk.PluginMetadata{meta.Name: meta}
}

func (r schemaRecorder) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	text := map[string]any{"type": "string"}
	item := map[string]any{"type": "object", "additionalProperties": r.replacedByUnsafe && r.unsafe, "properties": map[string]any{"id": text, "package": text}}
	data, err := json.Marshal(map[string]any{"properties": map[string]any{"item": item}})
	return sdk.Response{Results: []sdk.Result{{Item: "schema", Status: sdk.StatusPlanned, Data: data}}}, err
}

func (r schemaRecorder) Schemas() *pluginschema.Store {
	return pluginschema.NewStore(GinkgoT().TempDir(), r)
}

// bogusKeyChecker stands in for plugin schemas: it rejects a "bogus" key in
// plugins.yaml settings or in a catalog provider section, as a plugin whose
// schema sets additionalProperties: false would.
type bogusKeyChecker struct {
	asked int
}

func (c *bogusKeyChecker) CheckSettings(_ context.Context, file string, blocks map[string]map[string]any) []pluginschema.Finding {
	c.asked++
	var findings []pluginschema.Finding
	for plugin, block := range blocks {
		if _, ok := block["bogus"]; ok {
			findings = append(findings, pluginschema.Finding{Plugin: plugin, File: file, Field: "plugins." + plugin + "/bogus", Message: `unknown field "bogus"`})
		}
	}
	return findings
}

func (c *bogusKeyChecker) CheckPluginCommand(context.Context, string, string, string, string) []pluginschema.Finding {
	return nil
}

func (c *bogusKeyChecker) CheckProviderSection(_ context.Context, file, app, field, provider string, section map[string]any) []pluginschema.Finding {
	c.asked++
	if _, ok := section["bogus"]; !ok {
		return nil
	}
	return []pluginschema.Finding{{Plugin: "package-manager-" + provider, File: file, App: app, Field: field + "/bogus", Message: `unknown field "bogus"`}}
}

type managerAdapter struct {
	manager *sdk.ExecutableManager
}

func (a managerAdapter) EnsureMaintenancePlugin(ctx context.Context, name string) (sdk.PluginMetadata, error) {
	return a.manager.ListPluginsWithContext(ctx)[name], nil
}

func (a managerAdapter) RunPluginWithIO(ctx context.Context, name string, req sdk.Request, streams sdk.OperationIO) (sdk.Response, error) {
	return a.manager.Run(ctx, name, req, sdk.PluginRunOptions{IO: streams})
}

type maintenancePlanRecorder struct{ unattended bool }

func (r *maintenancePlanRecorder) Run(_ context.Context, plan sdk.ExecutionPlan, _ sdk.OperationIO) error {
	r.unattended = plan.Unattended
	return nil
}

// refusingApt is an APT plugin that refuses the package broken with its whole
// request, and the package pinned on its own.
const refusingApt = `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-apt","version":"1.0.0","api_version":2,"supports_describe":true,"provides":["apt"],"catalog":{"maintenance":["upgrade"]},"commands":[{"name":"install"},{"name":"upgrade"}]}'
 exit 0
fi
request=$(while IFS= read -r line || [ -n "$line" ]; do printf '%s' "$line"; done < "$2")
notes=
case "$request" in
*'"command":"describe"'*) ;;
*) exit 1;;
esac
case "$request" in
*undescribed*) exit 3;;
*broken*)
 for id in git broken; do
  echo "{\"type\":\"result\",\"item\":\"$id\",\"status\":\"failed\",\"error\":\"get option https://me:pass@vendor.test is not allowed\"}" >> "$4"
 done
 exit 1;;
*pinned*) notes=',"notes":["pinned would fail: its key is invalid"]';;
esac
echo "{\"type\":\"result\",\"status\":\"planned\",\"data\":{\"schema_version\":1,\"plugin\":\"package-manager-apt\",\"command\":\"upgrade\",\"already_satisfied\":false,\"actions\":[{\"kind\":\"package\",\"target\":\"git\",\"scope\":\"system\"}]$notes}}" > "$4"
`

var _ = Describe("Package maintenance commands", func() {
	It("preserves the ordinary winget preview and package upgrade with native fields", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		cfg := types.ProviderConfig([]string{"Git.Git", "jqlang.jq"}, map[string]any{"uninstall_command": "other.id", "flags": []string{"--scope=user"}})
		cfg["scope"] = "user"
		cfg["query"] = "git"
		target := newRemovalTarget(context.Background(), types.AppConfig{Name: "Tools", InstallMethod: "winget", ProviderConfig: cfg})
		preview, err := target.previewRemoval(context.Background(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal("remove Git.Git jqlang.jq"))
		packages, key, err := maintenancePackages(types.InstallOption{Provider: "winget", Config: cfg})
		Expect(err).NotTo(HaveOccurred())
		Expect(packages).To(Equal([]string{"Git.Git", "jqlang.jq"}))
		Expect(key.scope).To(Equal("--scope=user"))
	})
	It("asks winget which instance a dry-run removal would change", func() {
		ctx := context.Background()
		config := types.ProviderConfig([]string{"Microsoft.VisualStudio.Community"}, nil)
		config["visual_studio"] = map[string]any{"components": []string{"android"}}
		target := newRemovalTarget(ctx, types.AppConfig{Name: "IDE", InstallMethod: "winget", InstallScope: "system", ProviderConfig: config})
		const command = `setup.exe uninstall --installPath "C:\VS IDE" --quiet --norestart`
		plugins := testhelper.NewWingetSource(GinkgoT().TempDir(), true)
		plugins.Describe = func(name string, req sdk.Request) (sdk.Description, error) {
			Expect(name).To(Equal("package-manager-winget"))
			Expect(req.Command).To(Equal(sdk.CommandUninstall))
			Expect(req.Options.Scope).To(Equal("system"))
			Expect(string(req.Items[0])).To(ContainSubstring("android"))
			return sdk.Description{
				Actions: []sdk.PlannedAction{{Detail: command}},
				Notes:   []string{"System scope requires Run as administrator. A restart may be needed.", "Component: android", command},
			}, nil
		}
		preview, err := target.previewRemoval(ctx, plugins)
		Expect(err).NotTo(HaveOccurred())
		Expect(preview).To(Equal(command + "\n  System scope requires Run as administrator. A restart may be needed.\n  Component: android"))
		_, err = target.previewRemoval(ctx, testhelper.NewWingetSource(GinkgoT().TempDir(), false))
		Expect(err).To(MatchError(ContainSubstring("does not understand \"visual_studio\"")))
		resp := sdk.Response{Results: []sdk.Result{{Item: "IDE", Status: sdk.StatusRemoved}}}
		Expect(target.removed(false, resp)).To(BeTrue())
		resp.Results[0].Status = sdk.StatusNotInstalled
		Expect(target.removed(true, resp)).To(BeFalse())

		By("not promising a removal when winget is too slow to describe it (#1791)")
		plugins.Describe = func(string, sdk.Request) (sdk.Description, error) { return sdk.Description{}, context.DeadlineExceeded }
		expirePluginPreview()
		preview, err = target.previewRemoval(ctx, plugins)
		Expect(preview).To(BeEmpty())
		Expect(err).To(MatchError("the plugin did not answer within 30s. Try again"))
	})

	It("distinguishes a killed uninstall preview from cancellation (#1791)", func() {
		target := newRemovalTarget(context.Background(), types.AppConfig{Name: "Tool", InstallMethod: types.InstallMethodVendor, ProviderConfig: map[string]any{"url": "https://vendor.test/Tool.dmg"}})
		plugins := testhelper.NewWingetSource(GinkgoT().TempDir(), true)
		plugins.Describe = func(string, sdk.Request) (sdk.Description, error) { return sdk.Description{}, context.DeadlineExceeded }
		expirePluginPreview()
		Expect(target.previewRemoval(context.Background(), plugins)).To(ContainSubstring("the plugin did not answer within 30s. Try again"))
		plugins.Describe = func(string, sdk.Request) (sdk.Description, error) { return sdk.Description{}, &exec.ExitError{} }
		Expect(target.previewRemoval(context.Background(), plugins)).To(ContainSubstring("could not be asked"))
		if runtime.GOOS != "windows" {
			exit := exec.CommandContext(context.Background(), "/bin/sh", "-c", "exit 1").Run()
			Expect(exit).To(HaveOccurred())
			plugins.Describe = func(string, sdk.Request) (sdk.Description, error) {
				return sdk.Description{}, fmt.Errorf("%w: Tool: policy rejected this", exit)
			}
			_, err := target.previewRemoval(context.Background(), plugins)
			Expect(err).To(MatchError("policy rejected this"))
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := target.previewRemoval(ctx, plugins)
		Expect(err).To(MatchError(context.Canceled))
		expired, stop := context.WithTimeout(context.Background(), 0)
		defer stop()
		_, err = target.previewRemoval(expired, plugins)
		Expect(err).To(MatchError(context.DeadlineExceeded))
	})

	It("shows what a vendor download's plugin says about a removal", func() {
		ctx := context.Background()
		target := newRemovalTarget(ctx, types.AppConfig{Name: "Tool", InstallMethod: types.InstallMethodVendor, ProviderConfig: map[string]any{"url": "https://vendor.test/Tool.dmg"}})
		plugins := testhelper.NewWingetSource(GinkgoT().TempDir(), true)
		plugins.Describe = func(name string, req sdk.Request) (sdk.Description, error) {
			Expect(name).To(Equal("package-manager-vendor"))
			Expect(req.Command).To(Equal(sdk.CommandUninstall))
			return sdk.Description{Actions: []sdk.PlannedAction{{Target: "Tool"}}, Notes: []string{"DevEx did not install Tool."}}, nil
		}
		Expect(target.previewRemoval(ctx, plugins)).To(Equal(target.preview() + "\n  DevEx did not install Tool."))
		plugins.Describe = func(string, sdk.Request) (sdk.Description, error) {
			return sdk.Description{Notes: []string{"DevEx leaves WSL."}}, nil
		}
		Expect(target.previewRemoval(ctx, plugins)).To(Equal("nothing to remove\n  DevEx leaves WSL."))
		plugins.Describe = func(string, sdk.Request) (sdk.Description, error) {
			return sdk.Description{}, sdk.ErrDescribeUnsupported
		}
		Expect(target.previewRemoval(ctx, plugins)).To(ContainSubstring("could not be asked"))
	})

	It("hides quoted plugin secrets in upgrade and removal previews", func() {
		const command = `package-manager-demo upgrade --token="first second" "two words"`
		op, err := planPluginStep("demo", command)
		Expect(err).NotTo(HaveOccurred())
		target := removalTarget{app: types.AppConfig{InstallMethod: "plugin"}, command: command}
		for _, shown := range []string{maintenanceInvocation(op), target.preview()} {
			Expect(shown).To(And(ContainSubstring("--token=[redacted]"), ContainSubstring("two words")))
			Expect(shown).NotTo(Or(ContainSubstring("first"), ContainSubstring("second")))
		}
	})

	var settings config.CrossPlatformSettings
	var out, diagnostics bytes.Buffer
	var recorder *maintenanceRecorder
	var initialized int
	app := func(name, manager, pkg string) types.CrossPlatformApp {
		cfg := map[string]any{}
		if pkg != "" {
			cfg["packages"] = []string{pkg}
		}
		return types.CrossPlatformApp{Name: name, Category: "Tools", Default: true, Install: []types.InstallOption{{Provider: manager, Config: cfg}}}
	}
	appWithFlags := func(name, manager string, packages, flags []string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Category: "Tools", Default: true,
			Install: []types.InstallOption{{
				Provider: manager,
				Config:   map[string]any{"packages": packages, "options": map[string]any{"flags": flags}},
			}},
		}
	}
	run := func(action string, args ...string) error {
		cmd := newPackageMaintenanceCmdWithRepo(action, nil, settings, nil)
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		cmd.SetArgs(append([]string{}, args...))
		return cmd.Execute()
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		testhelper.SetProfileEnv(GinkgoT(), testhost.TempDir(GinkgoT()))
		settings = config.CrossPlatformSettings{Terminal: config.TerminalApplicationsConfig{Utilities: []types.CrossPlatformApp{app("Git", "apt", "git"), app("Curl", "apt", "curl"), app("Editor", "dnf", "editor")}}}
		recorder = &maintenanceRecorder{}
		initialized = 0
		out.Reset()
		diagnostics.Reset()
		old := maintenanceExecutor
		DeferCleanup(func() { maintenanceExecutor = old })
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			initialized++
			return recorder, nil
		}
	})
	It("keeps user and default upgrades separate (#1619)", func() {
		settings.Terminal.Utilities[0].Install[0].Scope = "user"
		Expect(run("upgrade", "Git", "Curl")).To(Succeed(), diagnostics.String())
		Expect(recorder.calls).To(ConsistOf("package-manager-apt upgrade --scope=user git", "package-manager-apt upgrade curl"))
	})

	It("sends npm and pnpm upgrades the package in a structured item, not the app name", func() {
		for _, provider := range []string{"npm", "pnpm"} {
			recorder.calls, recorder.items = nil, nil
			settings.Terminal.Utilities = []types.CrossPlatformApp{{
				Name: "TypeScript", Category: "Development",
				Install: []types.InstallOption{{Provider: provider, Config: map[string]any{"package": "typescript"}}},
			}}
			Expect(run("upgrade", "TypeScript")).To(Succeed(), diagnostics.String())
			Expect(recorder.calls).To(Equal([]string{"package-manager-" + provider + " upgrade TypeScript"}))
			Expect(recorder.items).To(HaveLen(1))
			var item map[string]any
			Expect(json.Unmarshal(recorder.items[0], &item)).To(Succeed())
			Expect(item).To(HaveKeyWithValue("id", "TypeScript"))
			Expect(item).To(HaveKeyWithValue("package", "typescript"))
		}
	})
	It("upgrades the other apps when an old plugin does not know a field of one", func() {
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			return schemaRecorder{maintenanceRecorder: recorder}, nil
		}
		npm := func(name string, cfg map[string]any) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Category: "Tools", Install: []types.InstallOption{{Provider: "npm", Config: cfg}}}
		}
		settings.Terminal.Utilities = []types.CrossPlatformApp{
			npm("Mcode", map[string]any{"package": "mcode", "allow_scripts": []string{"native"}}),
			npm("TypeScript", map[string]any{"package": "typescript"}),
		}
		Expect(run("upgrade", "Mcode", "TypeScript")).To(MatchError(ContainSubstring("upgrade failed")))
		Expect(diagnostics.String()).To(And(ContainSubstring("Mcode: package-manager-npm 0.1.4"), ContainSubstring("allow_scripts")))
		Expect(recorder.calls).To(Equal([]string{"package-manager-npm upgrade TypeScript"}))
	})
	It("refuses an upgrade when the updated plugin no longer declares it safe", func() {
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			return schemaRecorder{maintenanceRecorder: recorder, replacedByUnsafe: true}, nil
		}
		settings.Terminal.Utilities = []types.CrossPlatformApp{{Name: "Mcode", Category: "Tools", Install: []types.InstallOption{{
			Provider: "npm", Config: map[string]any{"package": "mcode", "allow_scripts": []string{"native"}},
		}}}}
		Expect(run("upgrade", "Mcode")).To(MatchError(ContainSubstring("does not declare safe upgrade")))
		Expect(recorder.calls).To(BeEmpty())
	})
	It("refuses to upgrade to a download URL the organization policy denies", func() {
		teamDir := filepath.Join(GinkgoT().TempDir(), "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte("version: '1'\nsources:\n  deny: [https://blocked.example/]\n"), 0o600)).To(Succeed())
		security.ResetOrgPolicyCache()
		DeferCleanup(security.ResetOrgPolicyCache)
		policytest.Use(policytest.Schemas{"package-manager-curlpipe": {Item: policytest.Object(map[string]any{"url": policytest.Source("url")})}})
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, types.CrossPlatformApp{
			Name: "Tool", Category: "Tools",
			Install: []types.InstallOption{{Provider: "curlpipe", Config: map[string]any{"url": "https://blocked.example/tool.sh"}}},
		})
		Expect(run("upgrade", "Tool")).To(MatchError(ContainSubstring("upgrade failed")))
		Expect(diagnostics.String()).To(ContainSubstring("sources.deny"))
		Expect(recorder.calls).To(BeEmpty())
	})

	It("refreshes each selected manager once without package arguments", func() {
		Expect(run("update", "--categories", "tools")).To(Succeed())
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt update", "package-manager-dnf update"}))
	})
	It("upgrades only selected packages and deduplicates selections", func() {
		Expect(run("upgrade", "Git", "git")).To(Succeed())
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade git"}))
	})
	It("leaves out the application that a saved choice left out, unless it was installed before (#179)", func() {
		viper.Set("conflict_choices", []any{map[string]any{"keep": "Git", "leave_out": "Curl"}})
		Expect(run("upgrade", "Git", "Curl", "--dry-run")).To(Succeed())
		Expect(out.String()).To(SatisfyAll(ContainSubstring(`"upgrade" "git"`), Not(ContainSubstring(`"curl"`)), ContainSubstring("Left out Curl")))

		repo := mocks.NewMockRepository()
		Expect(repo.Set(inventory.ReceiptKey("Curl"), `{"channel":"apt","manager":"apt"}`)).To(Succeed())
		cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, nil)
		out.Reset()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"Git", "Curl", "--dry-run"})
		_ = cmd.Execute()
		Expect(out.String()).NotTo(ContainSubstring("Left out Curl"))
	})
	It("previews the same exact plugin command without initializing the runtime", func() {
		Expect(run("upgrade", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`devex-plugin-package-manager-apt "upgrade" "git"`))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	})
	It("gives the plugin's reason for refusing an upgrade in a dry run, and fails (#1694)", func() {
		if runtime.GOOS == "windows" {
			Skip("the fake plugin is a POSIX script")
		}
		home, err := os.UserHomeDir()
		Expect(err).NotTo(HaveOccurred())
		dir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "devex-plugin-package-manager-apt"), []byte(refusingApt), 0o700)).To(Succeed()) //nolint:gosec // test plugin fixture
		preview := func(apps ...string) error {
			out.Reset()
			diagnostics.Reset()
			settings.Terminal.Utilities = nil
			for _, name := range apps {
				settings.Terminal.Utilities = append(settings.Terminal.Utilities, app(name, "apt", name))
			}
			return run("upgrade", append(apps, "--dry-run")...)
		}

		By("refusing one of the packages")
		Expect(preview("git", "pinned")).To(MatchError(ContainSubstring("apt upgrade: pinned: its key is invalid")))
		Expect(diagnostics.String()).To(ContainSubstring("apt upgrade: pinned: its key is invalid"))
		Expect(out.String()).To(ContainSubstring(`"upgrade" "git" "pinned"`))

		By("refusing the whole operation")
		Expect(preview("git", "broken")).To(MatchError(ContainSubstring("apt upgrade: get option [REDACTED_URL] is not allowed")))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))

		By("accepting what the plugin accepts or can't describe")
		Expect(preview("git")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`"upgrade" "git"`))
		Expect(preview("undescribed")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`"upgrade" "undescribed"`))

		By("refusing an operation the plugin does not declare safe")
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("git", "apt", "git")}
		Expect(run("update", "git", "--dry-run")).To(MatchError(ContainSubstring("does not declare safe update")))

		By("keeping the upgrade in the plan when its preview times out (#1791)")
		expirePluginPreview()
		Expect(preview("git")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("apt: the plugin did not answer within 30s. Try again"), ContainSubstring(`"upgrade" "git"`)))
		Expect(initialized).To(BeZero())
	})
	It("reports how to update a maintenance plugin still missing catalog metadata", func() {
		recorder.legacy = true
		Expect(run("upgrade", "Git")).To(MatchError(ContainSubstring("devex plugin update package-manager-apt")))
		Expect(recorder.calls).To(BeEmpty())
	})
	It("refuses an installed plugin that has the command but lacks the advertised safety guarantee", func() {
		recorder.unsafe = true
		Expect(run("upgrade", "Git")).To(MatchError(ContainSubstring("does not declare safe upgrade")))
		Expect(recorder.calls).To(BeEmpty())
	})
	It("refuses an outdated v1 APT plugin before executing upgrade", func() {
		dir := testhost.TempDir(GinkgoT())
		logPath := filepath.Join(dir, "calls")
		GinkgoT().Setenv("DEVEX_TEST_CALL_LOG", logPath)
		srcDir := GinkgoT().TempDir()
		src := `package main
import ("fmt"; "os"; "strings")
func main() {
	if len(os.Args) > 1 && os.Args[1] == "--plugin-info" {
		fmt.Println("{\"name\":\"package-manager-apt\",\"version\":\"old\",\"commands\":[{\"name\":\"upgrade\"}]}")
		return
	}
	f, _ := os.OpenFile(os.Getenv("DEVEX_TEST_CALL_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if f != nil {
		_, _ = f.WriteString(strings.Join(os.Args[1:], " ") + "\n")
		_ = f.Close()
	}
	os.Exit(1)
}
`
		Expect(os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0o600)).To(Succeed())
		pluginBin := testhelper.Executable(dir, "devex-plugin-package-manager-apt")
		build := exec.CommandContext(context.Background(), "go", "build", "-o", pluginBin, "main.go")
		build.Dir = srcDir
		buildOut, buildErr := build.CombinedOutput()
		Expect(buildErr).NotTo(HaveOccurred(), string(buildOut))
		manager := sdk.NewExecutableManager(dir)
		maintenanceExecutor = func(context.Context, pluginBootstrapProvider) (packageMaintenanceExecutor, error) {
			return managerAdapter{manager}, nil
		}
		Expect(run("upgrade", "Git")).To(MatchError(ContainSubstring("outdated protocol API version")))
		Expect(logPath).NotTo(BeAnExistingFile())
	})
	DescribeTable("prints the exact selected-upgrade plugin argv for each manager", func(manager, verb string) {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Selected", manager, "git")}
		Expect(run("upgrade", "Selected", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Plugin invocation: devex-plugin-package-manager-" + manager + " " + `"` + verb + `" "git"` + "\n"))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	}, Entry("APT", "apt", "upgrade"), Entry("DNF", "dnf", "upgrade"), Entry("Zypper", "zypper", "upgrade"), Entry("XBPS", "xbps", "upgrade"), Entry("Eopkg", "eopkg", "upgrade"), Entry("Snap", "snap", "upgrade"), Entry("Nixpkgs", "nixpkgs", "upgrade"), Entry("Mac App Store", "mas", "upgrade"), Entry("winget", "winget", "upgrade"))
	DescribeTable("prints the exact metadata-refresh argv without packages", func(manager string) {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Selected", manager, "git")}
		Expect(run("update", "Selected", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Plugin invocation: devex-plugin-package-manager-" + manager + ` "update"` + "\n"))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	}, Entry("APT", "apt"), Entry("DNF", "dnf"), Entry("Zypper", "zypper"), Entry("XBPS", "xbps"), Entry("Eopkg", "eopkg"), Entry("Emerge", "emerge"), Entry("APK", "apk"), Entry("winget", "winget"))
	It("rejects a Mac App Store refresh because the App Store has no local index", func() {
		settings.Terminal.Utilities = []types.CrossPlatformApp{app("Xcode", "mas", "497799835")}
		Expect(run("update", "Xcode", "--dry-run")).To(MatchError(ContainSubstring(`manager "mas" does not support safe update`)))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
	})
	It("prints no native command for a structured mise item, since only the plugin knows its tools", func() {
		settings.Terminal.Utilities = []types.CrossPlatformApp{{Name: "Node.js", Install: []types.InstallOption{{
			Provider: "mise",
			Config:   map[string]any{"tools": []any{map[string]any{"tool": "node", "version": "lts"}}},
		}}}}
		Expect(run("upgrade", "Node.js", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Plugin invocation: devex-plugin-package-manager-mise"))
		Expect(out.String()).NotTo(ContainSubstring("Native invocation"))
	})
	DescribeTable("keeps Docker Desktop terms out of an upgrade from an old receipt", func(flags []string, recorded, scope string) {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		old := appWithFlags("Docker", "winget", []string{"Docker.DockerDesktop"}, flags)
		old.Install[0].Scope = recorded
		current := app("Docker", "winget", "Docker.DockerDesktop")
		current.Install[0].SystemRequirements.DockerDesktop = true
		current.Install[0].Config["leave_terms"] = true
		resolved := currentDownloadPin(current, old)
		ops, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{resolved})
		Expect(failures).To(BeEmpty())
		Expect(ops).To(HaveLen(1))
		req, err := maintenanceRequest(ops[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Items).To(HaveLen(1))
		Expect(req.Items[0]).To(MatchJSON(`{"id":"Docker","packages":["Docker.DockerDesktop"],"leave_terms":true}`))
		Expect(req.Options.Scope).To(Equal(scope))
		Expect(current.Install[0].Scope).To(BeEmpty())
		old.Install[0].ID, current.Install[0].ID = "Desktop", "desktop"
		Expect(currentDownloadPin(current, old).SelectedOption().Scope).To(Equal(scope))
	},
		Entry("without a scope", nil, "", ""),
		Entry("with a scope flag", []string{"--scope=machine"}, "", "machine"),
		Entry("with a recorded scope", nil, "system", "system"),
		Entry("with a flag over the recorded scope", []string{"--scope", "user"}, "system", "user"),
	)
	It("keeps the winget source alongside Docker Desktop terms on upgrade", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		old := appWithFlags("Docker", "winget", []string{"Docker.DockerDesktop"}, []string{"--source", "Private"})
		current := app("Docker", "winget", "Docker.DockerDesktop")
		current.Install[0].SystemRequirements.DockerDesktop = true
		current.Install[0].Config["leave_terms"] = true
		ops, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{currentDownloadPin(current, old)})
		Expect(failures).To(BeEmpty())
		Expect(ops).To(HaveLen(1))
		req, err := maintenanceRequest(ops[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Items[0]).To(MatchJSON(`{"id":"Docker","packages":["Docker.DockerDesktop"],"leave_terms":true,"options":{"source":"Private"}}`))
		Expect(current.Install[0].Config).NotTo(HaveKey("options"))

		current.Install[0].Config = nil
		Expect(currentDownloadPin(current, old).SelectedOption().Flags()).To(Equal([]string{"--source=Private"}))
	})
	It("keeps the cask name of an older Docker receipt", func() {
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		current := app("Docker", "brew", "docker-desktop")
		current.Install[0].SystemRequirements.DockerDesktop = true
		resolved := currentDownloadPin(current, app("Docker", "brew", "docker"))
		Expect(resolved.SelectedOption().Packages()).To(Equal([]string{"docker"}))
	})
	It("upgrades the packages a structured definition installs and keeps winget scope", func() {
		structured := appWithFlags("Docker", "winget", []string{"Docker.DockerDesktop"}, []string{"--scope=machine"})
		second := appWithFlags("Git", "winget", []string{"Git.Git"}, []string{"--scope", "machine"})
		settings.Terminal.Utilities = []types.CrossPlatformApp{structured, second}
		Expect(run("upgrade", "Docker", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=machine" "Docker.DockerDesktop" "Git.Git"` + "\n"))
	})
	It("keeps winget catalog scope on upgrades unless a flag overrides it", func() {
		chrome := appWithFlags("Chrome", "winget", []string{"Google.Chrome"}, nil)
		editor := appWithFlags("Editor", "winget", []string{"Microsoft.VisualStudioCode"}, []string{"--scope=user"})
		chrome.Install[0].Scope = "system"
		editor.Install[0].Scope = "system"
		settings.Terminal.Utilities = []types.CrossPlatformApp{chrome, editor}
		Expect(run("upgrade", "Chrome", "Editor", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`"upgrade" "--scope=system" "Google.Chrome"`))
		Expect(out.String()).To(ContainSubstring(`"upgrade" "--scope=user" "Microsoft.VisualStudioCode"`))
	})
	It("keeps an explicit winget source on upgrades without applying it to other apps", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		ops, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{
			appWithFlags("Editor", "winget", []string{"Example.Editor"}, []string{"-s", "Private Apps", "--scope=user"}),
			appWithFlags("Git", "winget", []string{"Git.Git"}, []string{"--scope=user"}),
		})
		Expect(failures).To(BeEmpty())
		Expect(ops).To(HaveLen(2))
		Expect(ops[0].args).To(Equal([]string{"upgrade", "--scope=user", "Git.Git"}))
		Expect(ops[1].args).To(Equal([]string{"upgrade", "--scope=user", "--source=Private Apps", "Example.Editor"}))
		req, err := maintenanceRequest(ops[1])
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Items[0]).To(MatchJSON(`{"id":"Example.Editor","packages":["Example.Editor"],"options":{"scope":"user","source":"Private Apps"}}`))
	})

	It("rejects competing winget sources on an upgrade", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		app := appWithFlags("Git", "winget", []string{"Git.Git"}, []string{"--source=a", "-s", "b"})
		_, _, err := maintenancePackages(app.SelectedOption())
		Expect(err).To(MatchError(ContainSubstring("only one winget --source")))
	})

	It("groups winget upgrades separately by scope", func() {
		machine := appWithFlags("Docker", "winget", []string{"Docker.DockerDesktop"}, []string{"--scope=machine"})
		user := appWithFlags("JQ", "winget", []string{"jqlang.jq"}, []string{"--scope=user"})
		unscoped := app("Git", "winget", "Git.Git")
		settings.Terminal.Utilities = []types.CrossPlatformApp{machine, user, unscoped}
		Expect(run("upgrade", "Docker", "JQ", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "Git.Git"` + "\n"))
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=machine" "Docker.DockerDesktop"` + "\n"))
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=user" "jqlang.jq"` + "\n"))
	})
	It("rejects conflicting winget scopes and accepts repeated identical scopes", func() {
		conflicting := appWithFlags("Docker", "winget", []string{"Docker.DockerDesktop"}, []string{"--scope=user", "--scope=machine"})
		repeated := appWithFlags("JQ", "winget", []string{"jqlang.jq"}, []string{"--scope=user", "--scope", "user"})
		settings.Terminal.Utilities = []types.CrossPlatformApp{conflicting, repeated}
		Expect(run("upgrade", "Docker", "--dry-run")).To(MatchError(ContainSubstring(`conflicting --scope values "user" and "machine"`)))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
		out.Reset()
		Expect(run("upgrade", "JQ", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(`Plugin invocation: devex-plugin-package-manager-winget "upgrade" "--scope=user" "jqlang.jq"` + "\n"))
	})
	It("refuses a structured Zypper pattern upgrade instead of upgrading a package", func() {
		pattern := appWithFlags("Devel", "zypper", []string{"devel_basis"}, []string{"--type=pattern"})
		settings.Terminal.Utilities = []types.CrossPlatformApp{pattern}
		Expect(run("upgrade", "Devel", "--dry-run")).To(MatchError(ContainSubstring("unsafe package identifier")))
		Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
	})
	It("rejects an unsupported flag on a structured definition", func() {
		bad := appWithFlags("Git", "apt", []string{"git"}, []string{"--allow-unauthenticated"})
		settings.Terminal.Utilities = []types.CrossPlatformApp{bad}
		Expect(run("upgrade", "Git", "--dry-run")).To(MatchError(ContainSubstring("unsupported apt package option")))
	})
	It("reports unsupported managers without broadening package scope", func() {
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, app("World", "emerge", "world"))
		Expect(run("upgrade")).To(MatchError(ContainSubstring("does not support safe upgrade")))
		Expect(recorder.calls).To(HaveLen(2))
		Expect(diagnostics.String()).To(ContainSubstring("World"))
	})
	It("continues after a manager failure and returns a failing result", func() {
		recorder.fail = "package-manager-apt"
		Expect(run("upgrade")).To(MatchError(ContainSubstring("manager failed")))
		Expect(recorder.calls).To(HaveLen(2))
		Expect(out.String()).To(ContainSubstring("dnf upgrade succeeded"))
	})
	It("honors CI unattended execution", func() {
		GinkgoT().Setenv("CI", "true")
		Expect(run("upgrade", "Git")).To(Succeed())
		Expect(recorder.unattended).To(BeTrue())
	})
	It("forwards the non-interactive flag through the SDK context", func() {
		GinkgoT().Setenv("CI", "")
		Expect(run("upgrade", "Git", "--non-interactive")).To(Succeed())
		Expect(recorder.unattended).To(BeTrue())
	})
	It("rejects invalid selections before initialization", func() {
		Expect(run("upgrade", "unknown")).NotTo(Succeed())
		Expect(initialized).To(BeZero())
		Expect(run("update", "Git", "--categories", "Tools")).NotTo(Succeed())
		Expect(initialized).To(BeZero())
	})
	It("rejects --config files with a null applications key before initialization", func() {
		path := filepath.Join(GinkgoT().TempDir(), "null.yaml")
		Expect(os.WriteFile(path, []byte("applications:\n"), 0o600)).To(Succeed())
		viper.Set("config", path)
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		err := run("upgrade")
		Expect(err).To(MatchError(And(ContainSubstring(filepath.Base(path)), ContainSubstring("no applications list"))))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	})
	DescribeTable("rejects a null applications key in the standard config before initialization", func(action string) {
		path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(path, []byte("applications:\n"), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		err := run(action)
		Expect(err).To(MatchError(And(
			ContainSubstring(filepath.Base(path)),
			ContainSubstring("no value"),
			ContainSubstring("applications: []"),
		)))
		Expect(initialized).To(BeZero())
		Expect(recorder.calls).To(BeEmpty())
	},
		Entry("update", "update"),
		Entry("upgrade", "upgrade"),
	)
	Describe("plugin-owned configuration", func() {
		var checker *bogusKeyChecker
		BeforeEach(func() {
			checker = &bogusKeyChecker{}
			old := maintenancePluginSchemas
			DeferCleanup(func() { maintenancePluginSchemas = old })
			maintenancePluginSchemas = func(string, pluginBootstrapProvider) config.PluginSchemaChecker { return checker }
		})
		It("refuses an unknown plugins.yaml key before planning, like install", func() {
			settings.Plugins = map[string]map[string]any{"package-manager-apt": {"bogus": true}}
			for _, action := range []string{"update", "upgrade"} {
				err := run(action, "Git")
				Expect(err).To(MatchError(ContainSubstring(`plugins.package-manager-apt/bogus: unknown field "bogus"`)))
				Expect(run(action, "Git", "--dry-run")).To(MatchError(ContainSubstring("plugin configuration is invalid")))
			}
			Expect(initialized).To(BeZero())
			Expect(recorder.calls).To(BeEmpty())
			Expect(out.String()).NotTo(ContainSubstring("Plugin invocation"))
		})
		It("refuses an unknown key in a catalog provider section", func() {
			bad := app("Git", "apt", "git")
			bad.Install[0].Config["bogus"] = true
			settings.Terminal.Utilities[0] = bad
			Expect(run("upgrade", "Curl")).To(MatchError(ContainSubstring(`Git install[0].apt/bogus: unknown field "bogus"`)))
			Expect(initialized).To(BeZero())
		})
		It("runs when the plugins accept the configuration", func() {
			settings.Plugins = map[string]map[string]any{"package-manager-apt": {}}
			Expect(run("upgrade", "Git")).To(Succeed())
			Expect(checker.asked).NotTo(BeZero())
			Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade git"}))
		})
	})
	It("stops on canceled contexts before any plugin execution", func() {
		cmd := newPackageMaintenanceCmdWithRepo("upgrade", nil, settings, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		Expect(cmd.Execute()).NotTo(Succeed())
		Expect(initialized).To(BeZero())
	})
	It("skips self-updating applications for both update and upgrade without failing", func() {
		claude := types.CrossPlatformApp{
			Name:     "Claude Code",
			Category: "AI Coding Agents",
			Default:  false,
			Install: []types.InstallOption{{
				Provider:     "curlpipe",
				Scope:        "user",
				SelfUpdating: true,
				Config:       map[string]any{"url": "https://claude.ai/install.sh"},
			}},
		}
		settings.Terminal.Utilities = append(settings.Terminal.Utilities, claude)

		Expect(run("update", "Claude Code")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(recorder.calls).To(BeEmpty())
		Expect(initialized).To(BeZero())

		out.Reset()
		diagnostics.Reset()
		Expect(run("upgrade", "Claude Code")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(recorder.calls).To(BeEmpty())
		Expect(initialized).To(BeZero())

		out.Reset()
		diagnostics.Reset()
		Expect(run("upgrade", "Claude Code", "Git")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(recorder.calls).To(Equal([]string{"package-manager-apt upgrade git"}))

		out.Reset()
		diagnostics.Reset()
		recorder.calls = nil
		Expect(run("update", "Claude Code", "Git", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Claude Code manages its own updates; skipped\n"))
		Expect(out.String()).To(ContainSubstring(`devex-plugin-package-manager-apt "update"`))
		Expect(recorder.calls).To(BeEmpty())
	})
	It("requires system scope before dropping Visual Studio fields for a package upgrade", func() {
		for _, scope := range []string{"", "user"} {
			opt := types.InstallOption{Provider: "winget", Scope: scope, Config: map[string]any{"packages": []string{"Microsoft.VisualStudio.Community"}, "visual_studio": map[string]any{"components": []string{"android"}}}}
			_, _, err := maintenancePackages(opt)
			Expect(err).To(MatchError(ContainSubstring("scope: system")))
		}
	})
	It("upgrades the Visual Studio package at system scope through ordinary winget", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		opt := types.InstallOption{Provider: "winget", Scope: "system", Config: map[string]any{"packages": []string{"Microsoft.VisualStudio.Community"}, "visual_studio": map[string]any{"components": []string{"android"}}}}
		plan, _, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{{Name: "IDE", Install: []types.InstallOption{opt}}})
		Expect(failures).To(BeEmpty())
		Expect(plan).To(HaveLen(1))
		req, err := maintenanceRequest(plan[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(req.Options.Scope).To(Equal("system"))
		Expect(req.Items[0]).To(MatchJSON(`{"id":"Microsoft.VisualStudio.Community","packages":["Microsoft.VisualStudio.Community"],"options":{"scope":"system"}}`))
	})
	It("rejects shell commands and empty identifiers without a global upgrade", func() {
		plan, skipped, failures := planPackageMaintenance("upgrade", []types.CrossPlatformApp{app("bad", "apt", "git; touch marker"), app("empty", "dnf", "")})
		Expect(plan).To(BeEmpty())
		Expect(skipped).To(BeEmpty())
		Expect(failures).To(HaveLen(2))
	})
	It("rejects snap update because it upgrades packages instead of metadata", func() {
		plan, skipped, failures := planPackageMaintenance("update", []types.CrossPlatformApp{app("snap", "snap", "example")})
		Expect(plan).To(BeEmpty())
		Expect(skipped).To(BeEmpty())
		Expect(failures).To(HaveLen(1))
	})
})
