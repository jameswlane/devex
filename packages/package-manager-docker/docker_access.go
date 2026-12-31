package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const dockerGroupReloginHint = "this session isn't in the docker group yet, so log out and back in, then run the same command again"

// dockerSocketPermissionDenied matches the docker CLI error for a user who
// can't open the daemon socket or Windows named pipe, such as a user added to
// the docker group in this login session.
func dockerSocketPermissionDenied(output string) bool {
	lower := strings.ToLower(output)
	// Older clients say "the Docker daemon socket", newer ones "the docker API".
	if strings.Contains(lower, "permission denied while trying to connect to the docker") {
		return true
	}
	normalized := strings.ReplaceAll(lower, "\\", "/")
	return strings.Contains(normalized, "access is denied") &&
		strings.Contains(normalized, "//./pipe/docker")
}

// dockerEndpointFormat prints the endpoint docker uses in this session: from
// DOCKER_HOST, DOCKER_CONTEXT or the context chosen with `docker context use`.
const dockerEndpointFormat = "{{.Endpoints.docker.Host}}"

func (d *DockerInstaller) effectiveGOOS() string {
	if d.goos != "" {
		return d.goos
	}
	return runtime.GOOS
}

func (d *DockerInstaller) sudoSupported() bool {
	return d.effectiveGOOS() != "windows"
}

func dockerPermissionOutput(stderr, stdout string) string {
	if msg := strings.TrimSpace(stderr); msg != "" {
		return msg
	}
	return strings.TrimSpace(stdout)
}

// selectedDockerSocket returns the unix socket this session's docker commands
// go to. sudo drops DOCKER_HOST and DOCKER_CONTEXT, and root has its own
// current context, so an elevated command has to name the socket itself. ok is
// false for any other endpoint, such as ssh://, which local root can't open.
func selectedDockerSocket(ctx context.Context) (host string, ok bool) {
	if runtime.GOOS == "windows" {
		return "", false
	}
	stdout, _, err := execCaptured(ctx, false, "docker", "context", "inspect", "--format", dockerEndpointFormat)
	host = strings.TrimSpace(stdout)
	return host, err == nil && strings.HasPrefix(host, "unix://")
}

// dockerEndpointDeniedError is docker's own refusal from a daemon that sudo
// can't be used for without reaching a different one.
type dockerEndpointDeniedError struct {
	output string
}

func (e *dockerEndpointDeniedError) Error() string {
	return "docker can't access the daemon selected by DOCKER_HOST or the Docker context: " + e.output
}

// isSudoUnavailableOrDenied reports whether a failed sudo command could not
// elevate at all (missing binary, refused auth, or non-exit launch error), as
// opposed to the elevated target command itself exiting non-zero.
func isSudoUnavailableOrDenied(err error, output string) bool {
	if err == nil {
		return false
	}
	var authErr *sdk.AuthorizationError
	if errors.As(err, &authErr) || errors.Is(err, exec.ErrNotFound) {
		return true
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return true
	}
	for _, line := range strings.Split(strings.ToLower(output), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "sudo:") {
			return true
		}
	}
	return false
}

// execCaptured runs a command, optionally through sudo, capturing stdout and
// stderr separately without printing them to the terminal.
func execCaptured(ctx context.Context, useSudo bool, name string, args ...string) (stdout, stderr string, err error) {
	if useSudo && runtime.GOOS == "windows" {
		return "", "", errors.New("sudo is not supported on Windows")
	}
	if useSudo && !sdk.NewPrivilegeResolver().Elevated {
		sudo, lookErr := exec.LookPath("sudo")
		if lookErr != nil {
			return "", "", sdk.NewAuthorizationRequiredError("sudo is unavailable", lookErr)
		}
		if sdk.IsUnattended(ctx) {
			args = append([]string{"-n", "--", name}, args...)
		} else {
			args = append([]string{"--", name}, args...)
		}
		name = sudo
	}
	cmd := sdk.NewCommandContext(ctx, name, args...)
	if sdk.IsUnattended(ctx) {
		cmd.Stdin = nil
	} else if useSudo {
		cmd.Stdin = os.Stdin
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// dockerNeedsSudo reports whether docker commands must run through sudo.
// usermod -aG docker doesn't change the groups of a running session, so on
// the first install the user can't reach the daemon socket until they log in
// again. The plugin then uses the same elevation that ensure-installed used.
func (d *DockerInstaller) dockerNeedsSudo(ctx context.Context) bool {
	if !d.sudoSupported() {
		needs := false
		d.dockerSudo = &needs
		return false
	}
	if d.dockerSudo != nil {
		return *d.dockerSudo
	}
	if sdk.NewPrivilegeResolver().Elevated {
		needs := false
		d.dockerSudo = &needs
		return needs
	}
	// dockerStatus caches the answer when docker answered with or without sudo.
	// Otherwise (Docker isn't installed or its daemon isn't up yet) the next
	// command probes again.
	st, err := d.dockerStatus(ctx, true)
	return err == nil && st.State == dockerStateNoAccess
}

// withSelectedHost points an elevated docker or docker-compose command at the
// socket dockerStatus found, so root doesn't choose its own daemon.
func (d *DockerInstaller) withSelectedHost(args []string) []string {
	if d.dockerHost == "" {
		return args
	}
	return append([]string{"--host", d.dockerHost}, args...)
}

// captureDocker runs a docker command through the same sudo access path as
// runDocker and returns its raw output.
func (d *DockerInstaller) captureDocker(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	useSudo := d.dockerNeedsSudo(ctx)
	if useSudo {
		args = d.withSelectedHost(args)
	}
	return execCaptured(ctx, useSudo, "docker", args...)
}

// runDocker runs a docker command, elevated when this session can't reach the
// Docker socket.
func (d *DockerInstaller) runDocker(ctx context.Context, args ...string) error {
	return d.runDockerTool(ctx, "docker", args...)
}

// runDockerTool runs docker or docker-compose, elevated when this session
// can't reach the Docker socket. On failure it re-probes Docker's real state so
// the re-login hint is only attached to permission failures and a stopped
// daemon is reported clearly.
func (d *DockerInstaller) runDockerTool(ctx context.Context, name string, args ...string) error {
	useSudo := d.dockerNeedsSudo(ctx)
	if useSudo {
		args = d.withSelectedHost(args)
	}
	err := sdk.ExecCommandWithContext(ctx, useSudo, name, args...)
	if err != nil {
		return d.classifyDockerError(ctx, err)
	}
	return nil
}

// runDockerOutput runs a docker command through the same sudo access path and
// returns stdout, classifying failures via Docker's real state.
func (d *DockerInstaller) runDockerOutput(ctx context.Context, args ...string) (string, error) {
	stdout, _, err := d.captureDocker(ctx, args...)
	if err != nil {
		return "", d.classifyDockerError(ctx, err)
	}
	return stdout, nil
}

// classifyDockerError inspects Docker's real state after a command fails so
// callers get a stopped-daemon message when the daemon isn't answering, the
// re-login hint only when socket access or sudo failed, and the plain error
// when the daemon itself is healthy (e.g. port conflicts or bad arguments).
func (d *DockerInstaller) classifyDockerError(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	st, statusErr := d.dockerStatus(ctx, true)
	if statusErr != nil {
		var denied *dockerEndpointDeniedError
		if errors.As(statusErr, &denied) {
			return fmt.Errorf("%w: %w", err, denied)
		}
		return err
	}
	switch st.State {
	case dockerStateReady:
		return err
	case dockerStateNoAccess:
		if st.sudoErr != nil {
			return fmt.Errorf("%w; %s", err, dockerGroupReloginHint)
		}
		return err
	case dockerStateStopped:
		return fmt.Errorf("%w: docker daemon is not running; %s", err, d.startDaemonHint())
	case dockerStatePartlyInstalled:
		if st.BrokenPackage != "" {
			return fmt.Errorf("%w: %s is installed only partway (dpkg reports %s); run `sudo dpkg --configure -a`, then run this again", err, st.BrokenPackage, st.BrokenState)
		}
		if st.HasCLI {
			return fmt.Errorf("%w: docker daemon is not running; %s", err, d.startDaemonHint())
		}
		return fmt.Errorf("%w: %s", err, st.Detail)
	case dockerStateAbsent:
		return fmt.Errorf("docker is not installed on this system: %w", err)
	default:
		return err
	}
}
