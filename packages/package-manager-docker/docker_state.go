package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type dockerState string

const (
	dockerStateAbsent          dockerState = "absent"
	dockerStatePartlyInstalled dockerState = "partly_installed"
	dockerStateStopped         dockerState = "stopped"
	dockerStateNoAccess        dockerState = "no_access"
	dockerStateReady           dockerState = "ready"
)

type dockerStatus struct {
	State         dockerState
	HasCLI        bool
	Daemon        string // dockerd path or ""
	Detail        string
	BrokenPackage string
	BrokenState   string
	sudoErr       error
}

const (
	defaultDockerPIDFile = "/run/docker.pid"
	defaultProcRoot      = "/proc"
)

// dockerStatus is the single source of truth for whether Docker is installed,
// running, and usable by this session. When elevate is false (describe and
// non-elevating probes), it confirms a socket permission error against the
// daemon's pid file instead of calling sudo. When elevate is true and sudo
// can't reach the daemon this session selected, it returns docker's own error.
func (d *DockerInstaller) dockerStatus(ctx context.Context, elevate bool) (dockerStatus, error) {
	if err := ctx.Err(); err != nil {
		return dockerStatus{}, err
	}

	hasCLI := d.isDockerAvailable()
	daemon := d.findCommandInSystemDirs("dockerd")
	var sudoErr error

	if hasCLI {
		stdout, stderr, err := execCaptured(ctx, false, "docker", "info")
		if err == nil {
			if elevate && d.dockerSudo == nil {
				needs := false
				d.dockerSudo = &needs
			}
			return dockerStatus{State: dockerStateReady, HasCLI: true, Daemon: daemon}, nil
		}
		if ctx.Err() != nil {
			return dockerStatus{}, ctx.Err()
		}

		// Permission denied on the socket does not prove dockerd is running:
		// Debian leaves /run/docker.sock behind after the daemon stops.
		if dockerSocketPermissionDenied(stdout + "\n" + stderr) {
			if !d.sudoSupported() || (!elevate && !d.hostRunsDaemon()) {
				msg := dockerPermissionOutput(stderr, stdout)
				if elevate {
					return dockerStatus{}, &dockerEndpointDeniedError{output: msg}
				}
				return dockerStatus{
					State:  dockerStateNoAccess,
					HasCLI: true,
					Daemon: daemon,
					Detail: msg,
				}, nil
			}
			if elevate && !sdk.NewPrivilegeResolver().Elevated {
				host, ok := selectedDockerSocket(ctx)
				if ctx.Err() != nil {
					return dockerStatus{}, ctx.Err()
				}
				if !ok {
					return dockerStatus{}, &dockerEndpointDeniedError{output: dockerPermissionOutput(stderr, stdout)}
				}
				d.dockerHost = host
				sOut, sErr, elevatedErr := execCaptured(ctx, true, "docker", d.withSelectedHost([]string{"info"})...)
				if elevatedErr == nil {
					if d.dockerSudo == nil {
						needs := true
						d.dockerSudo = &needs
						d.logger.Warning("This session can't reach the Docker socket yet, so DevEx runs docker with sudo. Log out and back in to use docker without sudo.")
					}
					return dockerStatus{
						State:  dockerStateNoAccess,
						HasCLI: true,
						Daemon: daemon,
						Detail: "current session cannot access the Docker socket without sudo",
					}, nil
				}
				if ctx.Err() != nil {
					return dockerStatus{}, ctx.Err()
				}
				combined := sOut + "\n" + sErr
				if isSudoUnavailableOrDenied(elevatedErr, combined) {
					sudoErr = elevatedErr
					if d.dockerdPIDAlive() {
						return dockerStatus{
							State:   dockerStateNoAccess,
							HasCLI:  true,
							Daemon:  daemon,
							Detail:  "current session cannot access the Docker socket without sudo",
							sudoErr: sudoErr,
						}, nil
					}
				} else if dockerSocketPermissionDenied(combined) {
					return dockerStatus{
						State:   dockerStateNoAccess,
						HasCLI:  true,
						Daemon:  daemon,
						Detail:  "current session cannot access the Docker socket without sudo",
						sudoErr: elevatedErr,
					}, nil
				}
			} else if d.dockerdPIDAlive() {
				return dockerStatus{
					State:  dockerStateNoAccess,
					HasCLI: true,
					Daemon: daemon,
					Detail: "current session cannot access the Docker socket without sudo",
				}, nil
			}
		}
	}

	// Missing or unreadable os-release (macOS, Windows) must not break status or is-installed.
	if family, err := d.dockerDistroFamily(); err == nil && family == "apt" && sdk.CommandExists("dpkg-query") {
		for _, pkg := range []string{"docker-ce", "docker.io"} {
			pkgState, queryErr := dpkgPackageStatus(ctx, pkg)
			if queryErr == nil && dpkgStatusBroken(pkgState) {
				return dockerStatus{
					State:         dockerStatePartlyInstalled,
					HasCLI:        hasCLI,
					Daemon:        daemon,
					Detail:        fmt.Sprintf("%s is %s", pkg, pkgState),
					BrokenPackage: pkg,
					BrokenState:   pkgState,
					sudoErr:       sudoErr,
				}, nil
			}
		}
	}

	switch {
	// Outside Linux the daemon runs in Docker Desktop's or another tool's VM, so
	// a host has no dockerd to find.
	case hasCLI && (daemon != "" || !d.hostRunsDaemon()):
		return dockerStatus{
			State:   dockerStateStopped,
			HasCLI:  true,
			Daemon:  daemon,
			Detail:  "docker daemon is not running",
			sudoErr: sudoErr,
		}, nil
	case hasCLI:
		return dockerStatus{
			State:   dockerStatePartlyInstalled,
			HasCLI:  true,
			Detail:  "docker CLI is installed, but dockerd is missing",
			sudoErr: sudoErr,
		}, nil
	case daemon != "":
		return dockerStatus{
			State:   dockerStatePartlyInstalled,
			Daemon:  daemon,
			Detail:  fmt.Sprintf("dockerd is installed at %s, but the docker CLI is missing", daemon),
			sudoErr: sudoErr,
		}, nil
	default:
		return dockerStatus{
			State:   dockerStateAbsent,
			Detail:  "docker is not installed",
			sudoErr: sudoErr,
		}, nil
	}
}

// dockerdPIDAlive checks whether dockerd's pid file names a live dockerd process.
func (d *DockerInstaller) dockerdPIDAlive() bool {
	pidFile := d.dockerPIDFile
	if pidFile == "" {
		pidFile = defaultDockerPIDFile
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return false
	}
	procRoot := d.procRoot
	if procRoot == "" {
		procRoot = defaultProcRoot
	}
	// The kernel may have given a crashed dockerd's pid to another process.
	comm, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "comm"))
	return err == nil && strings.TrimSpace(string(comm)) == "dockerd"
}

// checkDesktopEngine fails in one line when a host that does not run dockerd
// itself has no engine to talk to.
func (d *DockerInstaller) checkDesktopEngine(ctx context.Context, elevate bool) error {
	st, err := d.dockerStatus(ctx, elevate)
	if err != nil {
		return err
	}
	switch st.State {
	case dockerStateReady:
		return nil
	case dockerStateNoAccess:
		if elevate {
			return nil // the docker commands use sudo, or say how to get access
		}
		return &dockerEndpointDeniedError{output: st.Detail}
	case dockerStateStopped:
		return fmt.Errorf("docker daemon is not running; %s", d.startDaemonHint())
	default:
		return fmt.Errorf("install Docker Desktop with `devex install docker`")
	}
}

// hostRunsDaemon reports whether dockerd runs on this operating system itself.
func (d *DockerInstaller) hostRunsDaemon() bool {
	return d.effectiveGOOS() == "linux"
}

// startDaemonHint returns a host-appropriate instruction for starting dockerd.
func (d *DockerInstaller) startDaemonHint() string {
	if !d.hostRunsDaemon() {
		return "start Docker Desktop, or the tool that runs your Docker daemon"
	}
	if d.systemdRunning() {
		return "start it with `sudo systemctl enable --now docker.service`"
	}
	if sdk.CommandExists("service") {
		return "start it with `sudo service docker start`"
	}
	return "start dockerd with your service manager"
}
