package tui

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// The docker run options that take no value. Any other option takes the next
// word, so these tell where the image is.
var (
	dockerRunSwitches = []string{
		"--detach", "--disable-content-trust", "--help", "--init", "--interactive", "--no-healthcheck", "--oom-kill-disable",
		"--privileged", "--publish-all", "--quiet", "--read-only", "--rm", "--sig-proxy", "--tty", "--use-api-socket",
	}
	dockerRunShortSwitches = "diPqt"
)

// dockerContainerName returns the --name of a `docker run` install command.
// A --name after the image belongs to the container's command.
func dockerContainerName(command string) string {
	split, err := types.SplitCommand(command)
	if err != nil {
		return ""
	}
	words := split.SourceWords
	if len(words) < 2 || words[0] != "docker" || words[1] != "run" {
		return ""
	}
	name := ""
	for i := 2; i < len(words) && strings.HasPrefix(words[i], "-") && words[i] != "--"; i++ {
		option, value, inline := strings.Cut(words[i], "=")
		if !strings.HasPrefix(option, "--") {
			// In -dp 80:80 the last letter takes the value, in -p80:80 the rest is it.
			letters := strings.TrimLeft(option[1:], dockerRunShortSwitches)
			inline = inline || len(letters) != 1
		} else if slices.Contains(dockerRunSwitches, option) {
			inline = true
		}
		if !inline && i+1 < len(words) {
			i++
			value = words[i]
		}
		if option == "--name" {
			name = value
		}
	}
	return name
}

func replaceLeadingDocker(command, replacement string) string {
	split, err := types.SplitCommand(command)
	if err == nil && len(split.SourceWords) > 0 && split.SourceWords[0] == "docker" {
		return replacement + command[split.FirstWordEnd:]
	}
	return replacement + strings.TrimPrefix(command, "docker")
}

// plainDockerSocket matches the unix socket endpoints that need no quoting in
// an install command.
var plainDockerSocket = regexp.MustCompile(`^unix://[A-Za-z0-9_./@%+=:,-]+$`)

// dockerSudoHost returns the socket to name when docker has to run through
// sudo, or "" when it runs as this user. sudo drops DOCKER_HOST and
// DOCKER_CONTEXT, and root has its own current context, so without the socket
// root would act on another daemon. Any other endpoint, such as ssh://, stays
// with this user and fails with docker's own error.
//
// sudo is needed when the current process hits a Docker socket permission
// error. Right after setup installs Docker and adds the user to the
// docker group, the running session has not picked up the new group yet, so
// containers are managed with sudo until the user logs in again. Other
// `docker info` failures (such as a stopped daemon) are not permission errors
// and must not select sudo or the group message.
func dockerSudoHost(ctx context.Context) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	out, err := exec.CommandContext(ctx, "docker", "info").CombinedOutput() //nolint:gosec // fixed argv
	if err == nil {
		return ""
	}
	combined := strings.ToLower(string(out) + "\n" + err.Error())
	if !strings.Contains(combined, "permission denied while trying to connect to the docker") {
		return ""
	}
	endpoint, err := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output() //nolint:gosec // fixed argv
	host := strings.TrimSpace(string(endpoint))
	if err != nil || !plainDockerSocket.MatchString(host) {
		return ""
	}
	return host
}

// dockerDaemonStopped reports whether docker can't connect to the daemon even
// through sudo. Debian leaves the socket behind when the daemon stops, so a
// session outside the docker group sees a permission error on it.
func dockerDaemonStopped(ctx context.Context, sudoHost string) bool {
	argv := dockerArgv(sudoHost, "info")
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // fixed argv
	combined := strings.ToLower(string(out))
	// Docker 29 reworded the message.
	return err != nil && (strings.Contains(combined, "cannot connect to the docker daemon") || strings.Contains(combined, "failed to connect to the docker api"))
}

// dockerArgv runs docker as this user, or through sudo on the socket sudoHost.
func dockerArgv(sudoHost string, args ...string) []string {
	if sudoHost != "" {
		return append([]string{"sudo", "-n", "docker", "--host", sudoHost}, args...)
	}
	return append([]string{"docker"}, args...)
}

// dockerContainerStatus reports the existing container's state ("running",
// "exited", "paused", ...) and whether a container with name exists.
func dockerContainerStatus(ctx context.Context, name, sudoHost string) (string, bool) {
	argv := dockerArgv(sudoHost, "container", "inspect", "--format", "{{.State.Status}}", name)
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // validated container name, no shell
	if err != nil {
		return "", false
	}
	return strings.ToLower(strings.TrimSpace(string(out))), true
}

// executeDockerInstall creates or starts a database container. A running
// container with the same name is left untouched; a stopped or paused one is
// started or unpaused in place and never removed or recreated. Several listed
// images each get their own container, as in a non-interactive install.
func (si *StreamingInstaller) executeDockerInstall(ctx context.Context, app types.CrossPlatformApp, opt *types.InstallOption) error {
	if opt.ListsSeveralItems() {
		for _, image := range opt.Packages() {
			one := opt.WithPackages([]string{image})
			if err := si.executeDockerInstall(ctx, app, &one); err != nil {
				return fmt.Errorf("%s: %w", image, err)
			}
		}
		return nil
	}
	si.sendLog("INFO", fmt.Sprintf("Starting Docker installation for %s", app.Name))
	command := opt.InstallCommand()
	if strings.TrimSpace(command) == "" {
		if args, err := opt.ShellPackageArguments(); err == nil {
			command = "docker run " + args
		}
	}
	name := dockerContainerName(command)
	if name == "" {
		return si.executeCommandStream(ctx, command)
	}
	sudoHost := dockerSudoHost(ctx)
	sudo := sudoHost != ""
	if sudo && dockerDaemonStopped(ctx, sudoHost) {
		return fmt.Errorf("docker daemon is not running; start it (for example with `sudo systemctl enable --now docker.service`), then run this again to create container %s", name)
	}
	if status, exists := dockerContainerStatus(ctx, name, sudoHost); exists {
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
		argv := dockerArgv(sudoHost, action, name)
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
		command = replaceLeadingDocker(command, strings.Join(dockerArgv(sudoHost), " "))
	}
	return si.executeCommandStream(ctx, command)
}
