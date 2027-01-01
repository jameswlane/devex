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
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type oldShellPlugin struct{ configurationPluginExecutor }

func (oldShellPlugin) EnsurePluginVersionWithContext(_ context.Context, name, version string) (sdk.PluginMetadata, error) {
	Expect(name).To(Equal("tool-shell"))
	Expect(version).To(Equal("0.4.0"))
	return sdk.PluginMetadata{}, errors.New("update unavailable")
}

var _ = Describe("PowerShell setup", func() {
	It("only offers PowerShell on Windows and requires the first supporting plugin", func(ctx SpecContext) {
		original := SupportedShells
		DeferCleanup(func() { SupportedShells = original })
		SupportedShells = supportedShells("linux")
		_, err := shellSetupRequest(shellrc.PowerShell)
		Expect(err).To(HaveOccurred())
		SupportedShells = supportedShells("windows")
		Expect(SupportedShells).To(Equal([]string{"zsh", "bash", "fish", shellrc.PowerShell}))
		req, err := shellSetupRequest(shellrc.PowerShell)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(req.Settings)).To(MatchJSON(`{"selected_shell":"powershell"}`))
		Expect(runShellSetup(ctx, oldShellPlugin{}, shellrc.PowerShell)).To(MatchError("update unavailable"))
	})
	It("lists both changed profiles and undoes their setup snapshots after switching to bash", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		DeferCleanup(shellrc.PinWindowsForTesting(true))
		one, two := filepath.Join(home, "Core", shellrc.ProfileName), filepath.Join(home, "Desktop", shellrc.ProfileName)
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return []powershell.Edition{{Profile: one, Core: true}, {Profile: two}}, nil
		}))
		hook := types.InstallCommand{ShellInit: map[string]string{shellrc.PowerShell: "$env:DEMO = 'ready'"}}
		Expect(shellrc.ApplyHook(shellrc.WithShell(ctx, shellrc.PowerShell), hook)).To(BeTrue())
		before, err := os.ReadFile(one)
		Expect(err).NotTo(HaveOccurred())
		m := &SetupModel{system: SystemInfo{shells: []string{"bash"}}}
		m.settings.HomeDir = home
		m.beginSystemUndo(ctx)
		_, err = shellrc.RemoveActions(ctx, shellrc.Declared([]types.InstallCommand{hook}), shellrc.Actions{}, false)
		Expect(err).NotTo(HaveOccurred())
		m.finishSystemUndo()
		Expect(strings.Join(m.installation.getChanges(), "\n")).To(And(ContainSubstring(one), ContainSubstring(two)))
		result, err := undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(os.ReadFile(one)).To(Equal(before))
		Expect(os.ReadFile(two)).To(Equal(before))
	})
	It("names profile paths and policy failures even without a plugin to describe defaults", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		one, two := filepath.Join(home, "core.ps1"), filepath.Join(home, "desktop.ps1")
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return []powershell.Edition{{Profile: one, Core: true}, {Profile: two, Blocked: "Restricted"}}, nil
		}))
		m := &SetupModel{step: StepComplete, system: SystemInfo{shells: []string{shellrc.PowerShell}}}
		m.refreshPluginPreviews(ctx, nil)
		Expect(m.renderInstallPlan()).To(And(ContainSubstring(one), ContainSubstring(two), ContainSubstring("would fail: Restricted")))
		for _, text := range []string{m.View().Content, captureAutomatedCompletion(m)} {
			Expect(text).To(ContainSubstring("new PowerShell window"))
			Expect(text).NotTo(ContainSubstring("exec powershell"))
		}
	})
})

var _ = Describe("Shell setup plugin contract", Ordered, func() {
	var pluginPath string

	BeforeAll(func(ctx SpecContext) {
		_, source, _, ok := runtime.Caller(0)
		Expect(ok).To(BeTrue())
		pluginDir := filepath.Join(filepath.Dir(source), "../../../../../packages/tool-shell")
		pluginPath = testhelper.Executable(testhost.TempDir(GinkgoT()), "devex-plugin-tool-shell")
		cmd := exec.CommandContext(ctx, "go", "build", "-o", pluginPath, ".")
		cmd.Dir = pluginDir
		output, err := cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
	}, NodeTimeout(time.Minute))

	BeforeEach(func() {
		testhelper.SetProfileEnv(GinkgoT(), testhost.TempDir(GinkgoT()))
		GinkgoT().Setenv("SHELL", "/bin/bash")
	})

	It("calls an advertised command and sends only selected_shell via protocol v2", func(ctx SpecContext) {
		output, err := exec.CommandContext(ctx, pluginPath, "--plugin-info").Output()
		Expect(err).NotTo(HaveOccurred())
		var info sdk.PluginInfo
		Expect(json.Unmarshal(output, &info)).To(Succeed())
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		commands := make([]string, 0, len(info.Commands))
		for _, command := range info.Commands {
			commands = append(commands, command.Name)
		}

		req, err := shellSetupRequest("fish")
		Expect(err).NotTo(HaveOccurred())
		Expect(req.APIVersion).To(Equal(sdk.APIVersion))
		Expect(commands).To(ContainElement(req.Command))
		var settings map[string]any
		Expect(json.Unmarshal(req.Settings, &settings)).To(Succeed())
		Expect(settings).To(Equal(map[string]any{"selected_shell": "fish"}))

		_, err = shellSetupRequest("tcsh")
		Expect(err).To(MatchError(ContainSubstring("unsupported shell")))
	})

	It("configures only bash through setup's real plugin discovery and invocation", func(ctx SpecContext) {
		pluginBootstrap, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(pluginBootstrap.GetManager().InstallPlugin(pluginPath, "tool-shell")).To(Succeed())
		model := &SetupModel{}
		Expect(model.handleShellConfiguration(ctx, pluginBootstrap, "bash")).To(Succeed())
		content, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".bashrc"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(ContainSubstring("# DevEx Shell Configuration"))
		Expect(filepath.Join(os.Getenv("HOME"), ".zshrc")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(os.Getenv("HOME"), ".config", "fish")).NotTo(BeADirectory())

		// Re-running setup must also preserve other shells' existing files.
		zshrc := filepath.Join(os.Getenv("HOME"), ".zshrc")
		fishrc := filepath.Join(os.Getenv("HOME"), ".config", "fish", "config.fish")
		Expect(os.MkdirAll(filepath.Dir(fishrc), 0755)).To(Succeed())
		for _, path := range []string{zshrc, fishrc} {
			Expect(os.WriteFile(path, []byte("keep existing configuration\n"), 0644)).To(Succeed())
		}
		Expect(model.handleShellConfiguration(ctx, pluginBootstrap, "bash")).To(Succeed())
		for _, path := range []string{zshrc, fishrc} {
			content, err := os.ReadFile(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(content)).To(Equal("keep existing configuration\n"))
		}
	})

	It("honors an explicit fish selection even when the current shell is bash", func(ctx SpecContext) {
		Expect(runShellSetup(ctx, installedExecutor(pluginPath, "tool-shell"), "fish")).To(Succeed())
		Expect(filepath.Join(os.Getenv("HOME"), ".config", "fish", "config.fish")).To(BeAnExistingFile())
		Expect(filepath.Join(os.Getenv("HOME"), ".bashrc")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(os.Getenv("HOME"), ".zshrc")).NotTo(BeAnExistingFile())
	})

	It("reports structured v2 failures cleanly", func(ctx SpecContext) {
		Expect(os.Mkdir(filepath.Join(os.Getenv("HOME"), ".bashrc"), 0755)).To(Succeed())
		err := runShellSetup(ctx, installedExecutor(pluginPath, "tool-shell"), "bash")
		Expect(err).To(MatchError(ContainSubstring("failed to add configurations")))
		Expect(err.Error()).To(ContainSubstring(".bashrc"))
	})

	It("reports a missing plugin with installation guidance", func(ctx SpecContext) {
		pluginBootstrap, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		Expect((&SetupModel{}).handleShellConfiguration(ctx, pluginBootstrap, "bash")).To(MatchError(ContainSubstring("rerun 'devex setup'")))
	})

	It("propagates cancellation and process launch failures", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(runShellSetup(ctx, installedExecutor(pluginPath, "tool-shell"), "bash")).To(MatchError(ContainSubstring("context canceled")))
		Expect(runShellSetup(context.Background(), managerExecutor{sdk.NewExecutableManager(GinkgoT().TempDir())}, "bash")).To(MatchError(ContainSubstring("tool-shell setup failed")))
	})

	It("quotes the recovery shell argument safely", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("POSIX sh quoting test requires /bin/sh")
		}
		shell := `bash'; echo injected; '`
		model := &SetupModel{}
		model.recordShellConfigurationFailure(shell, errors.New("retry configuration"))
		_, recovery, found := strings.Cut(model.installation.getErrors()[0], "Recover: ")
		Expect(found).To(BeTrue())
		Expect(recovery).To(HavePrefix("devex plugin run tool-shell setup --selected-shell="))

		quotedArg := strings.TrimPrefix(recovery, "devex plugin run tool-shell setup --selected-shell=")
		output, err := exec.CommandContext(ctx, "sh", "-c", "printf '%s' "+quotedArg).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(string(output)).To(Equal(shell))
	})

	It("includes the reason and recovery command in both final summaries", func() {
		model := &SetupModel{step: StepComplete, system: SystemInfo{shells: []string{"bash"}}}
		model.recordShellConfigurationFailure("bash", errors.New("permission denied"))
		for _, summary := range []string{model.View().Content, captureAutomatedCompletion(model)} {
			Expect(summary).To(Or(ContainSubstring("completed with 1 errors"), ContainSubstring("Completed with Issues")))
			Expect(summary).To(ContainSubstring("permission denied"))
			Expect(summary).To(ContainSubstring("devex plugin run tool-shell setup --selected-shell='bash'"))
			Expect(summary).NotTo(ContainSubstring("Your environment is configured"))
		}
	})
})

func captureAutomatedCompletion(model *SetupModel) string {
	reader, writer, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	stdout := os.Stdout
	os.Stdout = writer
	defer func() { os.Stdout = stdout }()
	printAutomatedSetupCompletion(model)
	Expect(writer.Close()).To(Succeed())
	output, err := io.ReadAll(reader)
	Expect(err).NotTo(HaveOccurred())
	Expect(reader.Close()).To(Succeed())
	return string(output)
}

// managerExecutor runs plugins straight from an SDK manager, without the
// bootstrap's registry update.
type managerExecutor struct{ *sdk.ExecutableManager }

func (m managerExecutor) RunPluginWithOptions(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return m.Run(ctx, name, req, opts)
}

func installedExecutor(path, name string) managerExecutor {
	manager := sdk.NewExecutableManager(testhost.TempDir(GinkgoT()))
	Expect(manager.InstallPlugin(path, name)).To(Succeed())
	return managerExecutor{manager}
}
