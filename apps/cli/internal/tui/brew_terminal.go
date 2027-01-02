package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var (
	brewTerminalOS                              = runtime.GOOS
	installTerminalIn interface{ Fd() uintptr } = os.Stdin
)

// brewTerminal holds Bubble Tea's event loop while the installer worker runs
// brew. Exec stops both the keyboard reader and redraws before calling Run.
type brewTerminal struct {
	ready  chan struct{}
	resume chan struct{}
}

func (t brewTerminal) Run() error {
	close(t.ready)
	<-t.resume
	return nil
}

func (brewTerminal) SetStdin(io.Reader)  {}
func (brewTerminal) SetStdout(io.Writer) {}
func (brewTerminal) SetStderr(io.Writer) {}

// handsOverTerminal reports whether installing from provider pauses the
// full-screen interface. Only macOS casks ask for a password; Linux installs
// run unattended.
func (si *StreamingInstaller) handsOverTerminal(provider string) bool {
	return provider == "brew" && si.program != nil && brewTerminalOS == "darwin"
}

// Homebrew runs as the user, but a cask can invoke sudo at any point, even
// after a download outlasts cached credentials. sudo opens /dev/tty itself.
func (si *StreamingInstaller) withInstallTerminal(ctx context.Context, provider string, install func(context.Context) error) (result error) {
	if !si.handsOverTerminal(provider) {
		return install(ctx)
	}

	terminal := brewTerminal{ready: make(chan struct{}), resume: make(chan struct{})}
	restored := make(chan error, 1)
	si.program.Send(tea.Exec(terminal, func(err error) tea.Msg {
		restored <- err
		return nil
	})())
	select {
	case <-ctx.Done(): // The program can quit before accepting the message.
		close(terminal.resume)
		return ctx.Err()
	case err := <-restored: // Release failed, so Run never started.
		return err
	case <-terminal.ready:
		// A prompt that is killed leaves echo off. Restore the terminal before
		// Bubble Tea saves its state again, or DevEx would exit with echo off.
		fd := int(installTerminalIn.Fd())
		saved, stateErr := term.GetState(fd)
		defer func() {
			if stateErr == nil {
				result = errors.Join(result, term.Restore(fd, saved))
			}
			close(terminal.resume)
			result = errors.Join(result, <-restored)
		}()
	}

	// The suspended event loop cannot receive log messages. Show progress
	// directly alongside sudo's prompt and leave plugin stdin closed.
	_, _ = fmt.Fprintln(tuiErrWriter, "Installing with Homebrew. If prompted, enter your password or press Ctrl+C to cancel.")
	ctx = installers.WithPluginStreams(ctx, func() (sdk.OperationIO, func()) {
		return sdk.OperationIO{Stdout: tuiErrWriter, Stderr: tuiErrWriter}, nil
	})
	return install(ctx)
}
