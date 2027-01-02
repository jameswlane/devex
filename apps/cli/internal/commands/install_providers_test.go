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

	Context("conflict confirmation (#179)", func() {
		BeforeEach(func() {
			settings.ApplicationOverrides[0].DependsOn = nil
			settings.ApplicationOverrides[0].Conflicts = []string{extra}
		})
		DescribeTable("cancels without writes", func(input string) {
			Expect(run(input, extra)).To(Succeed())
			beforeInstall()
			Expect(out.String()).To(ContainSubstring("cancelled"))
			copies, err := filepath.Glob(path + ".bak-*")
			Expect(err).NotTo(HaveOccurred())
			Expect(copies).To(BeEmpty())
		}, Entry("question", "q\n"), Entry("EOF", ""), Entry("preview", "1\nn\n"), Entry("preview EOF", "2\n"))
		It("saves a dependency channel while DEVEX_CHANNEL is set", func() {
			settings.ApplicationOverrides[0].DependsOn = []string{dep}
			viper.Set("channel", "snap")
			Expect(run("1\n2\ny\n", extra)).To(Succeed())
			Expect(installed).To(Equal([]string{dep + "=snap", root + "=snap"}))
			Expect(read()).To(SatisfyAll(ContainSubstring(dep+": snap"), ContainSubstring("leave_out: "+extra)))
		})
		It("requires a choice, previews it, saves only after confirmation and reuses it for rollback", func() {
			Expect(run("\n1\ny\n", extra, rollback)).To(Succeed())
			Expect(out.String()).To(SatisfyAll(ContainSubstring("Enter a number"), ContainSubstring("leave out "+extra), ContainSubstring(confirm), ContainSubstring("Backup:")))
			Expect(installed).To(Equal([]string{root + "=apt"}))
			Expect(viper.ReadInConfig()).To(Succeed())
			Expect(run("q\n", extra)).To(Succeed())
			Expect(installed).To(Equal([]string{root + "=apt"}))
			Expect(out.String()).NotTo(ContainSubstring(confirm))
		})
		It("names every conflict once when the dry run is refused", func() {
			settings.ApplicationOverrides[1].Conflicts = []string{extra}
			viper.Set("dry-run", true)
			Expect(run("1\ny\n", extra, dep)).To(MatchError(SatisfyAll(ContainSubstring("leave out "+root), ContainSubstring("leave out "+extra))))
			Expect(out.String()).To(SatisfyAll(ContainSubstring("leave out "+dep), Not(ContainSubstring("leave out "+root))))
			beforeInstall()
		})
		It("rejects unattended names with actionable YAML and no changes", func() {
			terminal = false
			Expect(run("1\ny\n", extra)).To(MatchError(SatisfyAll(ContainSubstring(path), ContainSubstring("leave_out"), ContainSubstring(root), ContainSubstring(extra))))
			beforeInstall()
		})
		It("refuses an unresolved JSON or confirmed plan without reading input", func() {
			viper.Set("dry-run", true)
			Expect(run("1\ny\n", extra, "--format", "json")).To(HaveOccurred())
			Expect(json.Valid(out.Bytes())).To(BeTrue())
			Expect(out.String()).To(SatisfyAll(ContainSubstring(root), ContainSubstring(extra), ContainSubstring("leave_out")))
			viper.Set("dry-run", false)
			Expect(run("1\ny\n", extra, "--expect-plan", strings.Repeat("0", 64))).To(MatchError(ContainSubstring("leave_out")))
			beforeInstall()
		})
		It("uses the unattended rule for a non-YAML file in a terminal", func() {
			viper.SetConfigFile(filepath.Join(home, "other.toml"))
			Expect(run("1\ny\n", extra)).To(MatchError(ContainSubstring("leave_out")))
			Expect(out.String()).NotTo(ContainSubstring("Choice ["))
			beforeInstall()
		})
		It("offers a channel instead of dropping either package", func() {
			settings.ApplicationOverrides[0].Conflicts = []string{"legacy-bin"}
			settings.ApplicationOverrides[2].Install[0].Config = types.ProviderConfig([]string{"legacy-bin"}, nil)
			Expect(run("3\ny\n", extra)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("switch " + extra + " from apt to snap"))
			Expect(read()).To(ContainSubstring(extra + ": snap"))
			Expect(installed).To(Equal([]string{root + "=apt", extra + "=snap"}))
		})
		It("uses the last file by default and shows only its copy in later previews", func() {
			settings.ApplicationOverrides[0].Conflicts = nil
			for _, i := range []int{0, 2} {
				a := &settings.ApplicationOverrides[i]
				src := filepath.Join(home, a.Name)
				Expect(os.WriteFile(src, []byte(a.Name), 0o600)).To(Succeed())
				a.ConfigFiles = []types.ConfigFile{{Source: src, Destination: "~/.sharedrc"}}
			}
			Expect(run("\ny\n", extra)).To(Succeed())
			Expect(read()).To(ContainSubstring("keep: " + extra))
			Expect(viper.ReadInConfig()).To(Succeed())
			viper.Set("dry-run", true)
			Expect(run("", extra)).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring(filepath.Join(home, root) + " ->"))
			Expect(out.String()).To(ContainSubstring(filepath.Join(home, extra) + " ->"))
		})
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
		settings.ApplicationOverrides[2].Install = []types.InstallOption{{Provider: "winget", Platforms: []string{"windows"}, Config: types.ProviderConfig([]string{extra}, nil)}}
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
	It("stops before the channel question if the save cannot work", func() {
		folder := filepath.Join(home, "folder.yaml")
		Expect(os.Mkdir(folder, 0o750)).To(Succeed())
		viper.SetConfigFile(folder)
		Expect(run("2\ny\n")).To(MatchError(ContainSubstring("cannot save choices")))
		Expect(out.String()).NotTo(ContainSubstring(prompt))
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
		viper.Set(channels.ConflictKey, []any{map[string]any{"keep": root, "leave_out": extra}})
		Expect(run("", "--format", "json")).To(Succeed())
		Expect(out.String()).To(Equal(first))
		beforeInstall()
	})
})
