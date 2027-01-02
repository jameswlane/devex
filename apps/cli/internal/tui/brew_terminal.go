package tui

import (
	"context"
	"errors"
	"fmt"
	"io"

	tea "charm.land/bubbletea/v2"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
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

// Homebrew runs as the user, but a cask can invoke sudo at any point, even
// after a download outlasts cached credentials. sudo opens /dev/tty itself.
func (si *StreamingInstaller) withInstallTerminal(ctx context.Context, provider string, install func(context.Context) error) (result error) {
	if provider != "brew" || si.program == nil {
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
		defer func() {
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
