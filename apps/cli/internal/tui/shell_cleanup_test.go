package tui

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type failingSetRepo struct {
	*mocks.MockRepository
	failSet bool
}

func (r *failingSetRepo) Set(key, value string) error {
	if r.failSet && strings.HasPrefix(key, installedDefPrefix) {
		return errors.New("disk full")
	}
	return r.MockRepository.Set(key, value)
}

type logCaptureModel struct {
	mu   sync.Mutex
	logs []LogMsg
}

func (m *logCaptureModel) Init() tea.Cmd { return nil }
func (m *logCaptureModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if l, ok := msg.(LogMsg); ok {
		m.mu.Lock()
		m.logs = append(m.logs, l)
		m.mu.Unlock()
	}
	return m, nil
}
func (m *logCaptureModel) View() tea.View { return tea.NewView("") }

func (m *logCaptureModel) messages() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.logs))
	for i, l := range m.logs {
		out[i] = l.Message
	}
	return out
}

func (m *logCaptureModel) reset() {
	m.mu.Lock()
	m.logs = nil
	m.mu.Unlock()
}

var _ = Describe("TUI reinstall startup line cleanup", func() {
	const (
		bashrcRel  = ".bashrc"
		zshrcRel   = ".zshrc"
		fishRel    = ".config/fish/config.fish"
		userHeader = "# user bashrc\n"
		appStay    = "stay"
		appOther   = "other"
		appNew     = "app-c"
		appMystery = "mystery"
		v1Line     = "export PROBE_stay=v1"
		v2Line     = "export PROBE_stay=v2"
		keepLine   = "export PROBE_stay_keep=1"
		sharedLine = "export TUI_SHARED=1"
		v1ZshLine  = "export PROBE_stay_zsh=v1"
		v1FishLine = "set -gx PROBE_stay_fish v1"
		v1Dir      = "~/stay-v1"
		v2Dir      = "~/stay-v2"
		keepDir    = "~/stay-keep"
		v1DirPart  = "stay-v1"
		v2DirPart  = "stay-v2"
		keepPart   = "stay-keep"
		remPrefix  = "  Remove from "
		setupLine  = "export FROM_SETUP=1"
	)

	var (
		home      string
		repo      *failingSetRepo
		settings  config.CrossPlatformSettings
		capture   *logCaptureModel
		program   *tea.Program
		installer *StreamingInstaller
	)

	readFile := func(rel string) string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(home), rel)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	scriptApp := func(name, command string, post ...types.InstallCommand) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:        name,
			Description: "test app",
			Category:    "Utilities",
			Install: []types.InstallOption{{
				Provider: "script",
				Config:   map[string]any{"options": map[string]any{"command": command, "uninstall_command": "true"}},
				Hooks:    types.Hooks{PostInstall: post},
			}},
		}
	}
	bashHook := func(line string, dirs ...string) types.InstallCommand {
		return types.InstallCommand{ShellInit: map[string]string{"bash": line}, Path: dirs}
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		Expect(os.WriteFile(filepath.Join(home, bashrcRel), []byte(userHeader), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, zshrcRel), []byte(userHeader), 0o600)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(home, ".config", "fish"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, fishRel), []byte(userHeader), 0o600)).To(Succeed())

		repo = &failingSetRepo{MockRepository: mocks.NewMockRepository()}
		settings = config.CrossPlatformSettings{HomeDir: home}
		capture = &logCaptureModel{}
		program = tea.NewProgram(capture, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = program.Run()
		}()
		DeferCleanup(func() {
			// Quit does nothing before Run has started, and a skipped spec can end first.
			program.Send(tea.Quit())
			<-done
		})
		installer = NewStreamingInstaller(program, repo, context.Background(), settings)
	})

	DescribeTable("skips terminal-present apps before policy", func(ctx SpecContext, rule string) {
		if rule == "approval" {
			_, public, err := security.GenerateApprovalKey()
			Expect(err).NotTo(HaveOccurred())
			rule = "approval:\n  required: true\n  approvers:\n    - id: it\n      public_key: " + public + "\n"
		}
		old := security.SystemOrgPolicyPath
		DeferCleanup(func() { security.SystemOrgPolicyPath = old })
		security.SystemOrgPolicyPath = filepath.Join(home, "policy.yaml")
		Expect(os.WriteFile(security.SystemOrgPolicyPath, []byte("version: \"1\"\n"+rule), 0600)).To(Succeed())
		installer.precheck = &installedCheckResult{installed: map[string]bool{appStay: true}}
		recorder := NewOutcomeRecorder()
		Expect(installer.InstallApps(WithOutcomeRecorder(ctx, recorder), []types.CrossPlatformApp{scriptApp(appStay, "false")}, settings)).To(Succeed())
		Expect(recorder.Results()[0].Outcome).To(Equal(OutcomeSkipped))
	}, Entry("deny", "applications:\n  deny: [stay]\n"), Entry("approval", "approval"))

	It("logs installed declarative updates and shows the final status without running the package again", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("requires POSIX shell for script provider")
		}
		old := scriptApp(appStay, "true", bashHook(v1Line, v1Dir))
		Expect(installer.InstallApp(ctx, old, settings)).To(Succeed())
		app := scriptApp(appStay, "false", bashHook(v2Line, v2Dir))
		app.Verify.Binary = "sh"
		recorder := NewOutcomeRecorder()
		Expect(installer.InstallApps(WithOutcomeRecorder(ctx, recorder), []types.CrossPlatformApp{app}, settings)).To(Succeed())
		Expect(recorder.Results()[0].Outcome).To(Equal(OutcomeUpdated))
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		const status = "updated stay (already installed)"
		Eventually(capture.messages).Should(ContainElements(status, ContainSubstring("Post-install PATH: add "), ContainSubstring(remPrefix)))
		model := NewModel([]types.CrossPlatformApp{app})
		model.Update(AppCompleteMsg{AppName: appStay, Updated: true})
		Expect(model.status).To(Equal(status))
	})

	It("removes dropped lines across shells on reinstall, keeps shared and non-recorded lines, logs Remove from, and keeps the record", func(ctx SpecContext) {
		_, err := managed.Merge(filepath.Join(home, bashrcRel), []string{setupLine})
		Expect(err).NotTo(HaveOccurred())

		v1 := scriptApp(appStay, "true", types.InstallCommand{
			ShellInit: map[string]string{"bash": v1Line, "zsh": v1ZshLine, "fish": v1FishLine},
			Path:      []string{v1Dir, keepDir},
		}, bashHook(keepLine), bashHook(setupLine))
		Expect(installer.InstallApp(shellrc.WithShell(ctx, "zsh"), v1, settings)).To(Succeed())
		Expect(installer.InstallApp(shellrc.WithShell(ctx, "fish"), v1, settings)).To(Succeed())
		Expect(installer.InstallApp(shellrc.WithShell(ctx, "bash"), v1, settings)).To(Succeed())

		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v1Line), ContainSubstring(keepLine), ContainSubstring(v1DirPart), ContainSubstring(keepPart)))
		Expect(readFile(zshrcRel)).To(ContainSubstring(v1ZshLine))
		Expect(readFile(fishRel)).To(ContainSubstring(v1FishLine))

		capture.reset()
		v2 := scriptApp(appStay, "true", bashHook(v2Line, v2Dir, keepDir), bashHook(keepLine))
		Expect(installer.InstallApp(shellrc.WithShell(ctx, "bash"), v2, settings)).To(Succeed())

		bashContent := readFile(bashrcRel)
		Expect(bashContent).To(And(
			ContainSubstring(setupLine),
			ContainSubstring(keepLine),
			ContainSubstring(keepPart),
			ContainSubstring(v2Line),
			ContainSubstring(v2DirPart),
			Not(ContainSubstring(v1Line)),
			Not(ContainSubstring(v1DirPart)),
		))
		Expect(strings.Index(bashContent, keepLine)).To(BeNumerically("<", strings.Index(bashContent, v2Line)), "shared line stays in place")
		Expect(readFile(zshrcRel)).To(And(ContainSubstring(keepPart), Not(ContainSubstring(v1ZshLine)), Not(ContainSubstring(v1DirPart))))
		Expect(readFile(fishRel)).To(And(ContainSubstring(keepPart), Not(ContainSubstring(v1FishLine)), Not(ContainSubstring(v1DirPart))))

		Eventually(capture.messages).Should(ContainElement(remPrefix + filepath.Join(home, bashrcRel) + ": " + v1Line))
		Eventually(capture.messages).Should(ContainElement(remPrefix + filepath.Join(home, zshrcRel) + ": " + v1ZshLine))
		Eventually(capture.messages).Should(ContainElement(remPrefix + filepath.Join(home, fishRel) + ": " + v1FishLine))

		rec, err := shellrc.Recorded(appStay)
		Expect(err).NotTo(HaveOccurred())
		Expect(rec.Init["bash"]).To(ContainElements(v1Line, keepLine, v2Line))
		Expect(rec.Dirs).To(ContainElements(v1Dir, keepDir, v2Dir))
	})

	It("keeps old lines when install or registration fails, and removes them on retry", func(ctx SpecContext) {
		v1 := scriptApp(appStay, "true", bashHook(v1Line, v1Dir))
		Expect(installer.InstallApp(ctx, v1, settings)).To(Succeed())

		Expect(installer.InstallApp(ctx, scriptApp(appStay, "false", bashHook(v2Line)), settings)).NotTo(Succeed())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v1Line), ContainSubstring(v1DirPart)))

		repo.failSet = true
		v2 := scriptApp(appStay, "true", bashHook(v2Line, v2Dir))
		Expect(installer.InstallApp(ctx, v2, settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v1Line), ContainSubstring(v2Line)))

		repo.failSet = false
		Expect(installer.InstallApp(ctx, v2, settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v2Line), ContainSubstring(v2DirPart), Not(ContainSubstring(v1Line)), Not(ContainSubstring(v1DirPart))))
	})

	It("hands over shared lines to another tracked app and keeps lines when another app's definition is unavailable", func(ctx SpecContext) {
		sharedHook := bashHook(v1Line)
		Expect(installer.InstallApp(ctx, scriptApp(appStay, "true", sharedHook), settings)).To(Succeed())
		Expect(installer.InstallApp(ctx, scriptApp(appOther, "true", sharedHook), settings)).To(Succeed())

		Expect(installer.InstallApp(ctx, scriptApp(appStay, "true", bashHook(v2Line)), settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v1Line), ContainSubstring(v2Line)))
		otherRec, err := shellrc.Recorded(appOther)
		Expect(err).NotTo(HaveOccurred())
		Expect(otherRec.Init["bash"]).To(Equal([]string{v1Line}))

		Expect(repo.AddApp(appMystery)).To(Succeed())
		capture.reset()
		Expect(installer.InstallApp(ctx, scriptApp(appOther, "true"), settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(ContainSubstring(v1Line))
		Eventually(capture.messages).Should(ContainElement(
			"  Keep in " + filepath.Join(home, bashrcRel) + ", because the definition of " + appMystery + " is unavailable and it may need this line: " + v1Line,
		))
	})

	It("warns without failing the install when removing old lines fails, redacts tokens, and leaves lines in the record", func(ctx SpecContext) {
		const secret = "tui-dummy-secret"
		tokenLine := "export DEMO_TOKEN=" + secret
		v1 := scriptApp(appStay, "true", bashHook(tokenLine))
		Expect(installer.InstallApp(ctx, v1, settings)).To(Succeed())

		damaged := strings.ReplaceAll(readFile(bashrcRel), managed.End+"\n", "")
		Expect(os.WriteFile(filepath.Join(home, bashrcRel), []byte(damaged), 0o600)).To(Succeed())

		capture.reset()
		v2 := scriptApp(appStay, "true")
		Expect(installer.InstallApp(ctx, v2, settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(ContainSubstring(tokenLine))
		Eventually(capture.messages).Should(ContainElement(ContainSubstring("Could not remove old startup lines")))

		rec, err := shellrc.Recorded(appStay)
		Expect(err).NotTo(HaveOccurred())
		Expect(rec.Init["bash"]).To(ContainElement(tokenLine))

		// Repair the block marker and reinstall: the old line is removed and its secret is redacted from TUI logs.
		capture.reset()
		Expect(os.WriteFile(filepath.Join(home, bashrcRel), []byte(damaged+managed.End+"\n"), 0o600)).To(Succeed())
		Expect(installer.InstallApp(ctx, v2, settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(Equal(userHeader))
		Eventually(capture.messages).Should(ContainElement(remPrefix + filepath.Join(home, bashrcRel) + ": export DEMO_TOKEN=[REDACTED]"))
		Expect(strings.Join(capture.messages(), "\n")).NotTo(ContainSubstring(secret))
	})

	DescribeTable("keeps a shared line in place without churn when A drops it and C declares it in InstallApps", func(ctx SpecContext, cFirst bool) {
		sharedHook := bashHook(sharedLine)
		Expect(installer.InstallApps(ctx, []types.CrossPlatformApp{scriptApp(appStay, "true", sharedHook)}, settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(ContainSubstring(sharedLine))

		apps := []types.CrossPlatformApp{
			scriptApp(appStay, "true", bashHook(v2Line)),
			scriptApp(appNew, "true", sharedHook),
		}
		if cFirst {
			apps[0], apps[1] = apps[1], apps[0]
		}
		capture.reset()
		Expect(installer.InstallApps(ctx, apps, settings)).To(Succeed())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(sharedLine), ContainSubstring(v2Line)))
		Expect(strings.Join(capture.messages(), "\n")).NotTo(ContainSubstring(sharedLine))

		recC, err := shellrc.Recorded(appNew)
		Expect(err).NotTo(HaveOccurred())
		Expect(recC.Init["bash"]).To(Equal([]string{sharedLine}))
	},
		Entry("A before C", false),
		Entry("C before A", true),
	)

	It("removes the old line in InstallApps when C fails to install", func(ctx SpecContext) {
		sharedHook := bashHook(sharedLine)
		Expect(installer.InstallApps(ctx, []types.CrossPlatformApp{scriptApp(appStay, "true", sharedHook)}, settings)).To(Succeed())

		apps := []types.CrossPlatformApp{
			scriptApp(appStay, "true", bashHook(v2Line)),
			scriptApp(appNew, "false", sharedHook),
		}
		Expect(installer.InstallApps(ctx, apps, settings)).NotTo(Succeed())
		Expect(readFile(bashrcRel)).To(And(ContainSubstring(v2Line), Not(ContainSubstring(sharedLine))))
	})
})
