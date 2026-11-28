package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleEnsureInstalled installs Docker Engine if not present
func (d *DockerInstaller) handleEnsureInstalled(ctx context.Context, args []string) error {
	return d.ensureInstalled(ctx, sdk.NewChanges(false), hasArg(args, "--add-user"))
}

// Describe reports what ensure-installed would change, from the same code path
// it runs.
func (d *DockerInstaller) Describe(ctx context.Context, command string, args []string) (sdk.Description, error) {
	if command != "ensure-installed" {
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	changes := sdk.NewChanges(true)
	if err := d.ensureInstalled(ctx, changes, hasArg(args, "--add-user")); err != nil {
		return sdk.Description{}, err
	}
	return changes.Description(d.Info().Name, command, args), nil
}

func hasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

// ensureInstalled installs Docker Engine with Docker's documented steps for
// the distribution, starts its service and, with addUser, adds the user to the
// docker group. Each change runs, or is only recorded, through changes.
func (d *DockerInstaller) ensureInstalled(ctx context.Context, changes *sdk.Changes, addUser bool) error {
	describing := changes.Describing()
	if !describing {
		d.logger.Printf("Checking if Docker Engine is installed...\n")
	}

	if d.isDockerAvailable() {
		if d.isDockerDaemonRunning(ctx) {
			if !describing {
				d.logger.Success("Docker Engine is already installed and running")
			}
			return d.addUserIfSocketDenied(ctx, changes, addUser)
		}
		if !describing {
			d.logger.Printf("Docker is installed but daemon is not running. Starting Docker service...\n")
		}
		d.startDockerService(ctx, changes)
		if describing {
			// The daemon is down, so the socket can't be probed: preview the
			// group change unless the user is already in the group.
			if addUser && !d.userInDockerGroup(ctx) {
				return d.addUserToDockerGroup(ctx, changes)
			}
			return nil
		}
		if d.waitForDockerDaemon(ctx) {
			d.logger.Success("Docker service started successfully")
			return d.addUserIfSocketDenied(ctx, changes, addUser)
		}
	}

	if !describing {
		d.logger.Printf("Installing Docker Engine...\n")
	}
	if err := d.installDockerEngine(ctx, changes); err != nil {
		return fmt.Errorf("failed to install Docker Engine: %w", err)
	}
	d.startDockerService(ctx, changes)

	if addUser {
		if err := d.addUserToDockerGroup(ctx, changes); err != nil {
			if describing {
				return err
			}
			d.logger.Warning("Failed to add user to docker group: %v", err)
		}
	}

	if describing {
		return nil
	}
	if !d.isDockerAvailable() {
		return fmt.Errorf("docker engine installation verification failed")
	}
	d.logger.Success("Docker Engine installed successfully")
	if addUser {
		d.logger.Printf("Note: log out and back in to run docker without sudo. Until then, DevEx runs docker with sudo.\n")
	}
	return nil
}

// addUserIfSocketDenied adds the user to the docker group when Docker was
// already installed but this user can reach it only through sudo.
func (d *DockerInstaller) addUserIfSocketDenied(ctx context.Context, changes *sdk.Changes, addUser bool) error {
	if !addUser || !d.dockerNeedsSudo(ctx) {
		return nil
	}
	if err := d.addUserToDockerGroup(ctx, changes); err != nil {
		if changes.Describing() {
			return err
		}
		d.logger.Warning("Failed to add user to docker group: %v", err)
	}
	return nil
}

// dockerEnginePackages are the packages Docker's install guides name for
// docker-ce based distributions.
var dockerEnginePackages = []string{"docker-ce", "docker-ce-cli", "containerd.io", "docker-buildx-plugin", "docker-compose-plugin"}

// dockerDistroFamily maps the os-release ID and ID_LIKE to how Docker Engine
// installs there: apt, dnf, pacman or zypper.
func (d *DockerInstaller) dockerDistroFamily() (string, error) {
	values, path, err := d.readOSRelease()
	if err != nil {
		return "", err
	}
	candidates := append([]string{values["ID"]}, strings.Fields(values["ID_LIKE"])...)
	for _, candidate := range candidates {
		switch {
		case candidate == "debian" || candidate == "ubuntu":
			return "apt", nil
		case candidate == "fedora" || candidate == "rhel" || candidate == "centos":
			return "dnf", nil
		case candidate == "arch":
			return "pacman", nil
		case candidate == "suse" || strings.HasPrefix(candidate, "opensuse") || candidate == "sles":
			return "zypper", nil
		}
	}
	return "", fmt.Errorf("docker engine installation supports Debian, Ubuntu, Fedora, RHEL, Arch Linux and openSUSE (and derivatives that name one in ID_LIKE); %s names ID=%q", path, values["ID"])
}

// installDockerEngine installs Docker Engine based on the detected system
func (d *DockerInstaller) installDockerEngine(ctx context.Context, changes *sdk.Changes) error {
	family, err := d.dockerDistroFamily()
	if err != nil {
		return err
	}
	switch family {
	case "apt":
		return d.installDockerEngineDebian(ctx, changes)
	case "dnf":
		return d.installDockerEngineFedora(ctx, changes)
	case "pacman":
		return d.installDockerEngineArch(ctx, changes)
	default:
		return d.installDockerEngineSUSE(ctx, changes)
	}
}

// systemPackages records installing packages with a package manager.
func systemPackages(changes *sdk.Changes, manager string, packages []string, run func() error) error {
	return changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionPackage,
		Target: strings.Join(packages, " "),
		Scope:  sdk.ScopeSystem,
		Detail: "installed with " + manager,
	}, run)
}

const (
	dockerAptKeyPath    = "/etc/apt/keyrings/docker.asc"
	dockerAptSourcePath = "/etc/apt/sources.list.d/docker.list"
)

// installDockerEngineDebian installs Docker Engine on Debian/Ubuntu systems,
// following https://docs.docker.com/engine/install/debian/ and /ubuntu/.
func (d *DockerInstaller) installDockerEngineDebian(ctx context.Context, changes *sdk.Changes) error {
	osReleasePath := d.osReleasePath
	if osReleasePath == "" {
		osReleasePath = "/etc/os-release"
	}
	distro, codename, err := dockerAptRelease(osReleasePath)
	if err != nil {
		return err
	}
	if !changes.Describing() {
		d.logger.Printf("Installing Docker Engine on Debian/Ubuntu...\n")
	}

	prerequisites := []string{"ca-certificates", "curl"}
	if err := systemPackages(changes, "apt-get", prerequisites, func() error {
		if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "update"); err != nil {
			return fmt.Errorf("failed to update apt package lists before installing Docker prerequisites: %w", err)
		}
		d.logger.Printf("Installing prerequisites...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", append([]string{"install", "-y"}, prerequisites...)...); err != nil {
			return fmt.Errorf("failed to install Docker prerequisites ca-certificates and curl; check apt sources and network connectivity: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	keyURL := fmt.Sprintf("https://download.docker.com/linux/%s/gpg", distro)
	if err := changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionFile,
		Target: dockerAptKeyPath,
		Scope:  sdk.ScopeSystem,
		Detail: "Docker's apt signing key from " + keyURL,
	}, func() error {
		d.logger.Printf("Adding Docker GPG key...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "install", "-m", "0755", "-d", "/etc/apt/keyrings"); err != nil {
			return fmt.Errorf("failed to create apt keyrings directory: %w", err)
		}
		if err := sdk.ExecCommandWithContext(ctx, true, "curl", "-fsSL", keyURL, "-o", dockerAptKeyPath); err != nil {
			return fmt.Errorf("failed to download Docker apt key from %s: %w", keyURL, err)
		}
		if err := sdk.ExecCommandWithContext(ctx, true, "chmod", "a+r", dockerAptKeyPath); err != nil {
			return fmt.Errorf("failed to make Docker apt key readable: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	architecture, err := sdk.ExecCommandOutputWithContext(ctx, "dpkg", "--print-architecture")
	if err != nil {
		return fmt.Errorf("failed to determine dpkg architecture for Docker repository: %w", err)
	}
	architecture = strings.TrimSpace(architecture)
	if architecture == "" {
		return fmt.Errorf("failed to determine dpkg architecture for Docker repository: command returned no architecture")
	}

	source := fmt.Sprintf("deb [arch=%s signed-by=%s] https://download.docker.com/linux/%s %s stable\n", architecture, dockerAptKeyPath, distro, codename)
	if err := changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionRepository,
		Target: dockerAptSourcePath,
		Scope:  sdk.ScopeSystem,
		Detail: strings.TrimSpace(source),
	}, func() error {
		d.logger.Printf("Adding Docker repository...\n")
		request := sdk.ExecutionRequest{
			Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem},
			Name:      "tee",
			Args:      []string{dockerAptSourcePath},
		}
		streams := sdk.OperationIO{Stdin: strings.NewReader(source), Stdout: io.Discard, Stderr: os.Stderr}
		if err := sdk.RunOperation(ctx, request, streams); err != nil {
			return fmt.Errorf("failed to write Docker apt source %s: %w", dockerAptSourcePath, err)
		}
		return nil
	}); err != nil {
		return err
	}

	return systemPackages(changes, "apt-get", dockerEnginePackages, func() error {
		if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "update"); err != nil {
			return fmt.Errorf("failed to update package lists after adding Docker repo: %w", err)
		}
		d.logger.Printf("Installing Docker Engine packages...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", append([]string{"install", "-y"}, dockerEnginePackages...)...); err != nil {
			return fmt.Errorf("failed to install Docker Engine: %w", err)
		}
		return nil
	})
}

// readOSRelease reads the plugin's os-release file.
func (d *DockerInstaller) readOSRelease() (map[string]string, string, error) {
	path := d.osReleasePath
	if path == "" {
		path = "/etc/os-release"
	}
	values, err := readOSReleaseFile(path)
	return values, path, err
}

func readOSReleaseFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) && path == "/etc/os-release" {
		// os-release(5): /usr/lib/os-release is the fallback when /etc has none.
		data, err = os.ReadFile("/usr/lib/os-release")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read %s to identify the Linux distribution: %w", path, err)
	}
	return parseOSRelease(data), nil
}

func dockerAptRelease(path string) (string, string, error) {
	values, err := readOSReleaseFile(path)
	if err != nil {
		return "", "", err
	}

	candidates := append([]string{values["ID"]}, strings.Fields(values["ID_LIKE"])...)
	distro := ""
	for _, candidate := range candidates {
		if candidate == "debian" || candidate == "ubuntu" {
			distro = candidate
			break
		}
	}
	if distro == "" {
		return "", "", fmt.Errorf("docker apt installation requires Debian, Ubuntu, or a derivative with ID_LIKE in %s; select a supported package manager", path)
	}

	codename := values["UBUNTU_CODENAME"]
	if codename == "" {
		codename = values["VERSION_CODENAME"]
	}
	if codename == "" {
		return "", "", fmt.Errorf("docker apt installation requires UBUNTU_CODENAME or VERSION_CODENAME in %s", path)
	}
	return distro, codename, nil
}

func parseOSRelease(data []byte) map[string]string {
	values := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			// Values use shell quoting; fall back to stripping the quotes
			// when an escape such as \$ is not valid Go syntax.
			if unquoted, err := strconv.Unquote(value); err == nil {
				value = unquoted
			} else {
				value = value[1 : len(value)-1]
			}
		} else if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	return values
}

// dockerRPMRepo returns the docker-ce.repo Docker publishes for this
// distribution: fedora, rhel or centos.
func (d *DockerInstaller) dockerRPMRepo() (string, error) {
	values, _, err := d.readOSRelease()
	if err != nil {
		return "", err
	}
	for _, candidate := range append([]string{values["ID"]}, strings.Fields(values["ID_LIKE"])...) {
		switch candidate {
		case "fedora", "rhel", "centos":
			return candidate, nil
		}
	}
	return "", fmt.Errorf("docker engine dnf installation requires Fedora, RHEL, CentOS or a derivative with ID_LIKE")
}

// installDockerEngineFedora installs Docker Engine on Fedora and RHEL systems,
// following https://docs.docker.com/engine/install/fedora/ and /rhel/. It
// writes Docker's repo file directly, which works with both dnf4 and dnf5.
func (d *DockerInstaller) installDockerEngineFedora(ctx context.Context, changes *sdk.Changes) error {
	distro, err := d.dockerRPMRepo()
	if err != nil {
		return err
	}
	if !changes.Describing() {
		d.logger.Printf("Installing Docker Engine on %s...\n", distro)
	}

	repoURL := fmt.Sprintf("https://download.docker.com/linux/%s/docker-ce.repo", distro)
	if err := changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionRepository,
		Target: dockerRPMRepoPath,
		Scope:  sdk.ScopeSystem,
		Detail: "Docker's repository from " + repoURL,
	}, func() error {
		if err := sdk.ExecCommandWithContext(ctx, true, "dnf", "install", "-y", "ca-certificates", "curl"); err != nil {
			return fmt.Errorf("failed to install Docker prerequisites ca-certificates and curl: %w", err)
		}
		if err := sdk.ExecCommandWithContext(ctx, true, "install", "-m", "0755", "-d", "/etc/yum.repos.d"); err != nil {
			return fmt.Errorf("failed to create /etc/yum.repos.d: %w", err)
		}
		if err := sdk.ExecCommandWithContext(ctx, true, "curl", "-fsSL", repoURL, "-o", dockerRPMRepoPath); err != nil {
			return fmt.Errorf("failed to download Docker repository from %s: %w", repoURL, err)
		}
		return nil
	}); err != nil {
		return err
	}

	return systemPackages(changes, "dnf", dockerEnginePackages, func() error {
		if err := sdk.ExecCommandWithContext(ctx, true, "dnf", append([]string{"install", "-y"}, dockerEnginePackages...)...); err != nil {
			return fmt.Errorf("failed to install Docker Engine: %w", err)
		}
		return nil
	})
}

const dockerRPMRepoPath = "/etc/yum.repos.d/docker-ce.repo"

// dockerArchPackages are Arch Linux's own Docker packages
// (https://wiki.archlinux.org/title/Docker).
var dockerArchPackages = []string{"docker", "docker-buildx", "docker-compose"}

// installDockerEngineArch installs Docker Engine on Arch Linux
func (d *DockerInstaller) installDockerEngineArch(ctx context.Context, changes *sdk.Changes) error {
	return systemPackages(changes, "pacman", dockerArchPackages, func() error {
		d.logger.Printf("Installing Docker Engine on Arch Linux...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "pacman", append([]string{"-S", "--needed", "--noconfirm"}, dockerArchPackages...)...); err != nil {
			return fmt.Errorf("failed to install Docker Engine: %w", err)
		}
		return nil
	})
}

// dockerSUSEPackages are openSUSE's own Docker packages.
var dockerSUSEPackages = []string{"docker", "docker-compose"}

// installDockerEngineSUSE installs Docker Engine on openSUSE
func (d *DockerInstaller) installDockerEngineSUSE(ctx context.Context, changes *sdk.Changes) error {
	return systemPackages(changes, "zypper", dockerSUSEPackages, func() error {
		d.logger.Printf("Installing Docker Engine on openSUSE...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "zypper", append([]string{"--non-interactive", "install"}, dockerSUSEPackages...)...); err != nil {
			return fmt.Errorf("failed to install Docker Engine: %w", err)
		}
		return nil
	})
}

// systemdRunDir exists while systemd is the running service manager.
const systemdRunDir = "/run/systemd/system"

// startDockerService enables and starts the Docker service. A failure is a
// warning: Docker is installed, and the user can start it themselves.
func (d *DockerInstaller) startDockerService(ctx context.Context, changes *sdk.Changes) {
	runDir := d.systemdRunDir
	if runDir == "" {
		runDir = systemdRunDir
	}
	if _, err := os.Stat(runDir); err != nil {
		changes.Note("The Docker service is not started: systemd is not running. Start dockerd with your service manager.")
		if !changes.Describing() {
			d.logger.Warning("Docker service was not started: systemd is unavailable. Start dockerd with your service manager.")
		}
		return
	}
	_ = changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionService,
		Target: "docker.service",
		Scope:  sdk.ScopeSystem,
		Detail: "enable and start",
	}, func() error {
		d.logger.Printf("Starting Docker service...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "systemctl", "enable", "--now", "docker.service"); err != nil {
			d.logger.Warning("Failed to start Docker service: %v", err)
		}
		return nil
	})
}

// waitForDockerDaemon waits for Docker daemon to become available with retry mechanism
func (d *DockerInstaller) waitForDockerDaemon(ctx context.Context) bool {
	maxRetries := 10
	retryDelay := 2 * time.Second

	d.logger.Printf("Waiting for Docker daemon to start...")

	for i := 0; i < maxRetries; i++ {
		select {
		case <-ctx.Done():
			d.logger.Warning("Context cancelled while waiting for Docker daemon")
			return false
		case <-time.After(retryDelay):
			if d.isDockerDaemonRunning(ctx) {
				return true
			}
			d.logger.Printf("Attempt %d/%d: Docker daemon not ready yet, retrying...", i+1, maxRetries)
		}
	}

	d.logger.Warning("Docker daemon failed to start within timeout period")
	return false
}

// currentUser returns the user ensure-installed runs for.
func currentUser() (string, error) {
	for _, name := range []string{"USER", "LOGNAME"} {
		user, err := sdk.SafeGetEnv(name)
		if err == nil && user != "" {
			return user, nil
		}
	}
	return "", fmt.Errorf("unable to determine current user: both USER and LOGNAME are empty or invalid")
}

// userInDockerGroup reports whether the current user is in the docker group.
func (d *DockerInstaller) userInDockerGroup(ctx context.Context) bool {
	user, err := currentUser()
	if err != nil {
		return false
	}
	groups, err := sdk.ExecCommandOutputWithContext(ctx, "id", "-nG", user)
	if err != nil {
		return false
	}
	for _, group := range strings.Fields(groups) {
		if group == "docker" {
			return true
		}
	}
	return false
}

// addUserToDockerGroup adds the current user to the docker group, creating
// the group first when the packages did not.
func (d *DockerInstaller) addUserToDockerGroup(ctx context.Context, changes *sdk.Changes) error {
	user, err := currentUser()
	if err != nil {
		return err
	}
	if err := changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionGroup,
		Target: "docker",
		Scope:  sdk.ScopeSystem,
		Detail: "add " + user + " to the group",
	}, func() error {
		if sdk.ExecCommandWithContext(ctx, false, "getent", "group", "docker") != nil {
			if err := sdk.ExecCommandWithContext(ctx, true, "groupadd", "--system", "docker"); err != nil {
				return fmt.Errorf("failed to create the docker group: %w", err)
			}
		}
		d.logger.Printf("Adding user %s to docker group...\n", user)
		if err := sdk.ExecCommandWithContext(ctx, true, "usermod", "-aG", "docker", user); err != nil {
			return fmt.Errorf("failed to add user to docker group: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}
	changes.Note("Log out and back in to run docker without sudo.")
	return nil
}
