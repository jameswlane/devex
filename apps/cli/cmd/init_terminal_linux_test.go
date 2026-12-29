package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"

	devex "github.com/jameswlane/devex/apps/cli/cmd"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Init in a terminal (#1404)", func() {
	// start runs devex in its own session with a pseudo-terminal as its
	// controlling terminal, as a terminal emulator does.
	start := func(ctx SpecContext, home string, args ...string) (screen *gbytes.Buffer, answer func(string), cmd *exec.Cmd, exited chan error) {
		GinkgoHelper()
		user, tty, err := testhelper.OpenTerminal()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(user.Close)
		cmd = exec.CommandContext(ctx, devex.CLIBinary(), args...)
		cmd.Env = promptingEnv(home)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
		Expect(cmd.Start()).To(Succeed())
		Expect(tty.Close()).To(Succeed())
		screen = gbytes.NewBuffer()
		go func() {
			chunk := make([]byte, 4096)
			for {
				n, err := user.Read(chunk)
				_, _ = screen.Write(chunk[:n])
				if err != nil {
					return
				}
			}
		}()
		exited = make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		answer = func(text string) {
			GinkgoHelper()
			_, err := user.WriteString(text)
			Expect(err).NotTo(HaveOccurred())
		}
		return screen, answer, cmd, exited
	}

	type step struct{ prompt, answer string }

	DescribeTable("SIGTERM stops it while it waits, with no configuration written",
		func(ctx SpecContext, args []string, waitsAt string, steps ...step) {
			home := GinkgoT().TempDir()
			// The built-in templates need plugin metadata this home doesn't have.
			userTemplates := filepath.Join(home, ".config", "devex", "templates")
			Expect(os.MkdirAll(userTemplates, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(userTemplates, "mine.yaml"),
				[]byte("metadata: {name: mine, description: My tools, category: development}\n"), 0o600)).To(Succeed())
			screen, answer, cmd, exited := start(ctx, home, args...)
			for _, s := range steps {
				Eventually(screen, 30*time.Second).Should(gbytes.Say(s.prompt))
				answer(s.answer)
			}
			Eventually(screen, 30*time.Second).Should(gbytes.Say(waitsAt))
			Expect(cmd.Process.Signal(syscall.SIGTERM)).To(Succeed())
			Eventually(exited, 10*time.Second).Should(Receive(HaveOccurred()))
			Expect(dataConfig(home)).NotTo(BeADirectory())
		},
		Entry("at the first question", []string{"init"}, `Select profile`),
		Entry("at a later question", []string{"init"}, `Preferred editor`,
			step{`Select profile`, "4\n"}, step{`Change shell`, "\n"}),
		Entry("at the template mode", []string{"init", "--templates"}, `Choose mode`),
		Entry("in the template list", []string{"init", "--templates"}, `navigate`,
			step{`Choose mode`, "1\n"}),
		Entry("while customizing a template", []string{"init", "--templates"}, `Change editor`,
			step{`Choose mode`, "2\n"}, step{`Select template`, "1\n"}, step{`customize the template`, "y\n"}, step{`Change shell`, "\n"}),
	)

	It("still writes the configuration the answers choose", func(ctx SpecContext) {
		home := GinkgoT().TempDir()
		screen, answer, _, exited := start(ctx, home, "init")
		for _, s := range []step{
			{`Select profile`, "4\n"}, {`Change shell`, "y\n"}, {`Enter shell`, "fish\n"}, {`Preferred editor`, "neovim\n"},
			{`Configure Git`, "n\n"}, {`Configure SSH`, "\n"}, {`global theme`, "\n"},
		} {
			Eventually(screen, 30*time.Second).Should(gbytes.Say(s.prompt))
			answer(s.answer)
		}
		// A desktop session adds questions; their defaults are fine.
		answer("\n\n")
		Eventually(exited, 30*time.Second).Should(Receive(Not(HaveOccurred())))
		written, err := os.ReadFile(filepath.Join(dataConfig(home), "devex.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(written)).To(SatisfyAll(
			ContainSubstring("profile: minimal"), ContainSubstring("shell: fish"), ContainSubstring("editor: neovim"),
			ContainSubstring("configure_git: false"), ContainSubstring("configure_ssh: true")))
	})
})
