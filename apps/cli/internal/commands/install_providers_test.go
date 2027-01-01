package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Install provider questions (#178)", func() {
	const (
		dep      = "missing-search"
		root     = "fixture-editor"
		extra    = "extra-tool"
		original = "# keep this\nverbose: false\n"
		filename = "project.yaml"
		prompt   = "Choose a channel for "
		confirm  = "Install this plan? [y/N]"
		rollback = "--rollback-on-failure"
		hint     = "In a terminal, install asks"
	)
	var (
		settings    config.CrossPlatformSettings
		repo        *mocks.MockRepository
		home, path  string
		out, errOut bytes.Buffer
		installed   []string
		prepared    bool
		terminal    bool
	)
	app := func(name string) types.CrossPlatformApp {
		option := func(provider string) types.InstallOption {
			return types.InstallOption{Provider: provider, Official: provider == "apt", Platforms: []string{"linux"}, Config: types.ProviderConfig([]string{name}, map[string]any{"uninstall_command": name})}
		}
		return types.CrossPlatformApp{Name: name, Category: "Utilities", Description: name, Install: []types.InstallOption{option("apt"), option("snap")}}
	}
	read := func() string {
		b, err := fs.ReadFile(os.DirFS(home), filename)
		Expect(err).NotTo(HaveOccurred())
		return string(b)
	}
	command := func(input string, args ...string) *cobra.Command {
		out.Reset()
		errOut.Reset()
		installed = nil
		prepared = false
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(strings.NewReader(input))
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append([]string{root}, args...))
		return cmd
	}
	run := func(input string, args ...string) error {
		return command(input, args...).Execute()
	}
	beforeInstall := func() {
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeFalse())
		Expect(read()).To(Equal(original))
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04"}))
		path = filepath.Join(home, filename)
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		editor := app(root)
		editor.DependsOn = []string{dep}
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{editor, app(dep), app(extra)}}
		terminal = true
		repo = mocks.NewMockRepository()
		oldTerm, oldStart := installHasTerminal, startInteractiveInstall
		oldPrepare, oldInstall := prepareApplicationInstallers, installApplication
		DeferCleanup(func() {
			installHasTerminal, startInteractiveInstall = oldTerm, oldStart
			prepareApplicationInstallers, installApplication = oldPrepare, oldInstall
		})
		installHasTerminal = func(*cobra.Command) bool { return terminal }
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { prepared = true; return nil }
		record := func(a types.CrossPlatformApp) { installed = append(installed, a.Name+"="+a.SelectedChannel()) }
		installApplication = func(_ context.Context, a types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			record(a)
			return nil
		}
		startInteractiveInstall = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings, _ io.Writer, _ func() error, _ func([]types.CrossPlatformApp) error) error {
			for _, a := range apps {
				record(a)
			}
			return nil
		}
	})
	It("retries invalid input, previews the final selection, then reuses the saved channel", func() {
		Expect(run("bad\n3\n2\ny\n")).To(Succeed())
		Expect(out.String()).To(SatisfyAll(
			ContainSubstring(prompt+dep+" (required by "+root+")"),
			ContainSubstring("1. apt (official, default)"), ContainSubstring("2. snap"),
			ContainSubstring("Would install "+dep+" via channel snap"), ContainSubstring("Would install "+root),
			ContainSubstring("Save "+dep+" = snap to "+path), ContainSubstring(confirm)))
		Expect(strings.Count(out.String(), "Enter a number")).To(Equal(2))
		Expect(installed).To(Equal([]string{dep + "=snap", root + "=apt"}))
		Expect(read()).To(SatisfyAll(ContainSubstring("# keep this"), ContainSubstring(dep+": snap")))
		Expect(channels.UserConfigPath(home)).NotTo(BeAnExistingFile())
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run("q\n")).To(Succeed())
		Expect(out.String()).NotTo(Or(ContainSubstring(prompt), ContainSubstring(confirm)))
		Expect(installed).To(Equal([]string{dep + "=snap", root + "=apt"}))
	})
	It("prints selection warnings just once", func() {
		for i := range settings.ApplicationOverrides[2].Install {
			settings.ApplicationOverrides[2].Install[i].Platforms = []string{"windows"}
		}
		Expect(run("2\ny\n", extra)).To(Succeed())
		Expect(strings.Count(out.String(), "Skipped "+extra)).To(Equal(1))
	})
	It("does not prompt about a recorded channel", func() {
		Expect(repo.Set(inventory.ReceiptKey(dep), `{"channel":"snap","manager":"snap"}`)).To(Succeed())
		Expect(run("q\n")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(prompt))
		Expect(installed).To(ContainElement(dep + "=snap"))
	})
	It("respects the stack without confirmation", func() {
		viper.Set("stack", map[string]any{"default": []any{"snap"}})
		Expect(run("q\n")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(confirm))
		Expect(installed).To(ContainElement(dep + "=snap"))
	})
	It("leaves confirmed plan validation in control of --expect-plan", func() {
		Expect(run("q\n", "--expect-plan", "old")).To(MatchError(ContainSubstring("confirmed old")))
		Expect(out.String()).NotTo(ContainSubstring(prompt))
		beforeInstall()
	})
	It("uses the user configuration when no file was loaded", func() {
		viper.Reset()
		Expect(run("2\ny\n")).To(Succeed())
		Expect(channels.UserConfigPath(home)).To(BeAnExistingFile())
		Expect(read()).To(Equal(original))
	})
	It("accepts Enter and saves the default before a rollback batch", func() {
		Expect(run("\nyes\n", rollback)).To(Succeed())
		Expect(errOut.String()).To(ContainSubstring(rollbackEnabledNotice))
		Expect(out.String()).To(ContainSubstring(confirm))
		Expect(installed).To(Equal([]string{dep + "=apt", root + "=apt"}))
		Expect(read()).To(ContainSubstring(dep + ": apt"))
	})
	It("asks again when the selected option adds a prerequisite", func() {
		settings.ApplicationOverrides[1].Install[1].DependsOn = []string{extra}
		Expect(run("2\n1\ny\n")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(prompt + extra + " (required by " + dep + ")"))
		Expect(installed).To(Equal([]string{extra + "=apt", dep + "=snap", root + "=apt"}))
		Expect(read()).To(ContainSubstring(extra + ": apt"))
	})
	It("discards an earlier answer when its dependency leaves the plan", func() {
		settings.ApplicationOverrides[1].Install[0].DependsOn = []string{extra}
		Expect(run("1\n2\ny\n")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(prompt + extra))
		Expect(out.String()).NotTo(ContainSubstring("Would install " + extra))
		Expect(read()).NotTo(ContainSubstring(extra))
		Expect(installed).To(HaveLen(2))
	})
	DescribeTable("cancels without changing anything", func(input string, batch bool) {
		var flags []string
		if batch {
			flags = []string{rollback}
		}
		Expect(run(input, flags...)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Nothing was changed"))
		if strings.HasPrefix(input, "2") {
			Expect(out.String()).To(ContainSubstring(confirm))
		}
		beforeInstall()
	}, Entry("q", "q\n", false), Entry("EOF", "", false), Entry("no", "2\nn\n", false), Entry("q after preview", "2\nq\n", false), Entry("EOF after preview", "2\n", true), Entry("Enter after preview", "2\n\n", false))
	It("still asks when the plan leaves an app for another terminal", func() {
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			return tui.TerminalPlan{Ready: apps[:1], Other: []string{root}}
		}
		Expect(run("2\ny\n")).To(Succeed())
		Expect(out.String()).To(SatisfyAll(ContainSubstring("Applications still to install"), ContainSubstring(confirm)))
		Expect(installed).To(HaveLen(2))
		Expect(read()).To(ContainSubstring(dep + ": snap"))
		viper.Set("dry-run", true)
		Expect(run("")).To(MatchError(tui.ErrPendingInstalls))
		Expect(out.String()).To(ContainSubstring(hint))
	})
	It("stops before asking to confirm a rollback batch that can't run", func() {
		original := checkRollbackTerminals
		DeferCleanup(func() { checkRollbackTerminals = original })
		checkRollbackTerminals = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) error {
			return errors.New("needs another terminal")
		}
		Expect(run("2\ny\n", rollback)).To(MatchError(ContainSubstring("needs another terminal")))
		Expect(out.String()).NotTo(ContainSubstring(confirm))
		beforeInstall()
	})
	It("returns the cancelled context instead of treating it as consent", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(command("2\ny\n").ExecuteContext(ctx)).To(MatchError(context.Canceled))
		beforeInstall()
	})
	It("stops before installation if the save fails", func() {
		folder := filepath.Join(home, "folder.yaml")
		Expect(os.Mkdir(folder, 0o750)).To(Succeed())
		viper.SetConfigFile(folder)
		Expect(run("2\ny\n")).To(MatchError(ContainSubstring("save dependency channels")))
		beforeInstall()
	})
	It("stops before saving or confirming a plan the policy rejects", func() {
		team := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", team)
		Expect(os.Mkdir(team, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(team, "policy.yaml"), []byte("version: '1'\napplications:\n  deny: ["+dep+"]\n"), 0o600)).To(Succeed())
		Expect(run("2\ny\n")).To(MatchError(ContainSubstring("applications.deny")))
		Expect(out.String()).NotTo(ContainSubstring(confirm))
		beforeInstall()
	})
	DescribeTable("keeps the existing plan without asking", func(hasTTY bool, flags ...string) {
		terminal = hasTTY
		Expect(run("2\ny\n", flags...)).To(Succeed())
		Expect(out.String()).NotTo(Or(ContainSubstring(prompt), ContainSubstring(confirm)))
		Expect(installed).To(Equal([]string{dep + "=apt", root + "=apt"}))
		Expect(read()).To(Equal(original))
	}, Entry("redirected", false), Entry("non-interactive rollback", true, rollback, "--non-interactive"))
	It("doesn't ask when the config file's format can't hold the answer", func() {
		viper.SetConfigFile(filepath.Join(home, "project.json"))
		Expect(run("2\ny\n")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(prompt))
		Expect(installed).To(Equal([]string{dep + "=apt", root + "=apt"}))
		viper.Set("dry-run", true)
		Expect(run("")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(hint))
		beforeInstall()
	})
	It("adds the hint only to interactive text previews", func() {
		viper.Set("dry-run", true)
		Expect(run("")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(hint + " which channel to use for " + dep + " (apt, snap). This plan uses apt."))
		Expect(run("", "--non-interactive")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(hint))
		beforeInstall()
	})
	It("leaves JSON and its digest identical with and without a terminal", func() {
		viper.Set("dry-run", true)
		Expect(run("", "--format", "json")).To(Succeed())
		first := out.String()
		var plan struct{ Digest string }
		Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed())
		Expect(plan.Digest).NotTo(BeEmpty())
		terminal = false
		Expect(run("", "--format", "json", "--non-interactive")).To(Succeed())
		Expect(out.String()).To(Equal(first))
		beforeInstall()
	})
})
