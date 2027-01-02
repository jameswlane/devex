package tryrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/trybox"
)

type Box interface {
	Run(context.Context, []string, io.Writer, io.Writer) (int, error)
	Read(context.Context, string, int64) ([]byte, error)
	Close() error
	KeptHelp() string
}

type Engine interface {
	Name() string
	RemoveLeftovers(context.Context) (int, error)
	Start(context.Context, trybox.Options) (Box, error)
	RemoveImageCommand(trybox.Image) string
}

const logLimit = 8 << 20

type logBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
	cut  bool
}

func (b *logBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := data[:min(len(data), logLimit-b.data.Len())]
	b.data.Write(kept)
	b.cut = b.cut || len(kept) < len(data)
	return len(data), nil
}

func (b *logBuffer) clean(redact func(string) string) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out bytes.Buffer
	for line := range strings.Lines(b.data.String()) {
		out.WriteString(clean(line, redact))
		out.WriteByte('\n')
	}
	if b.cut {
		out.WriteString("The rest of the output was too long to keep.\n")
	}
	return out.Bytes()
}

// progressMark starts the lines of DevEx itself in the output of the container.
// The package managers write to the same output, which is only for the log.
const progressMark = "devex-try> "

// Announce marks every line written to it as a line of DevEx.
func Announce(out io.Writer) io.Writer {
	return &progress{out: out, prefix: progressMark}
}

// progress shows lines as they come in. Those of the container are as little
// trusted as the results, so control characters and known secrets are removed.
type progress struct {
	out    io.Writer
	redact func(string) string
	// prefix is written before each line, marked shows only the marked lines.
	prefix string
	marked bool
	rest   []byte
}

func (p *progress) Write(data []byte) (int, error) {
	p.rest = append(p.rest, data...)
	for {
		line, rest, ok := bytes.Cut(p.rest, []byte{'\n'})
		if !ok {
			break
		}
		p.rest = rest
		text, ours := strings.CutPrefix(string(line), progressMark)
		if p.marked && !ours {
			continue
		}
		if text = clean(text, p.redact); text != "" {
			fmt.Fprintln(p.out, p.prefix+text)
		}
	}
	// A line without an end is not worth keeping in memory.
	if len(p.rest) > 64<<10 {
		p.rest = nil
	}
	return len(data), nil
}

// stopped replaces the errors that a cancel or the time limit causes along the
// way by its reason, and keeps the others, such as a failed removal.
func stopped(ctx context.Context, err error) error {
	if ctx.Err() == nil {
		return err
	}
	reason := context.Cause(ctx)
	if errors.Is(reason, context.Canceled) {
		reason = errors.New("the trial was canceled")
	}
	return errors.Join(reason, without(err, ctx.Err()))
}

func without(err, unwanted error) error {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		kept := slices.Clone(joined.Unwrap())
		for i, e := range kept {
			kept[i] = without(e, unwanted)
		}
		return errors.Join(kept...)
	}
	if errors.Is(err, unwanted) {
		return nil
	}
	return err
}

type Run struct {
	Engine              Engine
	Choice              trybox.Choice
	Dir, InstallCommand string
	Keep                bool
	Out                 io.Writer
}

func (p Plan) Execute(ctx context.Context, r Run) (code int, err error) {
	var log logBuffer
	var data []byte
	defer func() {
		if err != nil {
			fmt.Fprintln(&log, err)
		}
		groups := p.Merge(data)
		if saveErr := Save(r.Dir, groups, log.clean(p.Redact)); saveErr != nil {
			err = errors.Join(err, saveErr)
		} else if data == nil {
			fmt.Fprintln(r.Out, "Log:", filepath.Join(r.Dir, "output.log"))
		} else {
			p.Print(r.Out, r.Choice, groups, r.InstallCommand, r.Engine.RemoveImageCommand(r.Choice.Image), filepath.Join(r.Dir, "output.log"))
		}
		code = ExitCode(groups)
		if err != nil {
			code = 1
			err = errors.New(clean(err.Error(), p.Redact))
		}
	}()
	// An earlier container that can't be removed doesn't affect this one.
	if _, leftoverErr := r.Engine.RemoveLeftovers(ctx); leftoverErr != nil && ctx.Err() == nil {
		fmt.Fprintln(r.Out, "Warning:", clean(leftoverErr.Error(), p.Redact))
	}
	box, err := r.Engine.Start(ctx, trybox.Options{Image: r.Choice.Image, Files: p.Files, Env: p.Env, Keep: r.Keep, Log: &log, Progress: &progress{out: r.Out, redact: p.Redact}})
	if err != nil {
		return 1, stopped(ctx, err)
	}
	defer func() {
		if closeErr := box.Close(); closeErr != nil {
			// Keep the removal command visible even when the run error is long.
			err = errors.Join(closeErr, err)
		}
		if r.Keep {
			n := 0
			for line := range strings.Lines(box.KeptHelp()) {
				if n >= 12 {
					break
				}
				n++
				fmt.Fprintln(r.Out, clean(line, p.Redact))
			}
		}
	}()
	status, err := box.Run(ctx, []string{Program, "--version"}, &log, &log)
	if err != nil || status != 0 {
		if ctx.Err() != nil {
			return 1, stopped(ctx, err)
		}
		return 1, errors.Join(fmt.Errorf("the copy of DevEx couldn't start on %s (exit %d)", r.Choice.Image.Name, status), err)
	}
	status, err = box.Run(ctx, []string{Program, "try", "run-plan", Input, p.Spec.RunID}, io.MultiWriter(&log, &progress{out: r.Out, redact: p.Redact, marked: true}), &log)
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	results, readErr := box.Read(readCtx, Output, MaxResults)
	if readErr == nil {
		data = append([]byte{}, results...)
	}
	if ctx.Err() != nil {
		return 1, stopped(ctx, errors.Join(err, readErr))
	}
	// The container reports a failed step with this code as well.
	explained := false
	for _, r := range p.decode(data) {
		explained = explained || r.Status == Failed
	}
	if status != 0 && err == nil && !explained {
		err = fmt.Errorf("DevEx in the container exited with code %d", status)
	}
	return 0, errors.Join(err, readErr)
}
