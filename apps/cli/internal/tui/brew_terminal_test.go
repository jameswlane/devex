//go:build darwin || linux

package tui

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/term"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Like sudo, the stand-in brew opens its controlling terminal independently of
// stdin. Give each byte a separate read, even if input is in canonical mode.
const promptBrew = `
exec 3<&0 </dev/tty
saved=$(stty -g) || exit 1
# macOS revokes the slave when its session leader exits. Keep the session
# alive until Bubble Tea has restored the terminal and the test has checked it.
trap 'read -r <&3' EXIT
trap 'interrupted=yes' INT
stty -echo -icanon min 0 time 20
printf '?'>/dev/tty
# Read 11 characters and Return, timing out after two seconds of silence.
answer=$(dd bs=1 count=12 2>/dev/null)
stty "$saved"
if [[ $interrupted == yes ]]; then
    echo interrupted
    exit 130
fi
printf 'received <%s>\n' "$answer"
`

// useInstallTerminal makes tty the terminal a macOS install hands to Homebrew.
func useInstallTerminal(tty *os.File) {
	goos, in, run, writer := brewTerminalOS, installTerminalIn, runProviderRequest, tuiErrWriter
	DeferCleanup(func() { brewTerminalOS, installTerminalIn, runProviderRequest, tuiErrWriter = goos, in, run, writer })
	brewTerminalOS, installTerminalIn, tuiErrWriter = "darwin", tty, io.Discard
}

var _ = Describe("Homebrew terminal handoff", func() {
	It("turns echo back on after a killed password prompt", func() {
		master, tty, err := pty.Open()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _, _ = master.Close(), tty.Close() })
		before, err := term.GetState(int(tty.Fd()))
		Expect(err).NotTo(HaveOccurred())
		useInstallTerminal(tty)
		runProviderRequest = func(ctx context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
			stty := exec.CommandContext(ctx, "stty", "-echo", "-icanon")
			stty.Stdin = tty
			Expect(stty.Run()).To(Succeed())
			return sdk.Response{}, errors.New("signal: killed")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		DeferCleanup(cancel)
		app := providerApp("Docker", "brew", "docker-desktop")
		app.Install[0].Config["cask"] = true
		model := NewModel([]types.CrossPlatformApp{app})
		p := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(tty), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
		si := &StreamingInstaller{program: p, ctx: ctx, repo: &MockRepository{}, config: DefaultInstallerConfig()}
		Expect(runInstallationProgram(ctx, cancel, model, p, func() error {
			return si.executeInstallCommand(ctx, app, &app.Install[0])
		})).To(MatchError(ContainSubstring("signal: killed")))

		after, err := term.GetState(int(tty.Fd()))
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(before))
	})

	DescribeTable("leaves the password prompt alone and restores the terminal", func(batch, interrupt bool) {
		master, tty, err := pty.Open()
		Expect(err).NotTo(HaveOccurred())
		state := func() *term.State {
			s, err := term.GetState(int(tty.Fd()))
			Expect(err).NotTo(HaveOccurred())
			return s
		}
		before := state()
		session, stop := context.WithTimeout(context.Background(), 10*time.Second)
		DeferCleanup(stop)
		ctx, cancel := context.WithCancel(session)

		cmd := exec.CommandContext(session, "/bin/bash", "-c", promptBrew, "brew", "install")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 2}
		cmd.Stderr = tty
		hold, err := cmd.StdinPipe()
		Expect(err).NotTo(HaveOccurred())
		out, err := cmd.StdoutPipe()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			// Release the PTY before waiting. On macOS the session leader
			// can block draining unread terminal output as it exits.
			_ = master.Close()
			_ = tty.Close()
			_ = hold.Close()
			_ = cmd.Wait()
		})

		var progress bytes.Buffer
		useInstallTerminal(tty)
		tuiErrWriter = &progress
		var received string
		var atPrompt *term.State
		runProviderRequest = func(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			streams, finish, ok := installers.PluginStreamsForTesting(ctx)
			if ok {
				if finish != nil {
					defer finish()
				}
				fmt.Fprintln(streams.Stdout, "Downloaded cask")
			}
			atPrompt, _ = term.GetState(int(tty.Fd()))
			if startErr := cmd.Start(); startErr != nil {
				return sdk.Response{}, startErr
			}
			var readErr error
			received, readErr = bufio.NewReader(out).ReadString('\n')
			if received == "interrupted\n" {
				return sdk.Response{}, context.Canceled
			}
			return sdk.Response{Results: []sdk.Result{{Item: "Docker", Status: sdk.StatusInstalled}}}, readErr
		}
		typed := make(chan error, 1)
		go func() {
			var prompt [1]byte
			if _, err := io.ReadFull(master, prompt[:]); err != nil {
				typed <- err
				return
			}
			input := "tester12345\r"
			if interrupt {
				input = "\x03"
			}
			for _, key := range input {
				time.Sleep(40 * time.Millisecond)
				if _, err := fmt.Fprintf(master, "%c", key); err != nil {
					typed <- err
					return
				}
			}
			typed <- nil
		}()

		app := providerApp("Docker", "brew", "docker-desktop")
		app.Install[0].Config["cask"] = true
		apps := []types.CrossPlatformApp{app}
		if batch {
			apps = append(apps, providerApp("jq", "brew", "jq"))
		}
		model := NewModel(apps)
		p := tea.NewProgram(model, tea.WithContext(ctx), tea.WithInput(tty), tea.WithOutput(io.Discard), tea.WithoutSignalHandler())
		si := &StreamingInstaller{program: p, ctx: ctx, repo: &MockRepository{}, config: DefaultInstallerConfig()}
		err = runInstallationProgram(ctx, cancel, model, p, func() error {
			p.Send(AppStartedMsg{AppName: app.Name})
			ctx := si.withPluginLogs(ctx, app.Name)
			if batch {
				return si.installProviderBatch(ctx, apps, apps, "brew", false)
			}
			return si.executeInstallCommand(ctx, app, &app.Install[0])
		})
		Eventually(typed).Should(Receive(BeNil()))

		if interrupt {
			Expect(err).To(MatchError(context.Canceled))
			Expect(received).To(Equal("interrupted\n"))
		} else {
			Expect(received).To(Equal("received <tester12345>\n"))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(progress.String()).To(ContainSubstring("Downloaded cask"))
		Expect(atPrompt).To(Equal(before))
		Expect(state()).To(Equal(before))
	},
		Entry("single cask", false, false),
		Entry("batch", true, false),
		Entry("Ctrl+C", false, true),
	)
})
