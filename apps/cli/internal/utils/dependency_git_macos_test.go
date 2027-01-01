package utils_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Git on macOS", func() {
	const noTools = "xcode-select: error: unable to get active developer directory"

	var (
		recorder *sdktest.Recorder
		tools    string
		out      *bytes.Buffer
		ticks    int
		onTick   func()
		setup    utils.GitSetup
	)

	// developerDir creates a developer directory with a Git in it.
	developerDir := func(dir string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Join(dir, "usr", "bin"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "usr", "bin", "git"), nil, 0o600)).To(Succeed())
	}
	selected := func(dir string) {
		GinkgoHelper()
		recorder.Script("xcode-select", []string{"-p"}, sdktest.Response{Stdout: dir + "\n"})
	}
	installTools := func() {
		GinkgoHelper()
		developerDir(tools)
		selected(tools)
	}
	requests := func() int {
		GinkgoHelper()
		count := 0
		for _, call := range recorder.Calls("xcode-select") {
			if len(call.Args) == 1 && call.Args[0] == "--install" {
				count++
			}
		}
		return count
	}
	answer := func(yes bool, asked *string) func(context.Context, string) (bool, error) {
		return func(_ context.Context, question string) (bool, error) {
			*asked = question
			return yes, nil
		}
	}

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "git", "xcode-select")
		recorder.Script("xcode-select", []string{"-p"}, sdktest.Response{ExitCode: 2, Stderr: noTools})
		recorder.Script("git", []string{"--version"}, sdktest.Response{Stdout: "git version 2.50.1 (Apple Git-155)"})
		tools = filepath.Join(GinkgoT().TempDir(), "CommandLineTools")
		out = &bytes.Buffer{}
		ticks, onTick = 0, func() {}
		placeholder, err := exec.LookPath("git")
		Expect(err).NotTo(HaveOccurred())
		setup = utils.GitSetup{
			Provider: utils.MacGitForTest(placeholder, tools, func(ctx context.Context) error {
				ticks++
				onTick()
				return ctx.Err()
			}),
			CheckPolicy: func(context.Context) error { return nil },
			Out:         out,
		}
	})

	Describe("when it is ready", func() {
		It("starts without a question or an install", func(ctx SpecContext) {
			installTools()
			Expect(setup.Run(ctx)).To(Succeed())
			Expect(requests()).To(BeZero())
			Expect(out.String()).To(BeEmpty())
		})

		It("keeps another Git on PATH and doesn't look for the tools", func(ctx SpecContext) {
			setup.Provider = utils.MacGitForTest("/usr/bin/not-the-git-on-path", tools, nil)
			Expect(setup.Run(ctx)).To(Succeed())
			Expect(recorder.Calls("xcode-select")).To(BeEmpty())
			Expect(recorder.Calls("git")).To(BeEmpty())
		})
	})

	Describe("when the tools are absent", func() {
		AfterEach(func() {
			Expect(recorder.Calls("git")).To(BeEmpty(), "running the placeholder opens a window")
		})

		It("names the command in a run without prompts and installs nothing", func(ctx SpecContext) {
			err := setup.Run(ctx)
			Expect(err).To(MatchError(SatisfyAll(ContainSubstring("git is missing"), ContainSubstring("'xcode-select --install'"), ContainSubstring("--install-git"))))
			Expect(requests()).To(BeZero())
		})

		It("installs nothing when the answer is no", func(ctx SpecContext) {
			var asked string
			setup.Ask = answer(false, &asked)
			Expect(setup.Run(ctx)).To(MatchError(ContainSubstring("run 'xcode-select --install'")))
			Expect(asked).To(SatisfyAll(ContainSubstring("window"), ContainSubstring("license"), HaveSuffix("[y/N]: ")))
			Expect(requests()).To(BeZero())
		})

		It("says that the install is pending when nobody can use the window", func(ctx SpecContext) {
			setup.Allowed = true
			Expect(setup.Run(ctx)).To(SatisfyAll(MatchError(utils.ErrGitPending), MatchError(ContainSubstring("run this command again"))))
			Expect(requests()).To(Equal(1))
			Expect(ticks).To(BeZero())
			Expect(out.String()).NotTo(ContainSubstring("ready"))
		})

		It("gives up with a pending install, never a ready one", func(ctx SpecContext) {
			var asked string
			setup.Ask = answer(true, &asked)
			Expect(setup.Run(ctx)).To(MatchError(utils.ErrGitPending))
			Expect(requests()).To(Equal(1))
			Expect(ticks).To(BeNumerically(">", 1))
			Expect(out.String()).NotTo(ContainSubstring("ready"))
		})

		It("keeps the cancellation when the user stops waiting", func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			onTick = cancel
			setup.Ask, setup.Allowed = answer(true, new(string)), true
			Expect(setup.Run(ctx)).To(SatisfyAll(MatchError(context.Canceled), MatchError(utils.ErrGitPending)))
			Expect(ticks).To(Equal(1))
		})

		It("reports the error of a request that fails", func(ctx SpecContext) {
			recorder.Script("xcode-select", []string{"--install"}, sdktest.Response{ExitCode: 1, Stderr: "Can't install the software"})
			setup.Allowed = true
			err := setup.Run(ctx)
			Expect(err).To(MatchError(ContainSubstring("Can't install the software")))
			Expect(err).NotTo(MatchError(utils.ErrGitPending))
			var exit *exec.ExitError
			Expect(errors.As(err, &exit)).To(BeTrue())
		})

		It("installs nothing that the organization policy refuses", func(ctx SpecContext) {
			setup.Allowed = true
			setup.CheckPolicy = func(context.Context) error { return errors.New("denied by Example Corp") }
			Expect(setup.Run(ctx)).To(MatchError(ContainSubstring("denied by Example Corp")))
			Expect(requests()).To(BeZero())
		})

		DescribeTable("a dry run says what would happen and changes nothing", func(ctx SpecContext, change func(), want string) {
			setup.DryRun = true
			change()
			Expect(setup.Run(ctx)).To(Succeed())
			Expect(out.String()).To(SatisfyAll(HavePrefix("Git is missing"), ContainSubstring("xcode-select --install"), ContainSubstring(want)))
			Expect(requests()).To(BeZero())
		},
			Entry("with prompts", func() { setup.Ask = answer(true, new(string)) }, "after asking you"),
			Entry("with the flag", func() { setup.Allowed = true }, "allowed by --install-git"),
			Entry("without either", func() {}, "would stop here"),
		)

		It("stops a dry run that runs Git itself", func(ctx SpecContext) {
			setup.DryRun, setup.PreviewNeedsGit, setup.Allowed = true, true, true
			Expect(setup.Run(ctx)).To(MatchError(ContainSubstring("run 'xcode-select --install'")))
			Expect(requests()).To(BeZero())
		})
	})

	It("waits for the window, then checks Git again before it goes on", func(ctx SpecContext) {
		onTick = func() {
			if ticks == 3 {
				installTools()
			}
		}
		setup.Ask = answer(true, new(string))
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(ticks).To(Equal(3))
		Expect(requests()).To(Equal(1))
		Expect(recorder.Calls("git")).NotTo(BeEmpty())
		Expect(out.String()).To(SatisfyAll(ContainSubstring("Press Ctrl+C to stop waiting"), ContainSubstring("Git is ready: ")))
	})

	It("offers the install when a macOS upgrade removed the selected tools", func(ctx SpecContext) {
		selected(tools)
		Expect(setup.Run(ctx)).To(MatchError(SatisfyAll(ContainSubstring(tools+", which has no Git"), ContainSubstring("xcode-select --install"))))
	})

	It("names the switch command when another directory is selected, and goes on once it ran", func(ctx SpecContext) {
		developerDir(tools)
		selected(filepath.Join(GinkgoT().TempDir(), "Xcode.app", "Contents", "Developer"))
		setup.Allowed = true
		Expect(setup.Run(ctx)).To(MatchError(ContainSubstring("run 'sudo xcode-select --switch " + tools + "'")))
		Expect(requests()).To(BeZero())
	})

	It("tells a waiting user what else is needed, once", func(ctx SpecContext) {
		onTick = func() {
			switch ticks {
			case 1:
				developerDir(tools)
				selected("/Applications/Gone.app/Contents/Developer")
			case 4:
				selected(tools)
			}
		}
		setup.Ask = answer(true, new(string))
		Expect(setup.Run(ctx)).To(Succeed())
		Expect(bytes.Count(out.Bytes(), []byte("Still waiting: "))).To(Equal(1))
	})

	DescribeTable("doesn't take a Git that can't run for a ready one", func(ctx SpecContext, output, fix string) {
		installTools()
		recorder.Script("git", []string{"--version"}, sdktest.Response{ExitCode: 69, Stderr: output})
		setup.Allowed = true
		Expect(setup.Run(ctx)).To(MatchError(SatisfyAll(ContainSubstring(output), ContainSubstring(fix))))
		Expect(requests()).To(BeZero())
	},
		Entry("the Xcode license", "You have not agreed to the Xcode license agreements.", "run 'sudo xcodebuild -license accept'"),
		Entry("another error", "xcrun: error: missing xcrun", "run 'git --version'"),
	)
})
