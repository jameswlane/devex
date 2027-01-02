package winprereq_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/apps/cli/internal/winprereq"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// hresultError is a native error with an exit status of 32 bits, which the
// recorder's fakes can't return.
type hresultError uint32

func (e hresultError) Error() string { return fmt.Sprintf("exit status %#x", uint32(e)) }
func (e hresultError) ExitCode() int { return int(e) }

// On Windows the recorder's fakes are real programs, so native CI runs the same
// lookups and processes as a fresh PC.
var _ = Describe("Git for Windows", func() {
	const manual = "run 'winget install --id Git.Git --exact --source winget'"
	wingetArgs := []string{
		"install", "--id", "Git.Git", "--exact", "--source", "winget", "--no-upgrade",
		"--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity",
	}

	var (
		recorder *sdktest.Recorder
		gitDir   string
		// onPath are the commands that the lookup finds besides those on PATH.
		onPath map[string]string
		// wingetAdds is set when a winget run that worked leaves a Git behind.
		wingetAdds bool
		installed  bool
		asked      string
		out        *bytes.Buffer
		setup      utils.GitSetup
	)

	yes := func(_ context.Context, question string) (bool, error) {
		asked = question
		return true, nil
	}

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "git", "winget")
		recorder.Script("git", []string{"--version"}, sdktest.Response{Stdout: "git version 2.56.1.windows.2"})
		git, err := exec.LookPath("git")
		Expect(err).NotTo(HaveOccurred())
		winget, err := exec.LookPath("winget")
		Expect(err).NotTo(HaveOccurred())
		gitDir = filepath.Dir(git)
		// This terminal opened before any install, so its PATH has neither.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		onPath = map[string]string{"winget": winget}
		wingetAdds, installed, asked, out = true, false, "", &bytes.Buffer{}
		lookPath := func(name string) (string, error) {
			if path := onPath[name]; path != "" {
				return path, nil
			}
			return exec.LookPath(name)
		}
		dirs := func() []string {
			missing := filepath.Join(GinkgoT().TempDir(), "gone")
			if installed || (wingetAdds && len(recorder.Calls("winget")) > 0) {
				return []string{missing, gitDir}
			}
			return []string{missing}
		}
		setup = utils.GitSetup{
			Provider:    winprereq.GitForTest(lookPath, dirs),
			CheckPolicy: func(context.Context) error { return nil },
			Out:         out,
		}
	})

	It("keeps a Git on PATH and runs nothing", func(ctx SpecContext) {
		onPath["git"] = filepath.Join("scoop", "shims", "git")
		setup.Ask, setup.Allowed = yes, true
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(asked).To(BeEmpty())
		Expect(recorder.Calls("winget")).To(BeEmpty())
		Expect(recorder.Calls("git")).To(BeEmpty())
	})

	It("uses a Git that was installed after this terminal opened", func(ctx SpecContext) {
		installed = true
		before := os.Getenv("PATH")
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(recorder.Calls("winget")).To(BeEmpty())
		Expect(os.Getenv("PATH")).To(Equal(before+string(os.PathListSeparator)+gitDir), "it may not hide what is on PATH")
		found, err := exec.LookPath("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Dir(found)).To(Equal(gitDir))
	})

	It("asks, installs, and finds the new Git without a new terminal", func(ctx SpecContext) {
		setup.Ask = yes
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(asked).To(SatisfyAll(ContainSubstring("winget install --id Git.Git"), ContainSubstring("accepts winget's source and package agreements"), ContainSubstring("administrator rights")))
		calls := recorder.Calls("winget")
		Expect(calls).To(HaveLen(1))
		Expect(calls[0].Args).To(Equal(wingetArgs))
		Expect(recorder.Calls("git")).To(HaveLen(1), "the new Git must run before setup goes on")
		Expect(out.String()).To(ContainSubstring("Git is ready: " + gitDir))
		Expect(exec.LookPath("git")).Error().NotTo(HaveOccurred())
	})

	It("installs without a question when the user allowed it", func(ctx SpecContext) {
		setup.Allowed = true
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(recorder.Calls("winget")).To(HaveLen(1))
	})

	It("installs nothing and names the command in a run without prompts", func(ctx SpecContext) {
		Expect(setup.Run(ctx)).To(MatchError(SatisfyAll(ContainSubstring(manual), ContainSubstring("--install-git"))))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})

	It("changes nothing in a dry run", func(ctx SpecContext) {
		setup.Ask, setup.DryRun = yes, true
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would install Git for Windows with 'winget install --id Git.Git"))
		Expect(asked).To(BeEmpty())
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})

	It("doesn't go on when winget reports success but left no Git", func(ctx SpecContext) {
		setup.Allowed, wingetAdds = true, false
		Expect(setup.Run(ctx)).To(MatchError(ContainSubstring("the install finished, but git is missing")))
		Expect(out.String()).NotTo(ContainSubstring("ready"))
	})

	It("keeps winget's error and says what to do next", func(ctx SpecContext) {
		setup.Allowed, wingetAdds = true, false
		recorder.Script("winget", wingetArgs, sdktest.Response{ExitCode: 42, Stdout: "Found Git", Stderr: "No internet connection"})
		err := setup.Run(ctx)
		Expect(err).To(MatchError(SatisfyAll(
			ContainSubstring("couldn't install Git for Windows"), ContainSubstring("Found Git"), ContainSubstring("No internet connection"), ContainSubstring("https://git-scm.com/downloads/win"))))
		var exit *exec.ExitError
		Expect(errors.As(err, &exit)).To(BeTrue())
		Expect(exit.ExitCode()).To(Equal(42))
	})

	// The spinner and Git header were captured from winget show --id Git.Git
	// --exact in a Windows pseudoconsole. Older winget redraws with CR.
	const header = "\x1b[?25l\x1b]9;4;3;0\x1b\\\x1b[38;2;0;120;212m\x1b[H   - \x1b[m\x1b[H\x1b[K\x1b[160C\x1b]9;4;0;0\x1b\\\x1b[H\x1b[?25h" +
		"Found \x1b[96mGit \x1b[m[\x1b[96mGit.Git\x1b[m]\x1b[1m\r\nVersion:\x1b[22m 2.56.1.2\x1b[1m\r\n"
	const download = "   - \r   \\ \r   | \r   / \r  █████▒▒▒▒▒  36.0 MB / 72.0 MB\r  ██████████  100%\r\n"

	It("keeps localized winget diagnostics below the recovery step without redrawing the error", func(ctx SpecContext) {
		setup.Allowed = true
		const detail = "失敗 | C:\\Git - test / 50% ███\rÜberprüfung fehlgeschlagen"
		recorder.Script("winget", wingetArgs, sdktest.Response{ExitCode: 42, Stdout: header + download, Stderr: "\x1b[31m" + detail + "\x1b[0m\r\n"})
		err := setup.Run(ctx)
		Expect(err).To(MatchError(HaveSuffix("https://git-scm.com/downloads/win.\nwinget: exit status 42\nFound Git [Git.Git]\nVersion: 2.56.1.2\n失敗 | C:\\Git - test / 50% ███\nÜberprüfung fehlgeschlagen")))
		Expect(out.String()).NotTo(ContainSubstring("Found Git"))
		Expect(out.String()).NotTo(MatchRegexp("[\\r\\x1b█▒]"))
	})

	It("shows live winget progress on a terminal and starts the error on a fresh line", func(ctx SpecContext) {
		DeferCleanup(winprereq.UseGitTerminal())
		setup.Allowed = true
		const progress = "  █████▒▒▒▒▒  50%\r"
		recorder.Script("winget", wingetArgs, sdktest.Response{ExitCode: 42, Stdout: "Found Git\r\n" + progress, Stderr: "Network unavailable"})
		err := setup.Run(ctx)
		Expect(out.String()).To(HaveSuffix(progress + "\n"))
		Expect(err).To(MatchError(HaveSuffix("exit status 42\nNetwork unavailable")), "stdout is on the screen already")
	})

	It("says that it still waits only when winget is silent, on a line of its own", func() {
		var screen strings.Builder
		winget, waiting := winprereq.GitProgress(&screen)
		_, err := io.WriteString(winget, "  █████▒▒▒▒▒  50%")
		Expect(err).NotTo(HaveOccurred())
		waiting()
		Expect(screen.String()).To(Equal("  █████▒▒▒▒▒  50%"))
		waiting()
		Expect(screen.String()).To(HaveSuffix("50%\nStill waiting for winget to install Git for Windows.\n"))
	})

	It("keeps a cancellation and doesn't call Git ready", func() {
		setup.Allowed = true
		ctx := recorder.CancelAfter("winget", 1)
		Expect(setup.Run(ctx)).To(MatchError(context.Canceled))
		Expect(out.String()).NotTo(ContainSubstring("ready"))
	})

	It("doesn't take a Git that can't run for a ready one", func(ctx SpecContext) {
		installed, setup.Allowed = true, true
		recorder.Script("git", []string{"--version"}, sdktest.Response{ExitCode: 1, Stderr: "missing DLL"})
		Expect(setup.Run(ctx)).To(MatchError(SatisfyAll(ContainSubstring("can't run"), ContainSubstring("missing DLL"))))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})

	It("goes on to the next Git when one can't run", func(ctx SpecContext) {
		broken := filepath.Join(GinkgoT().TempDir(), "broken")
		Expect(os.Mkdir(broken, 0o750)).To(Succeed())
		// No system can start this: it is no Windows program, and its interpreter is missing.
		for _, name := range []string{"git", "git.exe"} {
			Expect(os.WriteFile(filepath.Join(broken, name), []byte("#!/missing\n"), 0o700)).To(Succeed()) //nolint:gosec // a fake program
		}
		setup.Provider = winprereq.GitForTest(exec.LookPath, func() []string { return []string{broken, gitDir} })
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(recorder.Calls("git")).To(HaveLen(1))
		found, err := exec.LookPath("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Dir(found)).To(Equal(gitDir))
	})

	It("installs nothing when a git program in the current folder hides the others", func(ctx SpecContext) {
		setup.Allowed = true
		setup.Provider = winprereq.GitForTest(func(name string) (string, error) {
			return name, &exec.Error{Name: name, Err: exec.ErrDot}
		}, func() []string { return []string{gitDir} })
		Expect(setup.Run(ctx)).To(MatchError(ContainSubstring("go to another folder")))
		Expect(recorder.Calls("winget")).To(BeEmpty())
	})

	DescribeTable("says what to do when winget is missing", func(ctx SpecContext, manager, want string) {
		delete(onPath, "winget")
		if manager != "" {
			onPath[manager] = manager
		}
		setup.Ask, setup.Allowed = yes, true
		Expect(setup.Run(ctx)).To(MatchError(ContainSubstring(want)))
		Expect(asked).To(BeEmpty(), "there is nothing to agree to")
	},
		Entry("without another package manager", "", "install App Installer from the Microsoft Store"),
		Entry("with Chocolatey", "choco", "run 'choco install git'"),
		Entry("with Scoop", "scoop", "run 'scoop install git'"),
	)

	DescribeTable("reads winget's result codes", func(code uint32, want string) {
		err := winprereq.InstallResult(fmt.Errorf("winget: %w", hresultError(code)))
		if want == "" {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		Expect(err).To(MatchError(ContainSubstring(want)))
		Expect(err).To(MatchError(hresultError(code)))
	},
		Entry("already installed", uint32(0x8A150061), ""),
		Entry("the installer says already installed", uint32(0x8A15010D), ""),
		Entry("cancelled", uint32(0x8A15010C), "was cancelled"),
		Entry("administrator rights declined", uint32(0x800704C7), "administrator rights was declined"),
		Entry("no installer", uint32(0x8A150010), "couldn't install"),
	)
})

// The recorder lets only its own fakes run, so this spec does without it.
var _ = It("finds and runs the real Git of a Windows PC through the registry", func(ctx SpecContext) {
	if runtime.GOOS != "windows" {
		Skip("only Windows has a registry")
	}
	GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	status := winprereq.NewGit().Check(ctx)
	if status.Path == "" && os.Getenv("GITHUB_ACTIONS") == "" {
		Skip("this PC has no Git: " + status.Reason)
	}
	Expect(filepath.IsAbs(status.Path)).To(BeTrue(), "%+v", status)
	Expect(exec.LookPath("git")).Error().NotTo(HaveOccurred())
})
