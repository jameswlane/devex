package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const dockerGroupReloginHint = "this session isn't in the docker group yet, so log out and back in, then run the same command again"

// dockerSocketPermissionDenied matches the docker CLI error for a user who
// can't open the daemon socket, such as a user added to the docker group in
// this login session.
func dockerSocketPermissionDenied(output string) bool {
	// Older clients say "the Docker daemon socket", newer ones "the docker API".
	return strings.Contains(strings.ToLower(output), "permission denied while trying to connect to the docker")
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
	if d.dockerSudo != nil {
		return *d.dockerSudo
	}
	if sdk.NewPrivilegeResolver().Elevated {
		needs := false
		d.dockerSudo = &needs
		return needs
	}
	output, err := sdk.NewCommandContext(ctx, "docker", "info").CombinedOutput()
	needs := err != nil && dockerSocketPermissionDenied(string(output))
	if err != nil && !needs {
		// Docker isn't installed or its daemon isn't up yet; probe again on
		// the next command instead of caching the answer.
		return false
	}
	if needs {
		d.logger.Warning("This session can't reach the Docker socket yet, so DevEx runs docker with sudo. Log out and back in to use docker without sudo.")
	}
	d.dockerSudo = &needs
	return needs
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
	err := sdk.ExecCommandWithContext(ctx, useSudo, name, args...)
	if err != nil {
		return d.classifyDockerError(ctx, err)
	}
	return nil
}

// runDockerOutput runs a docker command through the same sudo access path and
// returns stdout, classifying failures via Docker's real state.
func (d *DockerInstaller) runDockerOutput(ctx context.Context, args ...string) (string, error) {
	useSudo := d.dockerNeedsSudo(ctx)
	stdout, _, err := execCaptured(ctx, useSudo, "docker", args...)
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
