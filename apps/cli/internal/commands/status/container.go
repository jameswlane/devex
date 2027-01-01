package status

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// InContainer reports whether app runs in a Docker container, where the host's
// systemd units, configuration files, logs and client tools say nothing about it.
func InContainer(app *types.AppConfig) bool {
	return app != nil && strings.EqualFold(app.InstallMethod, "docker")
}

// checkContainerHealth reports whether the container of an application that
// runs as a service is running. Other containers may exit once they are done.
func checkContainerHealth(ctx context.Context, app *types.AppConfig) string {
	switch strings.ToLower(app.Name) {
	case "mysql", "postgresql", "postgres", "mongodb", "redis", "nginx", "apache2", "httpd", "jenkins", "elasticsearch":
	default:
		return "healthy"
	}
	name := containerName(app)
	if name == "" {
		return "healthy"
	}
	state, err := containerState(ctx, name)
	if err != nil {
		return fmt.Sprintf("could not check container %s: %v", name, err)
	}
	if state != "running" {
		return fmt.Sprintf("container %s is not running (%s)", name, state)
	}
	return "healthy"
}

// containerName returns the name app's container is created with, or "" when
// the application does not set one and Docker picks it.
func containerName(app *types.AppConfig) string {
	options, _ := app.ProviderConfig["options"].(map[string]any)
	for _, value := range []any{app.ProviderConfig["name"], options["name"]} {
		if name, ok := value.(string); ok && name != "" {
			return name
		}
	}
	option := types.InstallOption{Provider: app.InstallMethod, Config: app.ProviderConfig}
	args := slices.Concat(option.PackageFlags(), app.Options, strings.Fields(app.InstallCommand))
	for i, arg := range args {
		if name, ok := strings.CutPrefix(arg, "--name="); ok {
			return name
		}
		if arg == "--name" && i+1 < len(args) {
			return args[i+1]
		}
	}
	name, _ := app.ProviderConfig["container"].(string)
	return name
}

// containerState returns Docker's state for a container, such as "running" or
// "exited".
func containerState(ctx context.Context, name string) (string, error) {
	return askDocker(ctx, "container", "inspect", "--format", "{{.State.Status}}", "--", name)
}

// DockerEngineWorks reports whether a Docker engine answers, whichever package
// it came from. The error says why status can't tell: there may be an engine,
// but this session isn't allowed to use it.
func DockerEngineWorks(ctx context.Context) (bool, error) {
	version, err := askDocker(ctx, "version", "--format", "{{.Server.Version}}")
	if err != nil {
		reason := strings.ToLower(err.Error())
		if strings.Contains(reason, "permission denied") || strings.HasPrefix(reason, "sudo") {
			return false, err
		}
		return false, nil
	}
	return version != "", nil
}

// askDocker returns what a docker command prints. Like the Docker plugin, it
// falls back to passwordless sudo when this session may not use the Docker
// socket.
func askDocker(ctx context.Context, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, "docker", args...).Output() //nolint:gosec // fixed argv; the container name follows --
	var exit *exec.ExitError
	if runtime.GOOS != "windows" && errors.As(err, &exit) && strings.Contains(strings.ToLower(string(exit.Stderr)), "permission denied") {
		if host := selectedDockerSocket(ctx); host != "" {
			elevated, sudoErr := exec.CommandContext(ctx, "sudo", append([]string{"-n", "docker", "--host", host}, args...)...).Output() //nolint:gosec // same fixed argv, elevated
			if !errors.Is(sudoErr, exec.ErrNotFound) {                                                                                   // without sudo, Docker's own error is the reason
				output, err = elevated, sudoErr
			}
		}
	}
	return commandOutput(output, err)
}

// ask returns what a command prints. Its error is the command's own reason.
func ask(ctx context.Context, name string, args ...string) (string, error) {
	output, reason, err := sdk.RunQuery(ctx, name, args...)
	// Some tools, such as pg_isready, give the reason as their output.
	output = strings.TrimSpace(output)
	var exit *exec.ExitError
	if reason = cmp.Or(strings.TrimSpace(reason), output); errors.As(err, &exit) && reason != "" {
		return "", errors.New(reason)
	}
	return output, err
}

// commandOutput returns the output of a command that succeeded, or else the
// reason the command gave.
func commandOutput(output []byte, err error) (string, error) {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if detail := strings.TrimSpace(string(exit.Stderr)); detail != "" {
			return "", errors.New(detail)
		}
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

// selectedDockerSocket returns the unix socket this session's docker uses, or
// "" for any other endpoint. sudo drops DOCKER_HOST and DOCKER_CONTEXT, so
// without the socket root would ask another daemon.
func selectedDockerSocket(ctx context.Context) string {
	output, err := exec.CommandContext(ctx, "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	host := strings.TrimSpace(string(output))
	if err != nil || !strings.HasPrefix(host, "unix://") {
		return ""
	}
	return host
}
