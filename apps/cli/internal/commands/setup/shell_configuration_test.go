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

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Shell setup plugin contract", func() {
	var pluginPath string

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("shell fixture requires POSIX sh")
		}
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("SHELL", "/bin/bash")

		info, err := json.Marshal(sdk.PluginInfo{
			APIVersion:  sdk.APIVersion,
			Name:        "tool-shell",
			Version:     "2.0.0",
			Description: "v2 shell setup fixture",
			Commands:    []sdk.PluginCommand{{Name: "setup"}},
		})
		Expect(err).NotTo(HaveOccurred())

		// V2 shell setup fixture: reads selected_shell from request.json and writes the target rc file.
		script := `#!/bin/sh
if [ "$1" = --plugin-info ]; then
  printf '%s\n' '` + string(info) + `'
  exit 0
fi
REQ="$2"
RESP="$4"
SHELL_NAME=$(sed -n 's/.*"selected_shell":"\([^"]*\)".*/\1/p' "$REQ")
case "$SHELL_NAME" in
  bash)
    if [ -d "$HOME/.bashrc" ]; then
      printf '%s\n' '{"type":"result","item":"bash","status":"failed","error":"failed to add configurations to .bashrc: is a directory"}' >> "$RESP"
      exit 1
    fi
    printf '# DevEx Shell Configuration\n' > "$HOME/.bashrc"
    printf '%s\n' '{"type":"result","item":"bash","status":"installed"}' >> "$RESP"
    ;;
  fish)
    mkdir -p "$HOME/.config/fish"
    printf '# DevEx Shell Configuration\n' > "$HOME/.config/fish/config.fish"
    printf '%s\n' '{"type":"result","item":"fish","status":"installed"}' >> "$RESP"
    ;;
  zsh)
    printf '# DevEx Shell Configuration\n' > "$HOME/.zshrc"
    printf '%s\n' '{"type":"result","item":"zsh","status":"installed"}' >> "$RESP"
    ;;
  *)
    printf '%s\n' '{"type":"result","item":"shell","status":"failed","error":"unsupported shell"}' >> "$RESP"
    exit 1
    ;;
esac
`
		pluginPath = filepath.Join(GinkgoT().TempDir(), "devex-plugin-tool-shell")
		Expect(os.WriteFile(pluginPath, []byte(script), 0o700)).To(Succeed())
	})

	It("builds a v2 setup request carrying only selected_shell", func() {
		req, err := shellSetupRequest("fish")
		Expect(err).NotTo(HaveOccurred())
		Expect(req.APIVersion).To(Equal(sdk.APIVersion))
		Expect(req.Command).To(Equal("setup"))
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
	})

	It("honors an explicit fish selection even when the current shell is bash", func(ctx SpecContext) {
		Expect(runShellSetup(ctx, pluginPath, "fish")).To(Succeed())
		Expect(filepath.Join(os.Getenv("HOME"), ".config", "fish", "config.fish")).To(BeAnExistingFile())
		Expect(filepath.Join(os.Getenv("HOME"), ".bashrc")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(os.Getenv("HOME"), ".zshrc")).NotTo(BeAnExistingFile())
	})

	It("reports structured v2 failures cleanly", func(ctx SpecContext) {
		Expect(os.Mkdir(filepath.Join(os.Getenv("HOME"), ".bashrc"), 0755)).To(Succeed())
		err := runShellSetup(ctx, pluginPath, "bash")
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
		Expect(runShellSetup(ctx, pluginPath, "bash")).To(MatchError(ContainSubstring("context canceled")))
		Expect(runShellSetup(context.Background(), filepath.Join(GinkgoT().TempDir(), "missing"), "bash")).To(MatchError(ContainSubstring("tool-shell setup failed")))
	})

	It("quotes the recovery shell argument safely", func(ctx SpecContext) {
		shell := `bash'; echo injected; '`
		model := &SetupModel{}
		model.recordShellConfigurationFailure(shell, errors.New("retry configuration"))
		_, recovery, found := strings.Cut(model.installation.getErrors()[0], "Recover: ")
		Expect(found).To(BeTrue())
		Expect(recovery).To(HavePrefix("devex plugin run tool-shell setup --selected-shell "))

		quotedArg := strings.TrimPrefix(recovery, "devex plugin run tool-shell setup --selected-shell ")
		output, err := exec.CommandContext(ctx, "sh", "-c", "printf '%s' "+quotedArg).CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		Expect(string(output)).To(Equal(shell))
	})

	It("includes the reason and recovery command in both final summaries", func() {
		model := &SetupModel{step: StepComplete, system: SystemInfo{shells: []string{"bash"}}}
		model.recordShellConfigurationFailure("bash", errors.New("permission denied"))
		for _, summary := range []string{model.View(), captureAutomatedCompletion(model)} {
			Expect(summary).To(Or(ContainSubstring("completed with 1 errors"), ContainSubstring("Completed with Issues")))
			Expect(summary).To(ContainSubstring("permission denied"))
			Expect(summary).To(ContainSubstring("devex plugin run tool-shell setup --selected-shell 'bash'"))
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
