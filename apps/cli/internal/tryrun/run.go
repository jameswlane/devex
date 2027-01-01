package tryrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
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

type logBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (b *logBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	const limit = 2 << 20
	b.data.Write(data[:min(len(data), limit-b.data.Len())])
	return len(data), nil
}

func (b *logBuffer) clean(redact func(string) string) []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out bytes.Buffer
	n := 0
	for line := range strings.Lines(b.data.String()) {
		if n >= 4000 {
			break
		}
		out.WriteString(clean(line, redact))
		out.WriteByte('\n')
		n++
	}
	return out.Bytes()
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
	if _, err = r.Engine.RemoveLeftovers(ctx); err != nil {
		return 1, err
	}
	box, err := r.Engine.Start(ctx, trybox.Options{Image: r.Choice.Image, Files: p.Files, Env: p.Env, Keep: r.Keep, Log: &log, Progress: io.Discard})
	if err != nil {
		return 1, err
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
		return 1, errors.Join(fmt.Errorf("the copy of DevEx couldn't start on %s (exit %d)", r.Choice.Image.Name, status), err)
	}
	status, err = box.Run(ctx, []string{Program, "try", "run-plan", Input, p.Spec.RunID}, &log, &log)
	if status != 0 && err == nil {
		err = fmt.Errorf("DevEx in the container exited with code %d", status)
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	results, readErr := box.Read(readCtx, Output, MaxResults)
	data = append([]byte{}, results...)
	return 0, errors.Join(err, ctx.Err(), readErr)
}
