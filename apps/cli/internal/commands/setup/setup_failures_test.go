package setup

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

type configurationExecutorFunc func(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error)

func (f configurationExecutorFunc) RunPluginWithOptions(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return f(ctx, name, req, opts)
}

func setupRepoRoot() string {
	_, source, _, ok := runtime.Caller(0)
	Expect(ok).To(BeTrue())
	return filepath.Clean(filepath.Join(filepath.Dir(source), "../../../../.."))
}

var _ = Describe("Setup failure regressions", func() {
	It("calls commands declared by Git and every desktop plugin", func(ctx SpecContext) {
		pluginDirs, err := filepath.Glob(filepath.Join(setupRepoRoot(), "packages/desktop-*"))
		Expect(err).NotTo(HaveOccurred())
		Expect(pluginDirs).NotTo(BeEmpty())
		pluginDirs = append(pluginDirs, filepath.Join(setupRepoRoot(), "packages/tool-git"))
		for _, dir := range pluginDirs {
			path := testhelper.Executable(testhost.TempDir(GinkgoT()), filepath.Base(dir))
			cmd := exec.CommandContext(ctx, "go", "build", "-o", path, ".")
			cmd.Dir = dir
			output, err := cmd.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "%s: %s", dir, output)
			output, err = exec.CommandContext(ctx, path, "--plugin-info").Output()
			Expect(err).NotTo(HaveOccurred(), "%s", dir)
			var info sdk.PluginInfo
			Expect(json.Unmarshal(output, &info)).To(Succeed(), "%s", dir)
			Expect(info.APIVersion).To(Equal(sdk.APIVersion), "%s", info.Name)
			commands := make([]string, 0, len(info.Commands))
			for _, command := range info.Commands {
				commands = append(commands, command.Name)
			}
			if info.Name == "tool-git" {
				gitReq := gitConfigurationRequest("Setup User", "setup@example.com")
				Expect(commands).To(ContainElement(gitReq.Command))
				home := GinkgoT().TempDir()
				testhelper.SetProfileEnv(GinkgoT(), home)
				for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
					GinkgoT().Setenv(key, filepath.Join(home, key))
				}
				GinkgoT().Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
				manager := sdk.NewExecutableManager(testhost.TempDir(GinkgoT()))
				Expect(manager.InstallPlugin(path, info.Name)).To(Succeed())
				Expect(runConfigurationPlugin(ctx, managerExecutor{manager}, info.Name, gitReq)).To(Succeed())
				for key, value := range map[string]string{"user.name": "Setup User", "user.email": "setup@example.com"} {
					output, err := exec.CommandContext(ctx, "git", "config", "--global", "--get", key).Output()
					Expect(err).NotTo(HaveOccurred())
					Expect(string(output)).To(Equal(value + "\n"))
				}
				continue
			}

			desktopReq := desktopConfigurationRequest("accepted-hash")
			Expect(commands).To(ContainElement(desktopReq.Command), "%s", info.Name)
			Expect(string(desktopReq.Settings)).To(ContainSubstring(`"expected_plan":"accepted-hash"`))
			if info.Name == "desktop-gnome" || info.Name == "desktop-kde" {
				Expect(commands).To(ContainElement(sdk.CommandDescribe), "%s", info.Name)
				manager := sdk.NewExecutableManager(testhost.TempDir(GinkgoT()))
				Expect(manager.InstallPlugin(path, info.Name)).To(Succeed())
				preview, err := describeDesktop(ctx, managerExecutor{manager}, info.Name)
				Expect(err).NotTo(HaveOccurred(), "%s", info.Name)
				var plan [][]string
				Expect(json.Unmarshal([]byte(preview), &plan)).To(Succeed(), "%s", info.Name)
				Expect(plan).NotTo(BeEmpty(), "%s", info.Name)
			}
		}
	})

	It("installs Erlang before Elixir even when Erlang was not selected", func() {
		model := &SetupModel{
			system:     SystemInfo{languages: []string{"Elixir", "Erlang"}},
			selections: UISelections{selectedLangs: map[int]bool{0: true}},
			settings: config.CrossPlatformSettings{ProgrammingLanguages: []types.CrossPlatformApp{
				miseLanguage("Elixir", "elixir@latest", "Erlang", "mise"),
				miseLanguage("Erlang", "erlang@latest", "mise"),
			}},
		}
		apps := model.getLanguageApps()
		Expect(apps).To(HaveLen(2))
		Expect(apps[0].Name).To(Equal("Erlang"))
		Expect(apps[1].Name).To(Equal("Elixir"))
		model.selections.selectedLangs[1] = true
		Expect(model.getLanguageApps()).To(HaveLen(2))
		model.selections.selectedLangs = map[int]bool{1: true}
		Expect(model.getLanguageApps()).To(HaveLen(1))
	})

	It("uses tealdeer only for APT and gives Elixir a description and Erlang dependency", func() {
		content, err := os.ReadFile(filepath.Join(setupRepoRoot(), "apps/cli/config/applications/development/tldr.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(content, &app)).To(Succeed())
		aptOpt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu"})
		Expect(ok).To(BeTrue())
		Expect(aptOpt.Packages()).To(Equal([]string{"tealdeer"}))
		Expect(aptOpt.UninstallCommand()).To(Equal("tealdeer"))
		macOpt, ok := app.SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin"})
		Expect(ok).To(BeTrue())
		Expect(macOpt.Packages()).To(Equal([]string{"tlrc"}))
		Expect(macOpt.InstalledBinary()).To(Equal("tldr"), "a Mac with the old tldr formula keeps it")
		winOpt, ok := app.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows"})
		Expect(ok).To(BeTrue())
		Expect(winOpt.Packages()).To(Equal([]string{"tldr-pages.tlrc"}))
		content, err = os.ReadFile(filepath.Join(setupRepoRoot(), "apps/cli/config/environments/programming-languages/elixir.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var language types.CrossPlatformApp
		Expect(yaml.Unmarshal(content, &language)).To(Succeed())
		Expect(language.Description).NotTo(BeEmpty())
		Expect(language.DependsOn).To(ContainElement("erlang"))
	})

	It("lists every app and configuration failure in both summaries and the log", func() {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_STATE_HOME", GinkgoT().TempDir())
		Expect(log.InitFileLogger(false)).To(Succeed())
		DeferCleanup(func() { Expect(log.Close()).To(Succeed()); log.InitTestLogger() })
		model := &SetupModel{step: StepComplete, settings: config.CrossPlatformSettings{}}
		model.recordInstallationErrors(errors.Join(errors.New("tldr: package unavailable"), errors.New("Elixir: erl not found")))
		model.installation.addError("Git configuration: plugin failed")
		model.logCompletion()
		for _, summary := range []string{model.View().Content, captureAutomatedCompletion(model), model.CompletionError().Error()} {
			Expect(summary).To(ContainSubstring("completed with 3 errors"))
			Expect(summary).To(ContainSubstring("tldr: package unavailable"))
			Expect(summary).To(ContainSubstring("Elixir: erl not found"))
			Expect(summary).To(ContainSubstring("Git configuration: plugin failed"))
			Expect(summary).To(ContainSubstring(log.GetLogFile()))
			Expect(summary).NotTo(ContainSubstring("successfully"))
		}
		content, err := os.ReadFile(log.GetLogFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(ContainSubstring("Setup completed with 3 errors"))
		Expect(string(content)).To(ContainSubstring("Git configuration: plugin failed"))
	})

	It("captures plugin stdout and stderr in the log and preserves failure details", func(ctx SpecContext) {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_STATE_HOME", GinkgoT().TempDir())
		Expect(log.InitFileLogger(false)).To(Succeed())
		DeferCleanup(func() { Expect(log.Close()).To(Succeed()); log.InitTestLogger() })
		nativeErr := errors.New("SDK execution rejected")
		manager := configurationExecutorFunc(func(callCtx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
			Expect(name).To(Equal("desktop-gnome"))
			Expect(req.Command).To(Equal("configure"))
			Expect(opts.IO.Stdin).To(BeNil())
			Expect(opts.IO.Stdout).To(BeIdenticalTo(opts.IO.Stderr))
			if err := callCtx.Err(); err != nil {
				return sdk.Response{}, err
			}
			_, err := io.WriteString(opts.IO.Stdout, "plugin stdout\n"+strings.Repeat("verbose output\n", 400))
			Expect(err).NotTo(HaveOccurred())
			_, err = io.WriteString(opts.IO.Stderr, "  plugin stderr\n")
			Expect(err).NotTo(HaveOccurred())
			return sdk.Response{}, nativeErr
		})
		err := runConfigurationPlugin(ctx, manager, "desktop-gnome", sdk.NewRequest("configure"))
		Expect(err).To(MatchError(ContainSubstring("plugin stderr")))
		Expect(errors.Is(err, nativeErr)).To(BeTrue())
		Expect(err.Error()).NotTo(ContainSubstring("plugin stdout"), "only the output tail belongs in the error")
		content, err := os.ReadFile(log.GetLogFile())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(ContainSubstring("plugin stdout"))
		Expect(string(content)).To(ContainSubstring("plugin stderr"))
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		Expect(runConfigurationPlugin(cancelled, manager, "desktop-gnome", sdk.NewRequest("configure"))).To(MatchError(ContainSubstring("context canceled")))
	})

	It("counts post-install warnings in the final summary while keeping the app installed", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("XDG_CACHE_HOME", GinkgoT().TempDir())
		repo := mocks.NewMockRepository()
		settings := config.CrossPlatformSettings{HomeDir: home}
		installer := tui.NewStreamingInstaller(nil, repo, ctx, settings)
		installCmd := "true"
		if runtime.GOOS == "windows" {
			installCmd = "cmd /c exit 0"
		}
		app := types.CrossPlatformApp{Name: "fd-find", Install: []types.InstallOption{{
			Provider: "script",
			Config:   map[string]any{"options": map[string]any{"command": installCmd}},
			Hooks:    types.Hooks{PostInstall: []types.InstallCommand{{Shell: "false"}}},
		}}}
		err := installer.InstallApps(ctx, []types.CrossPlatformApp{app}, settings)
		Expect(err).To(HaveOccurred())
		installed, lookupErr := repo.GetApp("fd-find")
		Expect(lookupErr).NotTo(HaveOccurred())
		Expect(installed.Name).To(Equal("fd-find"))
		model := &SetupModel{step: StepComplete}
		model.recordInstallationErrors(err)
		for _, summary := range []string{model.View().Content, captureAutomatedCompletion(model), model.CompletionError().Error()} {
			Expect(summary).To(ContainSubstring("completed with 1 errors"))
			Expect(summary).To(ContainSubstring("fd-find: post-install step failed:"))
		}
		Expect(installer.InstallApps(ctx, nil, settings)).To(Succeed(), "warnings should be surfaced only once")
	})
})
