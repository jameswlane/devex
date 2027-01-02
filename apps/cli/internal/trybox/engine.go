package trybox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

type engineKind string

const (
	engineDocker engineKind = "Docker"
	enginePodman engineKind = "Podman"
)

// cleanPodmanConf disables host-side Podman defaults that would leak mounts,
// devices, environment variables, host names, proxies, privileges, or host
// namespaces.
const cleanPodmanConf = `[containers]
base_hosts_file = "none"
env = []
env_host = false
http_proxy = false
volumes = []
devices = []
privileged = false
netns = "private"
pidns = "private"
ipcns = "private"
utsns = "private"
`

type engineDeps struct {
	runner   commandRunner
	getenv   func(string) string
	environ  func() []string
	stateDir func() (string, error)
	newRunID func() (string, error)
	// machine returns this computer's host name and kernel release.
	machine func() (host, kernel string)
	arch    string
}

func defaultDeps() engineDeps {
	return engineDeps{
		runner:   execRunner{},
		getenv:   os.Getenv,
		environ:  os.Environ,
		stateDir: defaultStateDir,
		newRunID: generateRunID,
		machine:  thisMachine,
		arch:     runtime.GOARCH,
	}
}

func thisMachine() (host, kernel string) {
	host, _ = os.Hostname()
	release, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return host, strings.TrimSpace(string(release))
}

// engineConfig holds per-invocation temporary config files that isolate the
// container engine from host configuration.
type engineConfig struct {
	dir            string
	containersConf string
	mountsConf     string
	hooksDir       string
}

// podmanArgs are the settings that Podman takes only as flags. A hook could
// add a mount after all other settings are applied.
func (c *engineConfig) podmanArgs() []string {
	if c == nil || c.mountsConf == "" {
		return nil
	}
	return []string{"--default-mounts-file", c.mountsConf, "--hooks-dir", c.hooksDir}
}

func (c *engineConfig) cleanup() {
	if c != nil && c.dir != "" {
		_ = os.RemoveAll(c.dir)
	}
}

func makeEngineConfig(kind engineKind) (*engineConfig, error) {
	dir, err := os.MkdirTemp("", "devex-try-engine-*")
	if err != nil {
		return nil, fmt.Errorf("create temporary engine config directory: %w", err)
	}
	cfg := &engineConfig{dir: dir}
	if kind == enginePodman {
		cfg.containersConf = filepath.Join(dir, "containers.conf")
		cfg.mountsConf = filepath.Join(dir, "mounts.conf")
		cfg.hooksDir = filepath.Join(dir, "hooks")
		if err := os.Mkdir(cfg.hooksDir, 0o700); err != nil {
			cfg.cleanup()
			return nil, fmt.Errorf("create empty Podman hooks directory: %w", err)
		}
		if err := os.WriteFile(cfg.containersConf, []byte(cleanPodmanConf), 0o600); err != nil {
			cfg.cleanup()
			return nil, fmt.Errorf("write clean Podman containers.conf: %w", err)
		}
		if err := os.WriteFile(cfg.mountsConf, nil, 0o600); err != nil {
			cfg.cleanup()
			return nil, fmt.Errorf("write empty Podman mounts.conf: %w", err)
		}
	}
	return cfg, nil
}

func findEngine(ctx context.Context, deps engineDeps) (*Engine, error) {
	var failures []string
	for _, candidate := range []string{"docker", "podman"} {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		eng, reason := probeCandidate(ctx, deps, candidate)
		if eng != nil {
			return eng, nil
		}
		failures = append(failures, reason)
	}
	return nil, fmt.Errorf("no usable container engine found (%s); install or start Docker or Podman to use devex try", strings.Join(failures, "; "))
}

func probeCandidate(ctx context.Context, deps engineDeps, candidate string) (*Engine, string) {
	label := candidateDisplayName(candidate)
	binary, err := deps.runner.LookPath(candidate)
	if err != nil {
		return nil, fmt.Sprintf("%s: not installed", label)
	}

	var verOut, verErr bytes.Buffer
	_, err = deps.runner.Run(ctx, commandSpec{
		Name:   binary,
		Args:   []string{"--version"},
		Env:    deps.environ(),
		Stdout: &verOut,
		Stderr: &verErr,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Sprintf("%s: cancelled", label)
		}
		return nil, fmt.Sprintf("%s: %s", label, explainEngineError(label, verErr.String(), err))
	}

	combinedVer := strings.ToLower(verOut.String() + " " + verErr.String())
	if candidate == "podman" || strings.Contains(combinedVer, "podman") {
		return probePodman(ctx, deps, binary, candidate)
	}
	return probeDocker(ctx, deps, binary)
}

func probeDocker(ctx context.Context, deps engineDeps, binary string) (*Engine, string) {
	endpoint, reason := resolveDockerEndpoint(ctx, deps, binary)
	if reason != "" {
		return nil, reason
	}

	cfg, err := makeEngineConfig(engineDocker)
	if err != nil {
		return nil, fmt.Sprintf("Docker: %v", err)
	}
	defer cfg.cleanup()

	eng := &Engine{
		kind:     engineDocker,
		binary:   binary,
		cliName:  "docker",
		endpoint: endpoint,
		deps:     deps,
	}

	for _, check := range []struct {
		args   []string
		reject func(answer string) string
	}{
		{[]string{"version", "--format", "{{range .Server.Components}}{{.Name}}\n{{end}}"}, rejectPodmanServer},
		{[]string{"info", "--format", "{{.Name}}\n{{.KernelVersion}}\n{{.OperatingSystem}}"}, deps.rejectOtherMachine},
	} {
		var out, errBuf bytes.Buffer
		_, err = deps.runner.Run(ctx, eng.isolatedSpec(cfg, check.args, &out, &errBuf))
		if err != nil {
			return nil, fmt.Sprintf("Docker: %s", explainEngineError("Docker", errBuf.String(), err))
		}
		if reason := check.reject(out.String()); reason != "" {
			return nil, "Docker: " + reason
		}
	}
	return eng, ""
}

// rejectPodmanServer refuses Podman behind the Docker command. Its settings
// belong to the service, so only the podman command can leave them out.
func rejectPodmanServer(components string) string {
	if strings.Contains(strings.ToLower(components), "podman") {
		return "the docker command is connected to Podman"
	}
	return ""
}

// rejectOtherMachine refuses a service that a local socket forwards to another
// computer. Docker Desktop has a virtual machine of its own, so nothing tells
// whether that one is here.
func (d engineDeps) rejectOtherMachine(info string) string {
	name, rest, _ := strings.Cut(info, "\n")
	release, system, _ := strings.Cut(rest, "\n")
	host, kernel := d.machine()
	here := host != "" && kernel != "" && name == host && release == kernel
	if here || strings.TrimSpace(system) == "Docker Desktop" {
		return ""
	}
	return "the service behind the local socket isn't on this computer; devex try only uses a local engine"
}

func resolveDockerEndpoint(ctx context.Context, deps engineDeps, binary string) (string, string) {
	endpoint := strings.TrimSpace(deps.getenv("DOCKER_HOST"))
	if endpoint == "" {
		var out, errBuf bytes.Buffer
		_, err := deps.runner.Run(ctx, commandSpec{
			Name:   binary,
			Args:   []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"},
			Env:    deps.environ(),
			Stdout: &out,
			Stderr: &errBuf,
		})
		if err != nil {
			return "", fmt.Sprintf("Docker: %s", explainEngineError("Docker", errBuf.String(), err))
		}
		endpoint = strings.TrimSpace(out.String())
	}
	if !isLocalUnixSocket(endpoint) {
		return "", fmt.Sprintf("Docker: %s", describeRejectedDockerEndpoint(endpoint))
	}
	return endpoint, ""
}

func isLocalUnixSocket(endpoint string) bool {
	sock, ok := strings.CutPrefix(endpoint, "unix://")
	if !ok || !strings.HasPrefix(sock, "/") || strings.ContainsAny(sock, "\r\n\x00") {
		return false
	}
	return !strings.Contains(sock, "..")
}

func describeRejectedDockerEndpoint(endpoint string) string {
	if endpoint == "" {
		return "could not determine a local Docker Unix socket"
	}
	if scheme, _, ok := strings.Cut(endpoint, "://"); ok && scheme != "" {
		return fmt.Sprintf("configured for a remote or non-local endpoint (%s://); devex try only uses a local Unix socket", scheme)
	}
	return "configured for a non-local endpoint; devex try only uses a local Unix socket"
}

func probePodman(ctx context.Context, deps engineDeps, binary, cliName string) (*Engine, string) {
	if strings.TrimSpace(deps.getenv("CONTAINER_HOST")) != "" || strings.TrimSpace(deps.getenv("CONTAINER_CONNECTION")) != "" {
		return nil, "Podman: CONTAINER_HOST or CONTAINER_CONNECTION is set; devex try only uses a local Podman engine"
	}

	// Check the user's normal Podman configuration first so a remote connection
	// configured in containers.conf is caught and refused.
	var remoteOut, remoteErr bytes.Buffer
	_, err := deps.runner.Run(ctx, commandSpec{
		Name:   binary,
		Args:   []string{"info", "--format", "{{.Host.ServiceIsRemote}}"},
		Env:    stripEnvVars(deps.environ(), "CONTAINER_HOST", "CONTAINER_CONNECTION"),
		Stdout: &remoteOut,
		Stderr: &remoteErr,
	})
	if err != nil {
		return nil, fmt.Sprintf("Podman: %s", explainEngineError("Podman", remoteErr.String(), err))
	}
	if strings.EqualFold(strings.TrimSpace(remoteOut.String()), "true") {
		return nil, "Podman: configured for a remote service; devex try only uses a local Podman engine"
	}

	cfg, err := makeEngineConfig(enginePodman)
	if err != nil {
		return nil, fmt.Sprintf("Podman: %v", err)
	}
	defer cfg.cleanup()

	eng := &Engine{
		kind:    enginePodman,
		binary:  binary,
		cliName: cliName,
		deps:    deps,
	}

	var checkOut, checkErr bytes.Buffer
	_, err = deps.runner.Run(ctx, eng.isolatedSpec(cfg, []string{"info", "--format", "{{.Host.ServiceIsRemote}}"}, &checkOut, &checkErr))
	if err != nil {
		return nil, fmt.Sprintf("Podman: %s", explainEngineError("Podman", checkErr.String(), err))
	}
	if strings.EqualFold(strings.TrimSpace(checkOut.String()), "true") {
		return nil, "Podman: configured for a remote service; devex try only uses a local Podman engine"
	}
	return eng, ""
}

func candidateDisplayName(candidate string) string {
	if candidate == "docker" {
		return string(engineDocker)
	}
	return string(enginePodman)
}

// explainEngineError turns an engine failure into short plain-English guidance
// without ever suggesting sudo.
func explainEngineError(engineName, stderr string, err error) string {
	lower := strings.ToLower(stderr)
	// Other failures use the same words, for example about a file the engine
	// needs. Only one that is about the connection gets the short explanation.
	connecting := strings.Contains(lower, "connect") || strings.Contains(lower, "dial ")
	switch {
	case strings.Contains(lower, "proxyconnect tcp:"):
		return "cannot connect to the configured proxy"
	case connecting && strings.Contains(lower, "permission denied"):
		return fmt.Sprintf("permission denied accessing %s (check your user's permissions for the container engine)", engineName)
	case strings.Contains(lower, "cannot connect to the docker daemon"),
		strings.Contains(lower, "is the docker daemon running"),
		strings.Contains(lower, "connection refused"),
		connecting && strings.Contains(lower, "no such file or directory"):
		return fmt.Sprintf("cannot reach the %s service (is it running?)", engineName)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	}
	if line := lastNonEmptyLine(stderr); line != "" {
		return line
	}
	return err.Error()
}

// explainCommandError describes a command that failed inside the container. Its
// output is about the container, so it says nothing about the engine.
func explainCommandError(stderr string, err error) string {
	if line := lastNonEmptyLine(stderr); line != "" {
		return line
	}
	return err.Error()
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// isolatedSpec builds a commandSpec with host-config isolation applied.
// Every engine call except `pull` uses this.
func (e *Engine) isolatedSpec(cfg *engineConfig, args []string, stdout, stderr *bytes.Buffer) commandSpec {
	var stdoutWriter io.Writer
	if stdout != nil {
		stdoutWriter = stdout
	}
	var stderrWriter io.Writer
	if stderr != nil {
		stderrWriter = stderr
	}
	return e.isolatedStreamSpec(cfg, args, nil, stdoutWriter, stderrWriter)
}

func (e *Engine) isolatedStreamSpec(
	cfg *engineConfig,
	args []string,
	stdin io.Reader,
	stdout io.Writer,
	stderr io.Writer,
) commandSpec {
	fullArgs := make([]string, 0, len(args)+6)
	var env []string
	switch e.kind {
	case engineDocker:
		if e.endpoint != "" {
			fullArgs = append(fullArgs, "--host", e.endpoint)
		}
		if cfg != nil && cfg.dir != "" {
			fullArgs = append(fullArgs, "--config", cfg.dir)
		}
		env = stripEnvVars(e.deps.environ(), "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_DEFAULT_PLATFORM")
	case enginePodman:
		fullArgs = append(fullArgs, cfg.podmanArgs()...)
		env = stripEnvVars(e.deps.environ(),
			"CONTAINER_HOST",
			"CONTAINER_CONNECTION",
			"CONTAINERS_CONF",
			"CONTAINERS_CONF_OVERRIDE",
			"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "NO_PROXY", "ALL_PROXY",
			"http_proxy", "https_proxy", "ftp_proxy", "no_proxy", "all_proxy",
		)
		if cfg != nil && cfg.containersConf != "" {
			env = append(env,
				"CONTAINERS_CONF="+cfg.containersConf,
				"CONTAINERS_CONF_OVERRIDE="+cfg.containersConf,
			)
		}
	}
	fullArgs = append(fullArgs, args...)
	return commandSpec{
		Name:   e.binary,
		Args:   fullArgs,
		Env:    env,
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	}
}

// pullSpec builds a commandSpec for pulling an image. Docker keeps the user's
// own config so registry logins and rate limits apply, while still targeting
// the validated local socket.
func (e *Engine) pullSpec(cfg *engineConfig, imageRef string, stdout, stderr io.Writer) commandSpec {
	switch e.kind {
	case engineDocker:
		args := make([]string, 0, 6)
		if e.endpoint != "" {
			args = append(args, "--host", e.endpoint)
		}
		args = append(args, "pull", "--platform", e.platform(), imageRef)
		return commandSpec{
			Name:   e.binary,
			Args:   args,
			Env:    stripEnvVars(e.deps.environ(), "DOCKER_HOST", "DOCKER_CONTEXT"),
			Stdout: stdout,
			Stderr: stderr,
		}
	default:
		args := append(cfg.podmanArgs(), "pull", "--platform", e.platform(), imageRef)
		env := stripEnvVars(e.deps.environ(),
			"CONTAINER_HOST",
			"CONTAINER_CONNECTION",
			"CONTAINERS_CONF",
			"CONTAINERS_CONF_OVERRIDE",
		)
		if cfg != nil && cfg.containersConf != "" {
			env = append(env,
				"CONTAINERS_CONF="+cfg.containersConf,
				"CONTAINERS_CONF_OVERRIDE="+cfg.containersConf,
			)
		}
		return commandSpec{
			Name:   e.binary,
			Args:   args,
			Env:    env,
			Stdout: stdout,
			Stderr: stderr,
		}
	}
}

// platform is what images and containers must be built for, whatever the
// engine's own default is.
func (e *Engine) platform() string {
	return "linux/" + e.deps.arch
}

func stripEnvVars(env []string, names ...string) []string {
	drop := make(map[string]struct{}, len(names))
	for _, n := range names {
		drop[n] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, blocked := drop[key]; blocked {
			continue
		}
		out = append(out, entry)
	}
	return out
}

func (e *Engine) removeArgs(container string) []string {
	if e.kind == enginePodman {
		return []string{"rm", "-f", "-v", "-t", "0", container}
	}
	return []string{"rm", "-f", "-v", container}
}

func (e *Engine) removeCommandText(container string) string {
	cli := e.cliName
	if cli == "" {
		cli = strings.ToLower(string(e.kind))
	}
	return cli + " " + strings.Join(e.removeArgs(container), " ")
}
