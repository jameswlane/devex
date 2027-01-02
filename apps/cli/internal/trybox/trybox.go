// Package trybox runs DevEx in a throwaway Linux container that can reach
// nothing of this computer: no mounts, no environment variables, no keys, no
// tokens and no container engine socket. Files are copied in, results are read
// out, and the container is removed when DevEx ends, however it ends.
package trybox

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

// Paths inside the container.
const (
	// User is the normal user the configuration is installed for. It can use
	// sudo without a password.
	User = "devex"
	Home = "/home/devex"
	// Dir holds DevEx and its input. It belongs to root and User can't write to it.
	Dir = "/opt/devex-try"
	// OutDir is where User writes results.
	OutDir = Dir + "/out"
)

// Image is a container image that stands for a Linux release.
type Image struct {
	// Ref is the full image name, such as docker.io/library/ubuntu:24.04.
	Ref string
	// Name is how DevEx names the system, such as "Ubuntu 24.04".
	Name string
	// Distribution and Version are as platform.DetectPlatform reports them.
	Distribution string
	Version      string
	// Architectures are the GOARCH values the image exists for.
	Architectures []string
	// Packages are installed before DevEx starts, with the distribution's own
	// package manager.
	Packages []string
}

// Choice is the image that stands for a computer.
type Choice struct {
	Image Image
	// System names the computer's own system, such as "Linux Mint 22".
	System string
	// StandIn is set when Image is a related system and not the same one.
	StandIn bool
}

// ImageFor returns the image for a Linux computer, or an error that lists the
// supported systems. It never guesses the closest release.
func ImageFor(computer platform.DetectionResult) (Choice, error) {
	return imageFor(computer)
}

// File is a file to copy into the container.
type File struct {
	// Path is the absolute path in the container.
	Path string
	// Source is a file on this computer. Data is used when it is empty.
	Source string
	Data   []byte
	Mode   fs.FileMode
	// Owned gives the file, and the folders made for it, to User and not to root.
	Owned bool
}

// Options describe one container.
type Options struct {
	Image Image
	Files []File
	// Env is the whole environment of the commands that Run starts, next to
	// PATH, HOME, USER and LANG.
	Env map[string]string
	// Keep leaves the container behind after Close.
	Keep bool
	// Progress gets short lines for the user, Log gets all output.
	Progress io.Writer
	Log      io.Writer
}

// Engine is Docker or Podman on this computer.
type Engine struct {
	kind     engineKind
	binary   string
	cliName  string
	endpoint string
	deps     engineDeps
}

// FindEngine returns a usable local Docker or Podman. It never installs or
// starts one, never uses sudo, and refuses an engine on another machine.
func FindEngine(ctx context.Context) (*Engine, error) {
	return findEngine(ctx, defaultDeps())
}

// Name is "Docker" or "Podman".
func (e *Engine) Name() string {
	if e == nil {
		return ""
	}
	return string(e.kind)
}

// RemoveLeftovers removes this user's containers of runs that are no longer
// active, and returns how many.
func (e *Engine) RemoveLeftovers(ctx context.Context) (int, error) {
	return e.removeLeftovers(ctx)
}

// RemoveImageCommand is the command that removes a downloaded image.
func (e *Engine) RemoveImageCommand(image Image) string {
	cli := e.cliName
	if cli == "" {
		cli = strings.ToLower(string(e.kind))
	}
	return cli + " rmi " + image.Ref
}

// Start downloads the image if needed, starts the container, checks that it is
// isolated, prepares User and the packages, and copies the files in. On an
// error nothing is left behind.
func (e *Engine) Start(ctx context.Context, opts Options) (*Box, error) {
	return e.startBox(ctx, opts)
}

// Box is a running container.
type Box struct {
	engine       *Engine
	name         string
	runID        string
	keep         bool
	cfg          *engineConfig
	releaseLock  func()
	closeBaseCtx context.Context

	mainProc runningProcess
	stdin    io.WriteCloser
	waitDone chan struct{}

	mu     sync.Mutex
	closed bool
}

// Run runs a command as User and returns its exit code. The error is for a
// command that could not be run or was cancelled.
func (b *Box) Run(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	return b.runCommand(ctx, args, stdout, stderr)
}

// Read returns a file of the container, up to limit bytes.
func (b *Box) Read(ctx context.Context, path string, limit int64) ([]byte, error) {
	return b.readFile(ctx, path, limit)
}

// Close removes the container and its volumes. It has its own time limit, so it
// works after ctx of the other calls was cancelled. Its error names the command
// that removes the container. With Options.Keep it leaves the container.
func (b *Box) Close() error {
	return b.closeInternal(b.closeBaseCtx, true)
}

// KeptHelp says how to open and remove a container that was kept.
func (b *Box) KeptHelp() string {
	return b.keptHelp()
}
