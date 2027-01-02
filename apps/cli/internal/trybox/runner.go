package trybox

import (
	"context"
	"errors"
	"io"
	"os/exec"
)

// commandSpec describes one container engine invocation.
type commandSpec struct {
	Name   string
	Args   []string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// runningProcess is a started long-lived engine process (the container's
// main `run -i` child).
type runningProcess interface {
	Stdin() io.WriteCloser
	Stdout() io.ReadCloser
	Stderr() io.ReadCloser
	Wait() error
	Terminate() error
	// Kill ends the process at once and closes its output, so Wait returns.
	Kill() error
}

// commandRunner is the injectable boundary around os/exec so unit specs need
// no real container engine.
type commandRunner interface {
	LookPath(file string) (string, error)
	Run(ctx context.Context, spec commandSpec) (int, error)
	Start(spec commandSpec) (runningProcess, error)
}

type execRunner struct{}

func (execRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

func (execRunner) Run(ctx context.Context, spec commandSpec) (int, error) {
	cmd := newCommand(ctx, spec)
	configureProcessGroup(cmd, true)
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	cmd.Stdin = spec.Stdin
	cmd.Stdout = spec.Stdout
	cmd.Stderr = spec.Stderr
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), err
	}
	return -1, err
}

// newCommand runs the engine that FindEngine found, wherever it is installed.
func newCommand(ctx context.Context, spec commandSpec) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/usr/bin/docker", spec.Args...)
	cmd.Path, cmd.Err = exec.LookPath(spec.Name)
	cmd.Args[0] = spec.Name
	return cmd
}

func (execRunner) Start(spec commandSpec) (runningProcess, error) {
	// Cleanup ends it after a cancel. Killing it earlier would lose the container.
	cmd := newCommand(context.Background(), spec)
	configureProcessGroup(cmd, false)
	if spec.Env != nil {
		cmd.Env = spec.Env
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, err
	}
	return &execProcess{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}, nil
}

type execProcess struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout io.ReadCloser
	stderr io.ReadCloser
}

func (p *execProcess) Stdin() io.WriteCloser { return p.stdin }
func (p *execProcess) Stdout() io.ReadCloser { return p.stdout }
func (p *execProcess) Stderr() io.ReadCloser { return p.stderr }
func (p *execProcess) Wait() error           { return p.cmd.Wait() }
func (p *execProcess) Terminate() error      { return terminateProcessGroup(p.cmd) }
func (p *execProcess) Kill() error {
	err := killProcessGroup(p.cmd)
	_ = p.stdout.Close()
	_ = p.stderr.Close()
	return err
}
