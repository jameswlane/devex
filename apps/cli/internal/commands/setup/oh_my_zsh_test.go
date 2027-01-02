package setup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

func newOhMyZshTestModel(home, shell string, enabled bool) *SetupModel {
	shells := []string{"zsh", "bash", "fish"}
	selected := 0
	for i, candidate := range shells {
		if candidate == shell {
			selected = i
		}
	}
	return &SetupModel{
		system: SystemInfo{shells: shells},
		selections: UISelections{
			selectedShell: selected,
			ohMyZsh: ohMyZshSelection{
				enabled: enabled,
				theme:   defaultOhMyZshTheme,
				plugins: []string{"git"},
			},
		},
		settings: config.CrossPlatformSettings{HomeDir: home},
	}
}

var _ = Describe("Oh My Zsh through the tool-shell plugin", func() {
	var (
		home      string
		described []pluginStep
		ensured   []pluginStep
		reply     func(pluginStep) (sdk.Description, error)
		ran       []pluginStep
		result    pluginStepResult
	)

	ohMyZshDescription := func(step pluginStep) sdk.Description {
		return sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion,
			Plugin:        step.plugin, Command: step.command, Args: step.args,
			Actions: []sdk.PlannedAction{
				{Kind: sdk.ActionDownload, Target: filepath.Join(home, ".oh-my-zsh"), Scope: sdk.ScopeUser, Detail: "clone https://github.com/ohmyzsh/ohmyzsh.git at pinned commit 6010fb6260f359e71d99ba25f05f9215809b3ed2"},
				{Kind: sdk.ActionFile, Target: filepath.Join(home, ".zshrc"), Scope: sdk.ScopeUser, Detail: "set in the DevEx block: plugins=(git)"},
			},
			Notes: []string{"Login shell remains unchanged."},
		}
	}

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_DATA_DIR", "")
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		described, ensured, ran = nil, nil, nil
		result = pluginStepResult{}
		reply = func(step pluginStep) (sdk.Description, error) { return ohMyZshDescription(step), nil }
		originalDescribe, originalEnsure, originalRun := describePluginStep, ensurePreviewPlugin, runOhMyZshStep
		describePluginStep = func(_ context.Context, _ *bootstrap.PluginBootstrap, step pluginStep) (sdk.Description, error) {
			described = append(described, step)
			return reply(step)
		}
		ensurePreviewPlugin = func(_ context.Context, _ *bootstrap.PluginBootstrap, step pluginStep) error {
			ensured = append(ensured, step)
			return nil
		}
		runOhMyZshStep = func(_ context.Context, _ *bootstrap.PluginBootstrap, step pluginStep) (pluginStepResult, error) {
			ran = append(ran, step)
			return result, nil
		}
		DeferCleanup(func() {
			describePluginStep, ensurePreviewPlugin, runOhMyZshStep = originalDescribe, originalEnsure, originalRun
		})
	})

	It("runs tool-shell's oh-my-zsh install with the chosen theme and plugins", func() {
		model := newOhMyZshTestModel(home, "zsh", true)
		model.selections.ohMyZsh.theme = "agnoster"
		model.selections.ohMyZsh.plugins = []string{"git", "docker"}

		Expect(model.ohMyZshStep()).To(Equal(&pluginStep{
			plugin: "tool-shell", command: "oh-my-zsh",
			args:       []string{"install", "--theme=agnoster", "--plugins=git,docker"},
			minVersion: ohMyZshPluginMinVersion,
		}))
	})

	It("stops before changing anything when the organization policy denies the download (#1540)", func() {
		teamDir := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		Expect(os.MkdirAll(teamDir, 0o750)).To(Succeed())
		writePolicy := func(rules string) {
			Expect(os.WriteFile(filepath.Join(teamDir, "policy.yaml"), []byte("version: '1'\nsources:\n  "+rules+"\n"), 0o600)).To(Succeed())
		}
		downloads := []sdk.PlannedDownload{{URL: "https://github.com/ohmyzsh/ohmyzsh.git"}}
		reply = func(step pluginStep) (sdk.Description, error) {
			description := ohMyZshDescription(step)
			description.Downloads = downloads
			return description, nil
		}
		model := newOhMyZshTestModel(home, "zsh", true)

		writePolicy("deny: ['https://github.com/ohmyzsh/']")
		model.refreshPluginPreviews(context.Background(), nil)
		Expect(model.ohMyZshPreviewFailed()).To(BeTrue())
		Expect(model.renderOhMyZshPreview()).To(ContainSubstring("sources.deny"))
		Expect(model.preflightOhMyZsh(context.Background())).To(MatchError(ContainSubstring("https://github.com/ohmyzsh/ohmyzsh.git")))

		writePolicy("allow: ['https://ok.example/']")
		Expect(model.preflightOhMyZsh(context.Background())).To(MatchError(ContainSubstring("sources.allow")))

		// Once Oh My Zsh is there, nothing is downloaded.
		downloads = nil
		Expect(model.preflightOhMyZsh(context.Background())).To(Succeed())
	})

	It("has no step for Zsh without opt-in or for Bash and Fish", func() {
		for _, test := range []struct {
			shell   string
			enabled bool
		}{{"zsh", false}, {"bash", true}, {"fish", true}} {
			model := newOhMyZshTestModel(home, test.shell, test.enabled)
			Expect(model.ohMyZshStep()).To(BeNil())
			model.refreshPluginPreviews(context.Background(), nil)
			Expect(model.renderOhMyZshPreview()).To(BeEmpty())
			Expect(model.preflightOhMyZsh(context.Background())).To(Succeed())
			Expect(model.applyOhMyZsh(context.Background(), nil)).To(Succeed())
		}
		Expect(described).To(BeEmpty())
		Expect(ran).To(BeEmpty())
	})

	It("builds the same step from unattended config and environment, without switching the login shell", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.SetEnvPrefix("DEVEX")
		viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
		viper.AutomaticEnv()
		GinkgoT().Setenv("DEVEX_SETUP_SHELL", "zsh")
		GinkgoT().Setenv("DEVEX_SETUP_OH_MY_ZSH_ENABLED", "true")
		GinkgoT().Setenv("DEVEX_SETUP_OH_MY_ZSH_THEME", "agnoster")
		GinkgoT().Setenv("DEVEX_SETUP_OH_MY_ZSH_PLUGINS", "git,docker")
		fromEnv, err := createAutomatedSetupModel(nil, config.CrossPlatformSettings{HomeDir: home})
		Expect(err).NotTo(HaveOccurred())

		viper.Reset()
		viper.Set("setup.shell", "zsh")
		viper.Set("setup.oh_my_zsh.enabled", true)
		viper.Set("setup.oh_my_zsh.theme", "agnoster")
		viper.Set("setup.oh_my_zsh.plugins", []string{"git", "docker"})
		fromConfig, err := createAutomatedSetupModel(nil, config.CrossPlatformSettings{HomeDir: home})
		Expect(err).NotTo(HaveOccurred())

		Expect(fromEnv.ohMyZshStep()).NotTo(BeNil())
		Expect(fromEnv.ohMyZshStep()).To(Equal(fromConfig.ohMyZshStep()))
		Expect(fromEnv.ohMyZshStep().args).To(Equal([]string{"install", "--theme=agnoster", "--plugins=git,docker"}))
		Expect(fromEnv.applyOhMyZsh(context.Background(), nil)).To(Succeed())
		Expect(fromEnv.shellSwitched).To(BeFalse())
	})

	It("installs the plugin and shows its description on Confirmation", func() {
		model := newOhMyZshTestModel(home, "zsh", true)
		model.step = StepConfirmation
		model.refreshPluginPreviews(context.Background(), nil)

		Expect(ensured).To(Equal([]pluginStep{*model.ohMyZshStep()}))
		view := model.renderInstallPlan()
		Expect(view).To(ContainSubstring("Oh My Zsh:"))
		Expect(view).To(ContainSubstring("plugin: tool-shell oh-my-zsh install --theme=robbyrussell --plugins=git"))
		Expect(view).To(ContainSubstring("Download: " + filepath.Join(home, ".oh-my-zsh") + " — clone https://github.com/ohmyzsh/ohmyzsh.git at pinned commit"))
		Expect(view).To(ContainSubstring("File: " + filepath.Join(home, ".zshrc") + " — set in the DevEx block: plugins=(git) (user)"))
		Expect(view).To(ContainSubstring("Note: Login shell remains unchanged."))
		Expect(os.ReadDir(home)).To(BeEmpty())
	})

	It("keeps a rejected plan on Confirmation without scheduling installation", func() {
		reply = func(pluginStep) (sdk.Description, error) {
			return sdk.Description{}, errors.New(`invalid Oh My Zsh plugin "bad;name": use letters, digits, dots, underscores, or hyphens`)
		}
		model := newOhMyZshTestModel(home, "zsh", true)
		model.selections.ohMyZsh.plugins = []string{"git", "bad;name"}
		model.step = StepConfirmation
		model.refreshPluginPreviews(context.Background(), nil)

		updated, cmd := model.handleEnter()

		Expect(updated.step).To(Equal(StepConfirmation))
		Expect(cmd).To(BeNil())
		Expect(updated.installation.installing).To(BeFalse())
		Expect(updated.View().Content).To(ContainSubstring(`invalid Oh My Zsh plugin "bad;name"`))
		Expect(ran).To(BeEmpty())
		Expect(updated.systemUndo.changes).To(BeEmpty())
	})

	It("stops before installing when plugins are not ready to check the choice", func() {
		reply = func(pluginStep) (sdk.Description, error) { return sdk.Description{}, errPluginsNotReady }
		model := newOhMyZshTestModel(home, "zsh", true)

		Expect(model.preflightOhMyZsh(context.Background())).To(MatchError(ContainSubstring("tool-shell plugin is not available")))
		model.installSelectedApps()
		Expect(model.installation.getErrors()).To(ContainElement(ContainSubstring("tool-shell plugin is not available")))
		Expect(ran).To(BeEmpty())
	})

	It("does not block Confirmation when the step only could not be previewed", func() {
		reply = func(pluginStep) (sdk.Description, error) { return sdk.Description{}, sdk.ErrDescribeUnsupported }
		model := newOhMyZshTestModel(home, "zsh", true)
		model.refreshPluginPreviews(context.Background(), nil)

		Expect(model.ohMyZshPreviewFailed()).To(BeFalse())
		Expect(model.renderOhMyZshPreview()).To(ContainSubstring("not previewed (the plugin can't preview this step)"))
	})

	It("blocks Confirmation when the plugin cannot be installed or updated", func() {
		ensurePreviewPlugin = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) error {
			return errors.New("plugin tool-shell 0.3.7 is older than the required 0.3.8")
		}
		model := newOhMyZshTestModel(home, "zsh", true)
		model.refreshPluginPreviews(context.Background(), nil)

		Expect(model.ohMyZshPreviewFailed()).To(BeTrue())
		Expect(described).To(BeEmpty())
		Expect(model.renderOhMyZshPreview()).To(ContainSubstring("older than the required 0.3.8"))
	})

	It("stops before writing files and names the update command when tool-shell is older than 0.3.8 and cannot download (#1299)", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX plugin fixture")
		}
		// Install a fake tool-shell plugin reporting version 0.3.7.
		pluginDir := devexpaths.ForHome(home).Plugins()
		Expect(os.MkdirAll(pluginDir, 0o700)).To(Succeed())
		pluginBin := filepath.Join(pluginDir, "devex-plugin-tool-shell")
		fixture := "#!/bin/sh\nif [ \"$1\" = --plugin-info ]; then\n  echo '{\"name\":\"tool-shell\",\"api_version\":2,\"version\":\"0.3.7\",\"commands\":[{\"name\":\"oh-my-zsh\"}]}'\n  exit 0\nfi\nexit 1\n"
		Expect(os.WriteFile(pluginBin, []byte(fixture), 0o700)).To(Succeed())

		// Restore the real ensurePreviewPlugin so EnsurePluginVersionWithContext runs.
		ensurePreviewPlugin = func(ctx context.Context, plugins *bootstrap.PluginBootstrap, step pluginStep) error {
			if plugins == nil {
				return errPluginsNotReady
			}
			_, err := plugins.EnsurePluginVersionWithContext(ctx, step.plugin, step.minVersion)
			return err
		}

		for _, tc := range []struct {
			flag      string
			extraText string
		}{
			{flag: "offline", extraText: "while online"},
			{flag: "skip-plugin-download", extraText: "then retry"},
		} {
			viper.Reset()
			DeferCleanup(viper.Reset)
			viper.Set(tc.flag, true)

			boot, err := bootstrap.NewPluginBootstrap(true)
			Expect(err).NotTo(HaveOccurred())
			Expect(boot.Initialize(context.Background())).To(Succeed())

			// Interactive: Confirmation preview fails and Enter does not install.
			model := newOhMyZshTestModel(home, "zsh", true)
			model.pluginBootstrap = boot
			model.step = StepConfirmation
			model.refreshPluginPreviews(context.Background(), nil)
			Expect(model.ohMyZshPreviewFailed()).To(BeTrue())
			view := model.renderOhMyZshPreview()
			Expect(view).To(ContainSubstring("0.3.8"))
			Expect(view).To(ContainSubstring("devex plugin update tool-shell"))
			Expect(view).To(ContainSubstring(tc.extraText))
			updated, cmd := model.handleEnter()
			Expect(updated.step).To(Equal(StepConfirmation))
			Expect(cmd).To(BeNil())

			// Automated: fails in preflight before installing any apps or writing files.
			origInit := initializeAutomatedPlugins
			initializeAutomatedPlugins = func(_ context.Context, m *SetupModel) error {
				m.pluginBootstrap = boot
				return nil
			}
			DeferCleanup(func() { initializeAutomatedPlugins = origInit })
			var installed []string
			origInstall := installAutomatedApp
			installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
				installed = append(installed, app.Name)
				return nil
			}
			DeferCleanup(func() { installAutomatedApp = origInstall })

			viper.Set("setup.shell", "zsh")
			viper.Set("setup.oh_my_zsh.enabled", true)
			viper.Set("no-defaults", true)
			var autoErr error
			sdktest.CaptureStdout(GinkgoT(), func() {
				autoErr = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home})
			})
			Expect(autoErr).To(HaveOccurred())
			Expect(autoErr.Error()).To(ContainSubstring("0.3.8"))
			Expect(autoErr.Error()).To(ContainSubstring("devex plugin update tool-shell"))
			Expect(autoErr.Error()).To(ContainSubstring(tc.extraText))
			Expect(installed).To(BeEmpty())
			Expect(ran).To(BeEmpty())
			Expect(filepath.Join(home, ".oh-my-zsh")).NotTo(BeADirectory())
			Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
		}
	})

	It("asks the plugin again before installing, so changed state stops setup", func() {
		model := newOhMyZshTestModel(home, "zsh", true)
		model.refreshPluginPreviews(context.Background(), nil)
		Expect(model.ohMyZshPreviewFailed()).To(BeFalse())
		reply = func(pluginStep) (sdk.Description, error) {
			// Previews cut long reasons, so a long temp path here would hide the text.
			return sdk.Description{}, errors.New("~/.oh-my-zsh exists but is not an Oh My Zsh directory; move it before opting in")
		}

		model.installSelectedApps()

		Expect(model.installation.getErrors()).To(ContainElement(ContainSubstring("exists but is not an Oh My Zsh directory")))
		Expect(ran).To(BeEmpty())
		Expect(model.systemUndo.changes).To(BeEmpty())
	})

	It("rejects an invalid unattended choice before installing any application", func() {
		if runtime.GOOS == "windows" {
			Skip("the sudo and apt-get recorder needs a POSIX shell")
		}
		originalInit := initializeAutomatedPlugins
		initializeAutomatedPlugins = func(context.Context, *SetupModel) error { return nil }
		DeferCleanup(func() { initializeAutomatedPlugins = originalInit })
		var installed []string
		originalInstall := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = originalInstall })
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
		reply = func(pluginStep) (sdk.Description, error) {
			return sdk.Description{}, errors.New(`invalid Oh My Zsh plugin "bad;name": use letters, digits, dots, underscores, or hyphens`)
		}
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get")
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{})
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set("setup.shell", "zsh")
		viper.Set("setup.oh_my_zsh.enabled", true)
		viper.Set("setup.oh_my_zsh.plugins", []string{"git", "bad;name"})
		settings := config.CrossPlatformSettings{
			HomeDir: home,
			ApplicationOverrides: []types.CrossPlatformApp{{
				Name:    "git",
				Default: true,
				Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}},
			}},
		}

		var err error
		sdktest.CaptureStdout(GinkgoT(), func() {
			err = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})

		Expect(err).To(MatchError(ContainSubstring(`invalid Oh My Zsh plugin "bad;name"`)))
		Expect(installed).To(BeEmpty())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(ran).To(BeEmpty())
	})

	It("reports the plugin's changes and records its undo records", func() {
		created := filepath.Join(home, "data", "defaults", "zsh", "rc")
		result = pluginStepResult{
			changes: []string{"Oh My Zsh installed at " + filepath.Join(home, ".oh-my-zsh"), "Deployed bundled Zsh default: " + created},
			undo: []setupundo.Change{
				{Kind: setupundo.KindOhMyZsh, Path: filepath.Join(home, ".oh-my-zsh"), Value: strings.Repeat("a", 40)},
				{Kind: setupundo.KindCreatedFile, Path: created},
			},
		}
		model := newOhMyZshTestModel(home, "zsh", true)

		Expect(model.applyOhMyZsh(context.Background(), nil)).To(Succeed())

		Expect(ran).To(Equal([]pluginStep{*model.ohMyZshStep()}))
		Expect(model.installation.getChanges()).To(Equal(result.changes))
		Expect(model.systemUndo.changes).To(Equal(result.undo))
	})

	It("fails the shell step when the plugin fails, keeping what it created for undo", func() {
		clone := setupundo.Change{Kind: setupundo.KindOhMyZsh, Path: filepath.Join(home, ".oh-my-zsh"), Value: strings.Repeat("a", 40)}
		runOhMyZshStep = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) (pluginStepResult, error) {
			return pluginStepResult{changes: []string{"Oh My Zsh installed"}, undo: []setupundo.Change{clone}}, errors.New("tool-shell oh-my-zsh failed: create bundled Zsh directory")
		}
		model := newOhMyZshTestModel(home, "zsh", true)

		Expect(model.applyOhMyZsh(context.Background(), nil)).To(MatchError("set up Oh My Zsh: tool-shell oh-my-zsh failed: create bundled Zsh directory"))
		Expect(model.systemUndo.changes).To(Equal([]setupundo.Change{clone}))
		Expect(model.installation.getChanges()).To(Equal([]string{"Oh My Zsh installed"}))
	})

	It("keeps the data of a plugin's error result", func() {
		raw := `{"type":"progress","message":"working"}
{"type":"result","item":"oh-my-zsh","status":"failed","error":"disk full","data":{"undo":[{"kind":"oh-my-zsh","path":"/h/.oh-my-zsh","value":"` + strings.Repeat("e", 40) + `"}]}}
`
		resp, err := sdk.ParseEvents(strings.NewReader(raw), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Err()).To(MatchError("oh-my-zsh: disk full"))
		Expect(resp.Results).To(HaveLen(1))
		decoded, err := decodePluginStepResult(ohMyZshPlugin, resp.Results[0].Data)
		Expect(err).NotTo(HaveOccurred())
		Expect(decoded.undo).To(HaveLen(1))
	})

	It("accepts only clone and created-file undo records from the plugin", func() {
		data, err := json.Marshal(map[string]interface{}{
			"changes": []interface{}{"one"},
			"undo": []interface{}{
				map[string]interface{}{"kind": "oh-my-zsh", "path": "/home/dev/.oh-my-zsh", "value": strings.Repeat("b", 40)},
				map[string]interface{}{"kind": "created-file", "path": "/d/rc", "checksum": strings.Repeat("c", 64), "root": "/d", "target": "/d/rc"},
				map[string]interface{}{"kind": "git-config", "key": "user.name", "value": "x"},
			},
		})

		Expect(err).NotTo(HaveOccurred())
		decoded, err := decodePluginStepResult(ohMyZshPlugin, data)
		Expect(err).NotTo(HaveOccurred())
		Expect(decoded.changes).To(Equal([]string{"one"}))
		Expect(decoded.undo).To(Equal([]setupundo.Change{
			{Kind: setupundo.KindOhMyZsh, Path: "/home/dev/.oh-my-zsh", Value: strings.Repeat("b", 40)},
			{Kind: setupundo.KindCreatedFile, Path: "/d/rc", Checksum: strings.Repeat("c", 64), Root: "/d", Target: "/d/rc"},
		}))
	})

	It("undoes the plugin's clone and new defaults with the setup rc snapshot", func(ctx SpecContext) {
		zshrc := filepath.Join(home, ".zshrc")
		original := "export EDITOR=vim\n"
		Expect(os.WriteFile(zshrc, []byte(original), 0o600)).To(Succeed())
		framework := filepath.Join(home, ".oh-my-zsh")
		defaults := filepath.Join(devexpaths.ForHome(home).Data, "defaults", "zsh")
		revision := strings.Repeat("d", 40)
		model := newOhMyZshTestModel(home, "zsh", true)
		model.beginSystemUndo(ctx)
		// What the plugin does and reports, without running git.
		Expect(os.MkdirAll(framework, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(framework, sdk.CreatedMarker), []byte(sdk.CreatedMarkerContent(revision)), 0o600)).To(Succeed())
		Expect(os.MkdirAll(defaults, 0o700)).To(Succeed())
		rc := filepath.Join(defaults, "rc")
		Expect(os.WriteFile(rc, []byte("bundled\n"), 0o600)).To(Succeed())
		_, err := managed.Apply(zshrc, []string{`source "$HOME/x"`})
		Expect(err).NotTo(HaveOccurred())
		result = pluginStepResult{undo: []setupundo.Change{
			{Kind: setupundo.KindOhMyZsh, Path: framework, Value: revision},
			{Kind: setupundo.KindCreatedFile, Path: rc, Root: defaults, Target: rc, Checksum: fmt.Sprintf("%x", sha256.Sum256([]byte("bundled\n")))},
		}}
		Expect(model.applyOhMyZsh(context.Background(), nil)).To(Succeed())
		changes := append(model.systemUndo.rc.Changes(), model.systemUndo.changes...)

		Expect(restoreChanges(context.Background(), nil, home, changes)).To(Succeed())

		Expect(framework).NotTo(BeADirectory())
		Expect(rc).NotTo(BeAnExistingFile())
		content, err := os.ReadFile(zshrc)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal(original))
	})

	It("offers the explicit step only for Zsh and leaves it off by default", func() {
		model := newOhMyZshTestModel(home, "zsh", false)
		model.step = StepShell
		model.nextStep()
		Expect(model.step).To(Equal(StepOhMyZsh))
		Expect(model.selections.ohMyZsh.enabled).To(BeFalse())
		model.cursor = 1
		model.handleSpace()
		Expect(model.selections.ohMyZsh.enabled).To(BeTrue())
		model.nextStep()
		Expect(model.step).To(Equal(StepGitConfig))

		for _, shell := range []string{"bash", "fish"} {
			model = newOhMyZshTestModel(home, shell, false)
			model.step = StepShell
			model.nextStep()
			Expect(model.step).To(Equal(StepGitConfig))
		}
	})

	It("says what opting in can change and that Confirmation lists every file", func() {
		model := newOhMyZshTestModel(home, "zsh", false)
		model.step = StepOhMyZsh

		view := model.View().Content

		Expect(view).To(ContainSubstring("tool-shell plugin's Oh My Zsh setup"))
		Expect(view).To(ContainSubstring("~/.zshrc"))
		Expect(view).To(ContainSubstring("The Confirmation screen lists every file"))
		Expect(view).To(ContainSubstring("It never changes your login shell."))
		Expect(view).To(ContainSubstring("Theme: robbyrussell; plugins: git"))
	})
})
