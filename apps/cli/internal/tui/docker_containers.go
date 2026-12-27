package tui

import (
	"context"
	"fmt"
	"os/exec"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// dockerContainerName returns the --name of a `docker run` install command.
func dockerContainerName(command string) string {
	fields := strings.Fields(command)
	if len(fields) < 2 || fields[0] != "docker" || fields[1] != "run" {
		return ""
	}
	for i, field := range fields {
		if field == "--name" && i+1 < len(fields) {
			return fields[i+1]
		}
		if name, ok := strings.CutPrefix(field, "--name="); ok {
			return name
		}
	}
	return ""
}

// dockerNeedsSudo reports whether the current process hits a Docker socket
// permission error. Right after setup installs Docker and adds the user to the
// docker group, the running session has not picked up the new group yet, so
// containers are managed with sudo until the user logs in again. Other
// `docker info` failures (such as a stopped daemon) are not permission errors
// and must not select sudo or the group message.
func dockerNeedsSudo(ctx context.Context) bool {
	out, err := exec.CommandContext(ctx, "docker", "info").CombinedOutput() //nolint:gosec // fixed argv
	if err == nil {
		return false
	}
	combined := strings.ToLower(string(out) + "\n" + err.Error())
	return strings.Contains(combined, "permission denied while trying to connect to the docker")
}

// dockerDaemonStopped reports whether docker can't connect to the daemon even
// through sudo. Debian leaves the socket behind when the daemon stops, so a
// session outside the docker group sees a permission error on it.
func dockerDaemonStopped(ctx context.Context) bool {
	argv := dockerArgv(true, "info")
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // fixed argv
	combined := strings.ToLower(string(out))
	// Docker 29 reworded the message.
	return err != nil && (strings.Contains(combined, "cannot connect to the docker daemon") || strings.Contains(combined, "failed to connect to the docker api"))
}

func dockerArgv(sudo bool, args ...string) []string {
	argv := append([]string{"docker"}, args...)
	if sudo {
		argv = append([]string{"sudo", "-n"}, argv...)
	}
	return argv
}

// dockerContainerStatus reports the existing container's state ("running",
// "exited", "paused", ...) and whether a container with name exists.
func dockerContainerStatus(ctx context.Context, name string, sudo bool) (string, bool) {
	argv := dockerArgv(sudo, "container", "inspect", "--format", "{{.State.Status}}", name)
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // validated container name, no shell
	if err != nil {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(string(out))), true
}

// executeDockerInstall creates or starts a database container. A running
// container with the same name is left untouched; a stopped or paused one is
// started or unpaused in place and never removed or recreated.
func (si *StreamingInstaller) executeDockerInstall(ctx context.Context, app types.CrossPlatformApp, opt *types.InstallOption) error {
	si.sendLog("INFO", fmt.Sprintf("Starting Docker installation for %s", app.Name))
	command := strings.TrimSpace(opt.InstallCommand())
	if command == "" {
		if args, err := opt.ShellPackageArguments(); err == nil {
			command = "docker run " + args
		}
	}
	name := dockerContainerName(command)
	if name == "" {
		return si.executeCommandStream(ctx, command)
	}
	sudo := dockerNeedsSudo(ctx)
	if sudo && dockerDaemonStopped(ctx) {
		return fmt.Errorf("docker daemon is not running; start it (for example with `sudo systemctl enable --now docker.service`), then run this again to create container %s", name)
	}
	if status, exists := dockerContainerStatus(ctx, name, sudo); exists {
		if status == "running" {
			si.sendLog("INFO", fmt.Sprintf("Container %s is already running; leaving it unchanged", name))
			return nil
		}
		action := "start"
		if status == "paused" {
			action = "unpause"
		}
		if sudo {
			si.sendLog("INFO", fmt.Sprintf("This session cannot reach the Docker daemon yet; running docker %s %s with sudo. Log out and back in to use docker without sudo.", action, name))
		} else {
			si.sendLog("INFO", fmt.Sprintf("Container %s exists with status %q; running docker %s %s", name, status, action, name))
		}
		argv := dockerArgv(sudo, action, name)
		actionCtx, cancel := context.WithTimeout(ctx, si.config.InstallationTimeout)
		defer cancel()
		out, err := exec.CommandContext(actionCtx, argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // validated container name, no shell
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail != "" {
				return fmt.Errorf("failed to %s existing container %s: %w: %s", action, name, err, detail)
			}
			return fmt.Errorf("failed to %s existing container %s: %w", action, name, err)
		}
		return nil
	}
	if sudo {
		si.sendLog("INFO", "This session cannot reach the Docker daemon yet; creating the container with sudo. Log out and back in to use docker without sudo.")
		command = "sudo " + command
	}
	return si.executeCommandStream(ctx, command)
}
