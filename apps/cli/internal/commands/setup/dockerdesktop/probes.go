// Package dockerdesktop checks Docker Desktop without changing host settings.
package dockerdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

type probes struct {
	os, arch string
	run      func(context.Context, string, ...string) ([]byte, error)
	cli      func() bool
	desktop  func() bool
	settings func() ([]byte, error)
}

func host() probes {
	return probes{
		os:       types.CatalogOS(),
		arch:     types.CatalogArch(),
		run:      runProbe,
		cli:      func() bool { _, err := exec.LookPath("docker"); return err == nil },
		desktop:  Installed,
		settings: readSettings,
	}
}

// probeLimit gives PowerShell longer: on a busy computer its first query takes
// over ten seconds, and a check that gives up blocks nothing.
func probeLimit(name string) time.Duration {
	if name == "powershell.exe" {
		return 30 * time.Second
	}
	return 10 * time.Second
}

func runProbe(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, probeLimit(name))
	defer cancel()
	out, err := answer(probeCommand(ctx, name, args...))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, err
}

// probeCommand starts only the programs the checks need. PATH decides where
// they are, because Windows and Docker can be installed elsewhere.
func probeCommand(ctx context.Context, name string, args ...string) *exec.Cmd {
	var cmd *exec.Cmd
	switch name {
	case "docker":
		cmd = exec.CommandContext(ctx, "/usr/local/bin/docker", args...)
	case "pgrep":
		cmd = exec.CommandContext(ctx, "/usr/bin/pgrep", args...)
	case "sw_vers":
		cmd = exec.CommandContext(ctx, "/usr/bin/sw_vers", args...)
	case "powershell.exe":
		cmd = exec.CommandContext(ctx, "C:/Windows/System32/WindowsPowerShell/v1.0/powershell.exe", args...)
	case "wsl.exe":
		cmd = exec.CommandContext(ctx, "C:/Windows/System32/wsl.exe", args...)
	default:
		return &exec.Cmd{Err: fmt.Errorf("%q is not a Docker Desktop check", name)}
	}
	cmd.Path, cmd.Err = exec.LookPath(name)
	return cmd
}

func answer(cmd *exec.Cmd) ([]byte, error) {
	cmd.WaitDelay = time.Second
	// A warning on stderr must not spoil a successful answer.
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		out = append(out, exit.Stderr...)
	}
	return out, err
}

// Installed also finds a new installation before this terminal's PATH changes.
func Installed() bool { return installed() }

var installed = findDesktop

// SetInstalledForTesting replaces the search for Docker Desktop and returns a
// restore function.
func SetInstalledForTesting(found bool) func() {
	previous := installed
	installed = func() bool { return found }
	return func() { installed = previous }
}

func findDesktop() bool {
	home, _ := utils.GetHomeDir()
	switch types.CatalogOS() {
	case "windows":
		return binary(os.Getenv("ProgramFiles"), "Docker/Docker/resources/bin/docker.exe") ||
			binary(os.Getenv("LOCALAPPDATA"), "Programs/DockerDesktop/resources/bin/docker.exe")
	case "darwin":
		const app = "Applications/Docker.app/Contents/Resources/bin/docker"
		return binary("/", app) || binary(home, app)
	}
	return false
}

// Data returns the folder with Docker Desktop's images, containers and volumes
// that its Windows uninstaller deletes, or "" when there is none. Each backend
// has its own, and a user can move it. A place that can't be read counts as
// data. On a Mac the data stays when the application is removed.
func Data() string {
	if types.CatalogOS() != "windows" {
		return ""
	}
	var folders []string
	unknown := ""
	for _, folder := range []struct{ variable, path string }{
		{"LOCALAPPDATA", "Docker/vm-data"},
		{"LOCALAPPDATA", "Docker/wsl"},
		{"ProgramData", "DockerDesktop/vm-data"},
	} {
		if root := os.Getenv(folder.variable); root != "" {
			folders = append(folders, filepath.Join(root, filepath.FromSlash(folder.path)))
		} else {
			unknown = folder.variable + " isn't set"
		}
	}
	if os.Getenv("APPDATA") == "" {
		unknown = "APPDATA isn't set"
	}
	var moved struct{ CustomWslDistroDir, DataFolder string }
	data, err := readSettings()
	if err == nil {
		err = json.Unmarshal(data, &moved)
	}
	for _, folder := range append(folders, moved.CustomWslDistroDir, moved.DataFolder) {
		if folder == "" {
			continue
		}
		info, err := fs.Stat(os.DirFS(filepath.Dir(folder)), filepath.Base(folder))
		if err == nil && info.IsDir() || err != nil && !errors.Is(err, fs.ErrNotExist) {
			return folder
		}
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		unknown = "it can't read Docker Desktop's settings"
	}
	if unknown != "" {
		return "a folder that DevEx can't look up, because " + unknown
	}
	return ""
}

func binary(root, path string) bool {
	if root == "" {
		return false
	}
	info, err := fs.Stat(os.DirFS(root), path)
	return err == nil && info.Mode().IsRegular()
}

func readSettings() ([]byte, error) {
	var dir string
	if types.CatalogOS() == "windows" {
		if os.Getenv("APPDATA") == "" {
			return nil, fs.ErrNotExist
		}
		dir = filepath.Join(os.Getenv("APPDATA"), "Docker")
	} else {
		home, err := utils.GetHomeDir()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(home, "Library", "Group Containers", "group.com.docker")
	}
	data, err := fs.ReadFile(os.DirFS(dir), "settings-store.json")
	if errors.Is(err, fs.ErrNotExist) {
		// Its name before Docker Desktop 4.35.
		data, err = fs.ReadFile(os.DirFS(dir), "settings.json")
	}
	return data, err
}

type Status string

const (
	Ready        Status = "Docker is ready."
	Starting     Status = "Docker Desktop is open, but its engine does not answer yet. Accept its terms if asked, then wait for the engine to start."
	FirstStart   Status = "Open Docker Desktop and accept its terms if asked."
	NeedsStart   Status = "Start Docker Desktop."
	NeedsRestart Status = "Restart Windows, then open Docker Desktop."
	NewTerminal  Status = "Open a new terminal so it can find docker, then open Docker Desktop and accept its terms if asked."
	NoEngine     Status = "Start the tool that runs your Docker engine."
	NotInstalled Status = "Install Docker Desktop with 'devex install docker'."
	Denied       Status = "Access to the Docker engine was denied. Check your Docker permissions and context."
)

// IsActionable reports whether issue is a Docker Desktop next-step message
// that asks the user to act.
func IsActionable(issue string) bool {
	switch Status(issue) {
	case Starting, FirstStart, NeedsStart, NeedsRestart, NewTerminal, NoEngine, NotInstalled, Denied:
		return true
	default:
		return false
	}
}

func State(ctx context.Context) Status { return host().state(ctx) }

func (p probes) state(ctx context.Context) Status {
	cli := p.cli()
	if cli {
		out, err := p.run(ctx, "docker", "info")
		if err == nil {
			return Ready
		}
		msg := strings.ToLower(string(out))
		if errors.Is(err, fs.ErrPermission) || strings.Contains(msg, "permission denied") || strings.Contains(msg, "access is denied") {
			return Denied
		}
	}
	if !p.desktop() {
		if cli {
			return NoEngine
		}
		return NotInstalled
	}
	return p.desktopState(ctx, cli)
}

func (p probes) desktopState(ctx context.Context, cli bool) Status {
	win := NeedsStart
	if p.os == "windows" {
		win = p.windowsState(ctx)
		if win == NeedsRestart {
			return win
		}
	}
	if !cli {
		return NewTerminal
	}
	if p.os == "darwin" {
		// Without an open window only the backend runs. macOS cuts process names
		// at 16 characters.
		if _, err := p.run(ctx, "pgrep", "-x", `Docker Desktop|Docker|com\.docker\.backe.*`); err == nil {
			return Starting
		}
	} else if win == Starting {
		return Starting
	}
	// The undocumented version is only a hint. Never write to Desktop's settings.
	var settings struct{ LicenseTermsVersion int }
	data, err := p.settings()
	if err == nil && json.Unmarshal(data, &settings) == nil && settings.LicenseTermsVersion > 0 {
		return NeedsStart
	}
	return FirstStart
}

const rebootPath = `HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending`

func (p probes) windowsState(ctx context.Context) Status {
	out, _ := p.run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command",
		`if (Get-Process -Name 'Docker Desktop','com.docker.backend' -ErrorAction SilentlyContinue) {'running'} elseif (Test-Path '`+rebootPath+`') {'restart'}`)
	switch strings.TrimSpace(string(out)) {
	case "restart":
		return NeedsRestart
	case "running":
		return Starting
	}
	return NeedsStart
}

// Wait only polls an already starting engine. Opening Desktop is up to the user.
func Wait(ctx context.Context, state Status) Status {
	return wait(ctx, state, State, 2*time.Second)
}

func wait(ctx context.Context, state Status, probe func(context.Context) Status, interval time.Duration) Status {
	if state != Starting {
		return state
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for state == Starting {
		select {
		case <-ctx.Done():
			return state
		case <-ticker.C:
			next := probe(ctx)
			if ctx.Err() != nil {
				return state
			}
			state = next
		}
	}
	return state
}
