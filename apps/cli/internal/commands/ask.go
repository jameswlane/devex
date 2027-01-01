package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/interaction"
)

// readLine reads one line from in and trims it. It returns early when ctx is
// cancelled; the abandoned read then ends with the process. It never reads past
// the line, so a later question or full-screen program gets the rest. Input that
// ends without an answer returns io.EOF.
func readLine(ctx context.Context, in io.Reader) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	type result struct {
		line string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		var line []byte
		next := make([]byte, 1)
		for {
			n, err := in.Read(next)
			if n > 0 {
				if next[0] == '\n' {
					done <- result{line: string(line)}
					return
				}
				line = append(line, next[0])
			}
			if err != nil {
				if errors.Is(err, io.EOF) && len(line) > 0 {
					err = nil
				}
				done <- result{line: string(line), err: err}
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case answer := <-done:
		return strings.TrimSpace(answer.line), answer.err
	}
}

// askToConfirm asks a yes/no question and reports whether the answer was yes.
// Non-interactive mode never reads stdin: it fails and names flag, which skips
// the question. Input that ends without an answer means no.
func askToConfirm(ctx context.Context, question, flag string) (bool, error) {
	if !interaction.IsInteractiveMode() {
		return false, fmt.Errorf("confirmation required; pass %s to continue without being asked", flag)
	}
	return Confirm(ctx, os.Stdin, os.Stdout, question)
}

// Confirm asks a yes/no question and reports whether the answer was yes. The
// caller decides whether it may ask. Input that ends without an answer means no.
func Confirm(ctx context.Context, in io.Reader, out io.Writer, question string) (bool, error) {
	_, _ = fmt.Fprint(out, question)
	answer, err := readLine(ctx, in)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	return strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"), nil
}
