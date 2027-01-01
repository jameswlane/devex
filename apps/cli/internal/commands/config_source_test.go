package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

type unwritableSource struct{ types.Repository }

func (r unwritableSource) Set(key, value string) error {
	if key == inventory.ConfigKey("drop") {
		return errors.New("marker write failed")
	}
	return r.Repository.Set(key, value)
}

var _ = Describe("Configuration source", func() {
	const (
		drop           = "drop"
		tool           = "My Tool"
		slug           = "my-tool"
		alias          = "mytool"
		notice         = " is no longer in "
		middle         = "middle"
		binaryKey      = "installed_binary"
		nonInteractive = "non-interactive"
		rollbackFlag   = "--rollback-on-failure"
		dryRun         = "dry-run"
	)
	var repo types.Repository
	var settings config.CrossPlatformSettings
	var path, binary string
	var out, diagnostics bytes.Buffer
	var prepared bool
	app := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Utilities", Description: "test", Install: []types.InstallOption{{Provider: "script", Config: map[string]any{"options": map[string]any{"command": "test-" + name}}}}}
	}
	list := func(names ...string) {
		GinkgoHelper()
		viper.Set("applications", append([]string{}, names...))
	}
	track := func(name string) {
		GinkgoHelper()
		Expect(repo.AddApp(name)).To(Succeed())
		Expect(repo.Set(inventory.ConfigKey(name), path)).To(Succeed())
	}
	run := func(cmd *cobra.Command, args ...string) error {
		out.Reset()
		diagnostics.Reset()
		cmd.SetArgs(append([]string{}, args...))
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		return cmd.Execute()
	}
	install := func(args ...string) error { return run(NewInstallCmdWithPluginProvider(repo, settings, nil), args...) }
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home := testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		path = filepath.Join(home, "source.yaml")
		Expect(os.WriteFile(path, []byte("applications: []"), 0600)).To(Succeed())
		viper.SetConfigFile(path)
		viper.Set(nonInteractive, true)
		viper.Set("offline", true)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		list()
		binary = testhelper.Executable(home, "installed-tool")
		folder, err := os.OpenRoot(home)
		Expect(err).NotTo(HaveOccurred())
		defer folder.Close()
		Expect(folder.WriteFile(filepath.Base(binary), nil, 0700)).To(Succeed())
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{app(drop), app(tool)}}
		settings.ApplicationOverrides[1].Install[0].Config["options"] = map[string]any{"command": alias}
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = oldPrepare, oldInstall })
		prepared = false
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { prepared = true; return nil }
		installApplication = func(context.Context, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) error {
			return nil
		}
	})
	It("rejects uninstall without an inventory before resolving a comma name", func() {
		Expect(run(NewUninstallCmd(nil, settings), "--app", "a,b", "--force")).To(MatchError(ContainSubstring("inventory unavailable")))
	})
	It("never splits a repeated --app or redirects it to a different application with the same slug", func() {
		const pair = "a,b"
		DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return removableInstaller{} }))
		settings.ApplicationOverrides = nil
		for _, name := range []string{"a", "b", "a-b", pair} {
			a := app(name)
			a.Install = []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"fixture"}}}}
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, a)
			track(name)
		}
		remove := func(flag string) error { return run(NewUninstallCmd(repo, settings), flag, pair, "--force") }
		Expect(remove("--app")).To(Succeed())
		Expect(repo.ListApps()).To(HaveLen(3))
		settings.ApplicationOverrides = settings.ApplicationOverrides[:3]
		Expect(remove("--app")).To(HaveOccurred())
		Expect(repo.ListApps()).To(HaveLen(3))
		Expect(remove("--apps")).To(Succeed())
		Expect(repo.ListApps()).To(HaveLen(1))
		Expect(repo.GetApp("a-b")).NotTo(BeNil())
	})
	DescribeTable("records the canonical application for a listed alias", func(name string) {
		list(name)
		Expect(install()).To(Succeed())
		Expect(inventory.ReadConfig(repo, tool)).To(Equal(path))
		list()
		Expect(install()).To(Succeed())
		Expect(out.String()).To(ContainSubstring(tool + notice))
	}, Entry("slug", slug), Entry("command", alias))
	It("records an inline application with a numeric name", func() {
		a := app("83")
		viper.Set("applications", []any{map[string]any{"name": 83}})
		Expect(inventory.ApplicationList(settings).Register(context.Background(), repo, a, nil)).To(Succeed())
		Expect(inventory.ReadConfig(repo, a.Name)).To(Equal(path))
	})
	DescribeTable("protects a filtered alias and its dependency", func(name string) {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		track(tool)
		track(drop)
		a := &settings.ApplicationOverrides[1]
		a.DesktopEnvironments = []string{types.DesktopEnvironmentGraphical}
		a.DependsOn = []string{drop}
		list(name)
		viper.Set(dryRun, true)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage(tool)))
		Expect(out.String()).NotTo(ContainSubstring(notice))
	}, Entry("slug", slug), Entry("command", alias), Entry("canonical name", tool))
	DescribeTable("protects transitive dependencies through installed apps", func(kind string) {
		track(drop)
		mid := app(middle)
		opt := &mid.Install[0]
		opt.Config[binaryKey] = binary
		switch kind {
		case "option":
			opt.SandboxPrerequisites = []string{drop}
		case "application":
			mid.SandboxPrerequisites = []string{drop}
		default:
			opt.DependsOn = []string{drop}
		}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, mid)
		settings.ApplicationOverrides[1].Install[0].DependsOn = []string{middle}
		list(tool)
		viper.Set(dryRun, true)
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	}, Entry("regular", "regular"), Entry("sandbox option", "option"), Entry("sandbox application", "application"))
	DescribeTable("counts only the options in use", func(kind string, named bool) {
		name := drop
		if kind == "provider" {
			name = "mise"
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, app(name))
		}
		track(name)
		mid := app(middle)
		mid.Install[0].Config[binaryKey] = binary
		other := types.InstallOption{ID: "other", Provider: "apt", Config: map[string]any{"packages": []string{middle}}, DependsOn: []string{drop}}
		switch kind {
		case "provider":
			mid.Install[0] = types.InstallOption{Provider: "mise", Config: map[string]any{"tool": middle, binaryKey: binary}}
		case "installed":
			mid.Install = append(mid.Install, other)
			saved := mid
			saved.SelectedOptionID = "other"
			Expect(inventory.RegisterInstalled(context.Background(), repo, saved, nil)).To(Succeed())
		case "uncataloged":
			mid.DependsOn = []string{drop}
			Expect(inventory.RegisterInstalled(context.Background(), repo, mid, nil)).To(Succeed())
		case "replaced":
			helper := app("helper")
			helper.Install[0].Config[binaryKey] = binary
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, helper)
			mid.SandboxPrerequisites = []string{drop}
			mid.Install[0].SandboxPrerequisites = []string{helper.Name}
		default:
			mid.Install = append(mid.Install, other)
		}
		if kind != "uncataloged" {
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, mid)
		}
		settings.ApplicationOverrides[1].Install[0].DependsOn = []string{middle}
		list(tool)
		viper.Set(dryRun, true)
		Expect(install()).To(Succeed())
		if named {
			Expect(out.String()).To(ContainSubstring(drop + notice))
		} else {
			Expect(out.String()).NotTo(ContainSubstring(notice))
		}
	}, Entry("unused option", "unused", true), Entry("installed option", "installed", false), Entry("tool of the provider", "provider", false),
		Entry("saved definition of an app that left the catalog", "uncataloged", false), Entry("replaced sandbox prerequisite", "replaced", true))
	It("protects installed Git host prerequisites during setup", func() {
		const gh = "GitHub CLI"
		track(gh)
		cli := app(gh)
		cli.Install[0].Config[binaryKey] = binary
		cli.Install[0].Config["options"] = map[string]any{"command": "gh"}
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, app("git"), cli)
		list(tool)
		viper.Set("stack", map[string]any{"vcs-host": "github"})
		viper.Set(dryRun, true)
		Expect(run(NewSetupCmd(repo, settings))).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	})
	DescribeTable("keeps a successful install when the marker cannot be written", func(rollback bool) {
		list(drop)
		repo = unwritableSource{repo}
		var args []string
		if rollback {
			args = append(args, rollbackFlag)
		}
		Expect(install(args...)).To(Succeed())
		Expect(repo.GetApp(drop)).NotTo(BeNil())
		Expect(tui.LifecycleUnfinished(repo, drop)).To(BeFalse())
	}, Entry("plain", false), Entry("rollback batch", true))
	It("clears the other records even on a marker failure", func() {
		track(drop)
		keys := []string{"installed-app-definition:drop", inventory.ReceiptKey(drop), "installed-app-lifecycle:drop"}
		for _, key := range keys {
			Expect(repo.Set(key, "record")).To(Succeed())
		}
		Expect(clearUninstallRecords(unwritableSource{repo}, drop)).To(MatchError(ContainSubstring("marker write failed")))
		for _, key := range keys {
			Expect(repo.Get(key)).To(BeEmpty())
		}
	})
	It("never overwrites a marker after a read error", func() {
		track(drop)
		Expect(inventory.ClearConfig(unreadableSource{repo}, drop)).To(MatchError("cannot read marker"))
		Expect(inventory.ReadConfig(repo, drop)).To(Equal(path))
	})
	It("compares symlink targets but prints the loaded path", func() {
		track(drop)
		link := filepath.Join(settings.HomeDir, "link.yaml")
		testhost.Symlink(GinkgoT(), path, link)
		viper.SetConfigFile(link)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(ContainSubstring(drop + notice + link))
	})
	It("quotes the PowerShell end of parameters token", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		Expect(tui.InstallArg("--")).To(Equal("'--'"))
	})
	DescribeTable("prepares no plugins for empty rollback", func(confirmed bool) {
		track(drop)
		args := []string{rollbackFlag}
		if confirmed {
			viper.Set(dryRun, true)
			Expect(install(rollbackFlag, "--format", "json")).To(Succeed())
			var plan struct{ Digest string }
			Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed())
			viper.Set(dryRun, false)
			args = append(args, "--expect-plan", plan.Digest)
		}
		Expect(install(args...)).To(Succeed())
		Expect(diagnostics.String()).To(ContainSubstring(drop + notice))
		Expect(prepared).To(BeFalse())
	}, Entry("ordinary", false), Entry("confirmed", true))
	It("skips plugin preparation for unchanged interactive installs", func(ctx SpecContext) {
		for _, name := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
			GinkgoT().Setenv(name, "")
		}
		list(drop)
		a := settings.ApplicationOverrides[0]
		a.Install[0].Config[binaryKey] = binary
		Expect(inventory.RegisterInstalled(ctx, repo, a, nil)).To(Succeed())
		Expect(tui.RecordLifecycle(repo, drop, true)).To(Succeed())
		viper.Set(nonInteractive, false)
		Expect(install()).To(Succeed())
		Expect(prepared).To(BeFalse())
		Expect(out.String()).To(ContainSubstring("skipped drop"))
	})
	It("returns cancellation for an empty selection", func(ctx SpecContext) {
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		Expect(runPlainInstall(canceled, &out, nil, repo, settings, nil)).To(MatchError(context.Canceled))
	})
})
