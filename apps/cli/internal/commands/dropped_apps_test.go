package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type unreadableApps struct{ types.Repository }

func (unreadableApps) ListApps() ([]types.AppConfig, error) {
	return nil, errors.New("inventory unavailable")
}

type unreadableSource struct{ types.Repository }

func (r unreadableSource) Get(key string) (string, error) {
	if key == "installed-app-config:drop" {
		return "", errors.New("cannot read marker")
	}
	return r.Repository.Get(key)
}

var _ = Describe("Application removal notices in PowerShell", func() {
	It("quotes spaces and straight and curly quotes", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		viper.Reset()
		DeferCleanup(viper.Reset)
		file := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(file, []byte("applications: []"), 0600)).To(Succeed())
		viper.SetConfigFile(file)
		Expect(viper.ReadInConfig()).To(Succeed())
		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("Joe's ‘tool’")).To(Succeed())
		Expect(repo.Set("installed-app-config:joe's ‘tool’", file)).To(Succeed())
		plan, err := agentapi.PlanInstall(context.Background(), config.CrossPlatformSettings{}, agentapi.PlanRequest{Repo: repo})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Warnings).To(ContainElement(HaveSuffix("devex uninstall --app 'Joe''s ‘‘tool’’'")))
	})
})

var _ = Describe("Applications removed from the configuration", func() {
	const (
		drop       = "drop"
		stay       = "stay"
		empty      = "applications: []"
		both       = "applications: [drop, stay]"
		one        = "applications: [stay]"
		marker     = "installed-app-config:drop"
		stayMarker = "installed-app-config:stay"
		binaryKey  = "installed_binary"
		notice     = " is no longer in "
		dry        = "dry-run"
		plain      = "non-interactive"
		force      = "--force"
	)
	var home, path string
	var repo *mocks.MockRepository
	var settings config.CrossPlatformSettings
	var out, diagnostics bytes.Buffer
	app := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Description: "fixture", Category: "Utilities",
			Install: []types.InstallOption{{
				Provider: "script",
				Config:   map[string]any{"options": map[string]any{"command": "true", "uninstall_command": "true"}},
			}},
		}
	}
	load := func(text string) {
		GinkgoHelper()
		Expect(os.WriteFile(path, []byte(text), 0600)).To(Succeed())
		viper.Reset()
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		viper.Set(plain, true)
		viper.Set("offline", true)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "runs.db"))
	}
	run := func(cmd *cobra.Command, args ...string) error {
		out.Reset()
		diagnostics.Reset()
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		cmd.SetArgs(append([]string{}, args...))
		return cmd.Execute()
	}
	install := func(args ...string) error { return run(NewInstallCmd(repo, settings), args...) }
	line := func(name, arg string) string {
		return name + notice + path + ". It stays installed. To uninstall it: devex uninstall --app " + arg
	}
	snapshot := func() map[string]any {
		GinkgoHelper()
		tree := map[string]any{}
		root := os.DirFS(home)
		Expect(fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			var content []byte
			if info.Mode().IsRegular() {
				content, err = fs.ReadFile(root, p)
			}
			tree[p] = []any{info.Mode(), info.ModTime(), content}
			return err
		})).To(Succeed())
		records, err := repo.GetAll()
		Expect(err).NotTo(HaveOccurred())
		tree["records"] = records
		apps, err := repo.ListApps()
		Expect(err).NotTo(HaveOccurred())
		for _, a := range apps {
			tree["tracked:"+a.Name] = a
		}
		return tree
	}
	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("script fixtures use POSIX shell commands")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		path = filepath.Join(home, "config.yaml")
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{app(drop), app(stay)}}
		old := prepareApplicationInstallers
		DeferCleanup(func() { prepareApplicationInstallers = old })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		load(both)
	})
	DescribeTable("reports after an unchanged run without writing home or the database", func(ctx SpecContext, interactive bool) {
		if interactive {
			Expect(tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, settings.GetAllApps(), settings)).To(Succeed())
		} else {
			Expect(install()).To(Succeed())
		}
		Expect(repo.Get(marker)).To(Equal(path))
		load(one)
		settings.ApplicationOverrides[1].Install[0].Config[binaryKey] = "sh"
		viper.Set(plain, !interactive)
		viper.Set(dry, true)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
		viper.Set(dry, false)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
		before := snapshot()
		Expect(install()).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
		Expect(snapshot()).To(Equal(before))
	}, Entry("plain", false), Entry("TUI", true))
	It("names each tracked app once in order for an empty list and stops after uninstall or forget", func() {
		Expect(install()).To(Succeed())
		load(empty)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n" + line(stay, stay) + "\n"))
		before := snapshot()
		Expect(install()).To(Succeed())
		Expect(snapshot()).To(Equal(before))
		Expect(run(NewUninstallCmd(repo, settings), "--app", drop, force)).To(Succeed())
		Expect(repo.Get(marker)).To(BeEmpty())
		Expect(run(NewUninstallCmd(repo, settings), "--forget", stay, force)).To(Succeed())
		Expect(repo.Get(stayMarker)).To(BeEmpty())
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	})
	It("preserves the failure and prints the notice last", func() {
		Expect(install(drop)).To(Succeed())
		load(one)
		settings.ApplicationOverrides[1].Install[0].Config["options"] = map[string]any{"command": "false"}
		Expect(install()).To(HaveOccurred())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
	})
	It("reports when the TUI cannot start and preserves the error", func() {
		Expect(install(drop)).To(Succeed())
		load(one)
		viper.Set(plain, false)
		failure := errors.New("cannot prepare installers")
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return failure }
		Expect(install()).To(MatchError(failure))
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
	})
	It("does not report in the interactive setup wizard or a template preview", func(ctx SpecContext) {
		Expect(install(drop)).To(Succeed())
		load(empty)
		viper.Set(plain, false)
		wizard := NewSetupCmd(repo, settings)
		wizard.SetIn(strings.NewReader("q"))
		wizard.SetContext(ctx)
		Expect(run(wizard)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
		template := filepath.Join(home, "preview.yaml")
		Expect(os.WriteFile(template, []byte(`schema_version: devex.template/v1
id: preview
name: Preview
version: 1.0.0
lifecycle:
  install:
    - id: echo
      plugin: {name: tool-shell, command: echo, args: [hello]}
`), 0600)).To(Succeed())
		viper.Set(dry, true)
		viper.Set(plain, true)
		Expect(install("--template", template)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
		Expect(repo.Get(marker)).To(Equal(path))
	})
	It("preserves prior sources when only the configuration files of installed apps change", func(ctx SpecContext) {
		load(one)
		Expect(install(drop, stay)).To(Succeed())
		previous := path
		path = filepath.Join(home, "other.yaml")
		load(both)
		source := filepath.Join(home, "source")
		Expect(os.WriteFile(source, []byte("updated"), 0600)).To(Succeed())
		for i, a := range settings.ApplicationOverrides {
			settings.ApplicationOverrides[i].ConfigFiles = []types.ConfigFile{{Source: source, Destination: "~/" + a.Name + ".conf"}}
		}
		updates := tui.UpdateInstalled(ctx, repo, settings, settings.GetAllApps(), nil)
		Expect(updates).To(HaveLen(2))
		for _, update := range updates {
			Expect(update.Err).NotTo(HaveOccurred())
			Expect(update.Updated).To(BeTrue())
		}
		records, err := repo.GetAll()
		Expect(err).NotTo(HaveOccurred())
		Expect(records).NotTo(HaveKey(marker))
		Expect(records[stayMarker]).To(Equal(previous))
	})
	It("reports in automated setup and its preview", func() {
		Expect(run(NewSetupCmd(repo, settings))).To(Succeed())
		load(empty)
		for _, preview := range []bool{true, false} {
			viper.Set(dry, preview)
			Expect(run(NewSetupCmd(repo, settings))).To(Succeed())
			Expect(strings.Count(out.String(), notice)).To(Equal(2))
			Expect(out.String()).To(HaveSuffix(line(stay, stay) + "\n"))
		}
	})
	It("records a relative config as an absolute path and rejects an unreadable or malformed file", func() {
		GinkgoT().Chdir(home)
		original := path
		path = "config.yaml"
		load(both)
		Expect(install(drop)).To(Succeed())
		Expect(repo.Get(marker)).To(Equal(original))
		for _, bad := range []string{"missing.yaml", "invalid.yaml"} {
			viper.Reset()
			if bad == "invalid.yaml" {
				Expect(os.WriteFile(bad, []byte("applications: ["), 0600)).To(Succeed())
			}
			Expect(run(newRootCmd("test", repo, settings, rootOptions{}), "install", "--offline", "--config", bad)).To(HaveOccurred())
			Expect(out.String()).NotTo(ContainSubstring(notice))
		}
	})
	It("respects a different file, explicit names, categories, invalid lists and untracked rows", func() {
		Expect(install(drop)).To(Succeed())
		Expect(repo.Get(marker)).To(Equal(path))
		original := path
		path = filepath.Join(home, "other.yaml")
		load(empty)
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
		path = original
		load("applications: [false]")
		Expect(install()).To(HaveOccurred())
		Expect(out.String()).NotTo(ContainSubstring(notice))
		load(one)
		viper.Set(dry, true)
		for _, args := range [][]string{{stay}, {"--categories", "Utilities"}} {
			Expect(install(args...)).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring(notice))
		}
		Expect(repo.DeleteApp(drop)).To(Succeed())
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	})
	DescribeTable("clears the source on reinstallation by name", func(text string) {
		Expect(install(drop)).To(Succeed())
		Expect(repo.Get(marker)).To(Equal(path))
		load(text)
		Expect(install(drop)).To(Succeed())
		Expect(repo.Get(marker)).To(BeEmpty())
		load(empty)
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	}, Entry("unlisted", one), Entry("missing key", "offline: true"))
	It("keeps warnings out of the digest for JSON, MCP and confirmed installs", func(ctx SpecContext) {
		load(empty)
		viper.Set(dry, true)
		plan := func() struct {
			Warnings []string
			Digest   string
		} {
			GinkgoHelper()
			Expect(install("--format", "json")).To(Succeed())
			var p struct {
				Warnings []string
				Digest   string
			}
			Expect(json.Unmarshal(out.Bytes(), &p)).To(Succeed())
			return p
		}
		before := plan()
		load(both)
		viper.Set(dry, false)
		Expect(install(drop)).To(Succeed())
		load(empty)
		viper.Set(dry, true)
		after := plan()
		Expect(after.Warnings).To(ContainElement(line(drop, drop)))
		Expect(after.Digest).To(Equal(before.Digest))
		req := agentapi.PlanRequest{Repo: repo}
		ro, err := agentapi.PlanInstall(ctx, settings, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(ro.Warnings).To(ContainElement(line(drop, drop)))
		confirmed, err := (&mcpExecutor{repo: repo, settings: settings}).ResolveInstall(ctx, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(confirmed.Plan.Warnings).To(ContainElement(line(drop, drop)))
		viper.Set(dry, false)
		Expect(install("--expect-plan", before.Digest)).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
	})
	DescribeTable("accepts the printed command for a single literal name", func(name, quoted string) {
		settings.ApplicationOverrides = []types.CrossPlatformApp{app(name)}
		load("applications: [\"" + name + "\"]")
		Expect(install()).To(Succeed())
		load(empty)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(name, quoted) + "\n"))
		_, command, found := strings.Cut(out.String(), "To uninstall it: ")
		Expect(found).To(BeTrue())
		parsed, err := types.SplitCommand(command)
		Expect(err).NotTo(HaveOccurred())
		Expect(parsed.Words).To(Equal([]string{"devex", "uninstall", "--app", name}))
		Expect(run(NewUninstallCmd(repo, settings), append(parsed.Words[2:], force)...)).To(Succeed())
		Expect(repo.ListApps()).To(BeEmpty())
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	}, Entry("spaces", "my tool", "'my tool'"), Entry("single quote", "Joe's tool", `'Joe'"'"'s tool'`), Entry("leading dash", "-dash", "-dash"), Entry("comma", "a,b", "'a,b'"))
	It("does not attach a source when a listed app installed earlier by name is skipped", func() {
		load(one)
		Expect(install(drop)).To(Succeed())
		settings.ApplicationOverrides[0].Install[0].Config[binaryKey] = "sh"
		load(both)
		Expect(install(drop)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("skipped drop"))
		load(empty)
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	})
	It("keeps listed and required applications out of the notices even when filtered or already present", func() {
		load("applications: ['  DrOp  ', stay]")
		Expect(install()).To(Succeed())
		Expect(repo.Get(marker)).To(Equal(path))
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		settings.ApplicationOverrides[0].DesktopEnvironments = []string{types.DesktopEnvironmentGraphical}
		viper.Set(dry, true)
		Expect(install()).To(Succeed())
		Expect(out.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage(drop)))
		Expect(out.String()).NotTo(ContainSubstring(notice))
		settings.ApplicationOverrides[0].DesktopEnvironments = nil
		load(one)
		viper.Set(dry, true)
		opt := &settings.ApplicationOverrides[1].Install[0]
		opt.SandboxPrerequisites = []string{drop}
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
		opt.SandboxPrerequisites = nil
		opt.DependsOn = []string{drop}
		settings.ApplicationOverrides[0].Install[0].Config[binaryKey] = "sh"
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
		opt.DependsOn = nil
		Expect(install()).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(drop, drop) + "\n"))
	})
	DescribeTable("does not claim unlisted installs", func(mode string) {
		load(empty)
		switch mode {
		case "prerequisite":
			load(one)
			settings.ApplicationOverrides[1].Install[0].SandboxPrerequisites = []string{drop}
			Expect(install()).To(Succeed())
		case "category":
			Expect(install("--categories", "Utilities")).To(Succeed())
		case "default":
			load("offline: true")
			settings.ApplicationOverrides[0].Default = true
			Expect(install()).To(Succeed())
		}
		Expect(repo.GetApp(drop)).NotTo(BeNil())
		load(empty)
		Expect(install()).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(drop + notice))
	}, Entry("category", "category"), Entry("default", "default"), Entry("prerequisite", "prerequisite"))
	It("registers inline definitions in confirmed plans and reports on the rollback stream", func() {
		load(`applications:
 - name: drop
   description: fixture
   category: Utilities
   install:
    - provider: script
      script: {options: {command: "true", uninstall_command: "true"}}
`)
		viper.Set(dry, true)
		Expect(install("--format", "json")).To(Succeed())
		var plan struct{ Digest string }
		Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed())
		viper.Set(dry, false)
		Expect(install("--expect-plan", plan.Digest)).To(Succeed())
		Expect(repo.Get(marker)).To(Equal(path))
		load(one)
		Expect(install("--rollback-on-failure")).To(Succeed())
		Expect(diagnostics.String()).To(HaveSuffix(line(drop, drop) + "\n"))
		Expect(out.String()).NotTo(ContainSubstring(notice))
		Expect(repo.Get(stayMarker)).To(Equal(path))
	})
	It("still names other apps after a marker read failure and succeeds without an inventory", func() {
		Expect(install()).To(Succeed())
		load(empty)
		Expect(run(NewInstallCmd(unreadableSource{repo}, settings))).To(Succeed())
		Expect(out.String()).To(HaveSuffix(line(stay, stay) + "\n"))
		Expect(out.String()).NotTo(ContainSubstring(drop + notice))
		Expect(run(NewInstallCmd(unreadableApps{repo}, settings))).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(notice))
	})
})
