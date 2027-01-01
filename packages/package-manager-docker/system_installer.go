package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// defaultSystemBinaryDirs lists standard Unix system binary directories that a
// non-root user's PATH often omits (for example /usr/sbin/dockerd from
// Debian's docker.io package).
var defaultSystemBinaryDirs = []string{"/usr/local/sbin", "/usr/sbin", "/sbin"}

// findCommandInSystemDirs returns the path to name on PATH or, on non-Windows
// hosts, in the standard system binary directories (/usr/local/sbin,
// /usr/sbin, /sbin) for bare command names. Returns "" when not found.
func (d *DockerInstaller) findCommandInSystemDirs(name string) string {
	if path, err := exec.LookPath(name); err == nil {
		return path
	}
	if runtime.GOOS == "windows" || name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return ""
	}
	dirs := d.systemBinaryDirs
	if dirs == nil {
		dirs = defaultSystemBinaryDirs
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// commandExistsInSystemDirs reports whether name is found on PATH or in the
// standard system binary directories.
func (d *DockerInstaller) commandExistsInSystemDirs(name string) bool {
	return d.findCommandInSystemDirs(name) != ""
}

// handleEnsureInstalled installs Docker Engine if not present (or installs containers if items are provided).
func (d *DockerInstaller) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return d.handleInstall(ctx, cc, items, settings)
	}
	dryRun := cc != nil && cc.Options.DryRun
	changes := sdk.NewChanges(dryRun)
	if err := d.ensureInstalled(ctx, changes, settings.AddUser); err != nil {
		return nil, err
	}
	if dryRun {
		return []sdk.Result{{Item: "docker-engine", Status: sdk.StatusPlanned}}, nil
	}
	desc := changes.Description(d.Info().Name, sdk.CommandEnsureInstalled, nil)
	status := sdk.StatusInstalled
	if desc.AlreadySatisfied {
		status = sdk.StatusAlreadyInstalled
	}
	return []sdk.Result{{Item: "docker-engine", Status: status}}, nil
}

// handleDescribe reports what ensure-installed or install would change, from
// the same code path they run.
func (d *DockerInstaller) handleDescribe(ctx context.Context, _ *sdk.CommandContext, targetCommand string, items []DockerItem, settings DockerSettings) (sdk.Description, error) {
	if targetCommand == "remove-engine" && len(items) > 0 {
		return sdk.Description{}, fmt.Errorf("remove-engine takes no arguments")
	}

	changes := sdk.NewChanges(true)
	switch {
	case targetCommand != sdk.CommandEnsureInstalled && targetCommand != sdk.CommandInstall:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	case len(items) > 0:
		if err := d.describeContainers(changes, items, settings); err != nil {
			return sdk.Description{}, err
		}
	case targetCommand == sdk.CommandInstall && !settings.Engine:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	default:
		if err := d.ensureInstalled(ctx, changes, settings.AddUser); err != nil {
			return sdk.Description{}, err
		}
	}
	return changes.Description(d.Info().Name, targetCommand, nil), nil
}

// describeContainers records the containers items run. Looking for existing
// ones can need sudo, which describe never uses, so each detail allows for one.
// The run command stays out: its environment values can be secret.
func (d *DockerInstaller) describeContainers(changes *sdk.Changes, items []DockerItem, settings DockerSettings) error {
	for _, item := range items {
		spec, _, err := d.buildRunSpecForItem(item, settings)
		if err != nil {
			return err
		}
		detail := "start a container"
		if spec.Name != "" {
			detail += " named " + spec.Name + ", or keep the one that exists"
		}
		_ = changes.Do(sdk.PlannedAction{
			Kind:   sdk.ActionShell,
			Target: "docker run " + spec.Image,
			Scope:  sdk.ScopeUser,
			Detail: detail,
		}, nil)
	}
	return nil
}

// ensureInstalled installs Docker Engine on Fedora, RHEL, Arch, and openSUSE
// (on Debian/Ubuntu, fresh engine installs go through the apt provider via
// `devex install docker`), starts an installed service, installs only the CLI
// when dockerd exists without docker, and with addUser adds the invoking user
// to the docker group. Each change runs, or is only recorded, through changes.
func (d *DockerInstaller) ensureInstalled(ctx context.Context, changes *sdk.Changes, addUser bool) error {
	if !d.hostRunsDaemon() {
		return d.checkDesktopEngine(ctx, !changes.Describing())
	}
	describing := changes.Describing()
	if !describing {
		d.logger.Printf("Checking if Docker Engine is installed...\n")
	}

	st, err := d.dockerStatus(ctx, !describing)
	if err != nil {
		return err
	}

	switch st.State {
	case dockerStateReady:
		if !describing {
			d.logger.Success("Docker Engine is already installed and running")
		}
		return d.addUserIfSocketDenied(ctx, changes, addUser)

	case dockerStateNoAccess:
		if !d.sudoSupported() {
			return &dockerEndpointDeniedError{output: st.Detail}
		}
		if !describing {
			d.logger.Success("Docker Engine is already installed and running")
		}
		if !addUser {
			return nil
		}
		// A member without access only needs to log in again.
		if d.userInDockerGroup(ctx) {
			changes.Note("Log out and back in to run docker without sudo.")
			return nil
		}
		return d.addUserToDockerGroup(ctx, changes)

	case dockerStateStopped:
		return d.startAndVerifyDocker(ctx, changes, addUser)

	case dockerStatePartlyInstalled:
		if st.BrokenPackage != "" {
			return fmt.Errorf("%s is installed only partway (dpkg reports %s); run `sudo dpkg --configure -a`, then run this again", st.BrokenPackage, st.BrokenState)
		}
		if !st.HasCLI && st.Daemon != "" {
			return d.ensureDockerCLIForDaemon(ctx, changes, st.Daemon, addUser)
		}
		// CLI without dockerd: install the engine as on an absent host.
		return d.installAndStartDockerEngine(ctx, changes, addUser)

	default: // dockerStateAbsent
		return d.installAndStartDockerEngine(ctx, changes, addUser)
	}
}

func (d *DockerInstaller) startAndVerifyDocker(ctx context.Context, changes *sdk.Changes, addUser bool) error {
	describing := changes.Describing()
	if !d.canStartDaemon() {
		return fmt.Errorf("docker is installed but its daemon is not running; %s", d.startDaemonHint())
	}
	if !describing {
		d.logger.Printf("Docker is installed but daemon is not running. Starting Docker service...\n")
	}
	if err := d.startDockerService(ctx, changes); err != nil {
		return err
	}
	if describing {
		// The daemon is down, so the socket can't be probed: preview the
		// group change unless the user is already in the group.
		if addUser && !d.userInDockerGroup(ctx) {
			return d.addUserToDockerGroup(ctx, changes)
		}
		return nil
	}
	wait := d.waitForDaemon
	if wait == nil {
		wait = d.waitForDockerDaemon
	}
	if !wait(ctx) {
		return fmt.Errorf("docker is installed but its daemon did not start; check `systemctl status docker` and `journalctl -u docker`")
	}
	d.logger.Success("Docker service started successfully")
	return d.addUserIfSocketDenied(ctx, changes, addUser)
}

func (d *DockerInstaller) installAndStartDockerEngine(ctx context.Context, changes *sdk.Changes, addUser bool) error {
	describing := changes.Describing()
	if !describing {
		d.logger.Printf("Installing Docker Engine...\n")
	}
	if err := d.installDockerEngine(ctx, changes); err != nil {
		var conflictErr *dockerConflictError
		if errors.As(err, &conflictErr) {
			return err
		}
		return fmt.Errorf("failed to install Docker Engine: %w", err)
	}
	if err := d.startDockerService(ctx, changes); err != nil {
		return err
	}
	if addUser {
		if err := d.addUserToDockerGroup(ctx, changes); err != nil {
			return err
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
	if !addUser || !d.sudoSupported() {
		return nil
	}
	// Under sudo the socket is always reachable, so check the invoking
	// user's groups instead.
	if sdk.NewPrivilegeResolver().Elevated {
		if d.userInDockerGroup(ctx) {
			return nil
		}
	} else if !d.dockerNeedsSudo(ctx) || d.userInDockerGroup(ctx) {
		return nil
	}
	return d.addUserToDockerGroup(ctx, changes)
}

// dockerRPMConflicts lists packages that conflict with Docker's RPM packages,
// by package metadata or by owning the same CLI plugin files. podman itself has no conflict and is preinstalled on Fedora.
var dockerRPMConflicts = []string{
	"docker",
	"docker-cli",
	"docker-io",
	"docker-engine",
	"docker-ee",
	"docker-ee-cli",
	"moby-engine",
	"docker-buildx",
	"docker-compose",
	"podman-docker",
	"containerd",
	"runc",
}

type dockerConflictError struct {
	message string
}

func (e *dockerConflictError) Error() string { return e.message }

// checkDockerRPMConflicts names the installed packages that conflict with
// Docker's RPM packages. On Debian and Ubuntu the catalog's
// conflicting_packages does this.
func checkDockerRPMConflicts(ctx context.Context) error {
	var found []string
	for _, pkg := range dockerRPMConflicts {
		present, err := packageInstalled(ctx, "dnf", pkg)
		if err != nil {
			return err
		}
		if present {
			found = append(found, pkg)
		}
	}
	if len(found) == 0 {
		return nil
	}

	verb, pronoun := "conflict", "them"
	if len(found) == 1 {
		verb, pronoun = "conflicts", "it"
	}
	return &dockerConflictError{
		message: fmt.Sprintf("%s %s with Docker Engine; nothing was changed. Remove %s first with `sudo dnf remove %s` (Docker data in /var/lib/docker is kept), then run this again",
			strings.Join(found, ", "), verb, pronoun, strings.Join(found, " ")),
	}
}

// ensureDockerCLIForDaemon installs only the matching Docker CLI package when
// dockerd is already installed without the docker command, never replacing or
// removing the user's daemon.
func (d *DockerInstaller) ensureDockerCLIForDaemon(ctx context.Context, changes *sdk.Changes, daemonPath string, addUser bool) error {
	family, err := d.dockerDistroFamily()
	if err != nil {
		return missingDockerCLIError(daemonPath)
	}

	var manager, pkg string
	switch family {
	case "apt":
		owner, ownerErr := dpkgFileOwner(ctx, daemonPath)
		if ownerErr != nil {
			return ownerErr
		}
		if cli := matchingDockerCLI(owner); cli != "" && aptHasCandidate(ctx, cli) {
			pkg = cli
		}
		manager = "apt-get"
	case "dnf":
		owner, ownerErr := rpmFileOwner(ctx, daemonPath)
		if ownerErr != nil {
			return ownerErr
		}
		if cli := matchingDockerCLI(owner); cli != "" && dnfHasCandidate(ctx, cli) {
			pkg = cli
		}
		manager = "dnf"
	default:
		return missingDockerCLIError(daemonPath)
	}

	if pkg == "" {
		return missingDockerCLIError(daemonPath)
	}
	if !d.dockerdPIDAlive() && !d.canStartDaemon() {
		return fmt.Errorf("dockerd is installed at %s but is not running; %s", daemonPath, d.startDaemonHint())
	}

	if !changes.Describing() {
		d.logger.Printf("dockerd is present at %s without the docker command; installing %s...\n", daemonPath, pkg)
	}

	if err := systemPackages(changes, manager, []string{pkg}, func() error {
		switch manager {
		case "apt-get":
			// --no-remove makes apt abort rather than remove the existing daemon.
			if err := sdk.ExecCommandWithContext(ctx, true, "apt-get", "install", "-y", "--no-install-recommends", "--no-remove", pkg); err != nil {
				return fmt.Errorf("failed to install %s: %w", pkg, err)
			}
		default:
			if err := sdk.ExecCommandWithContext(ctx, true, "dnf", "install", "-y", "--setopt=install_weak_deps=False", pkg); err != nil {
				return fmt.Errorf("failed to install %s: %w", pkg, err)
			}
		}
		return nil
	}); err != nil {
		return err
	}

	if changes.Describing() {
		if !d.dockerdPIDAlive() {
			if err := d.startDockerService(ctx, changes); err != nil {
				return err
			}
		}
		if addUser && !d.userInDockerGroup(ctx) {
			return d.addUserToDockerGroup(ctx, changes)
		}
		return nil
	}

	st, err := d.dockerStatus(ctx, true)
	if err != nil {
		return err
	}
	switch st.State {
	case dockerStateReady:
		d.logger.Success("Docker CLI installed and Docker Engine is running")
		return d.addUserIfSocketDenied(ctx, changes, addUser)
	case dockerStateNoAccess:
		d.logger.Success("Docker CLI installed and Docker Engine is running")
		if !addUser {
			return nil
		}
		// A member without access only needs to log in again.
		if d.userInDockerGroup(ctx) {
			changes.Note("Log out and back in to run docker without sudo.")
			return nil
		}
		return d.addUserToDockerGroup(ctx, changes)
	case dockerStateStopped:
		return d.startAndVerifyDocker(ctx, changes, addUser)
	default:
		return fmt.Errorf("docker CLI installation verification failed: %s", st.Detail)
	}
}

func missingDockerCLIError(daemonPath string) error {
	return fmt.Errorf("dockerd is installed at %s, but the `docker` command is missing; DevEx will not replace or remove your existing daemon. Install the Docker CLI that matches `dockerd --version` (https://docs.docker.com/engine/install/binaries/) and run this again", daemonPath)
}

// usrmergePaths returns path plus its symlink target and /sbin <-> /usr/sbin
// (and /bin <-> /usr/bin) equivalents so dpkg/rpm ownership lookups find files
// recorded under either layout.
func usrmergePaths(path string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	addWithSwap := func(p string) {
		add(p)
		for _, pair := range [][2]string{{"/usr/sbin/", "/sbin/"}, {"/usr/bin/", "/bin/"}} {
			if rest, ok := strings.CutPrefix(p, pair[0]); ok {
				add(pair[1] + rest)
			} else if rest, ok := strings.CutPrefix(p, pair[1]); ok {
				add(pair[0] + rest)
			}
		}
	}
	addWithSwap(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		addWithSwap(resolved)
	}
	return out
}

func dpkgFileOwner(ctx context.Context, path string) (string, error) {
	for _, candidate := range usrmergePaths(path) {
		out, err := sdk.ExecCommandOutputWithContext(ctx, "dpkg-query", "-S", candidate)
		if err == nil {
			for _, line := range strings.Split(out, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, "diversion ") {
					continue
				}
				lhs, _, ok := strings.Cut(line, ": ")
				if !ok {
					continue
				}
				pkg, _, _ := strings.Cut(lhs, ",")
				pkg, _, _ = strings.Cut(strings.TrimSpace(pkg), ":")
				if pkg != "" {
					return pkg, nil
				}
			}
			return "", nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
			continue
		}
		return "", packageQueryError("dpkg-query", candidate, err)
	}
	return "", nil
}

// matchingDockerCLI returns the package that ships the docker command for the
// package that owns dockerd, or "" when DevEx doesn't know the owner (such as a
// dockerd installed by hand).
func matchingDockerCLI(owner string) string {
	switch owner {
	case "docker-ce":
		return "docker-ce-cli"
	case "docker.io", "moby-engine":
		return "docker-cli"
	default:
		return ""
	}
}

func aptHasCandidate(ctx context.Context, pkg string) bool {
	cmd := sdk.NewCommandContext(ctx, "apt-cache", "policy", pkg)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if val, ok := strings.CutPrefix(strings.TrimSpace(line), "Candidate:"); ok {
			val = strings.TrimSpace(val)
			return val != "" && val != "(none)"
		}
	}
	return false
}

func rpmFileOwner(ctx context.Context, path string) (string, error) {
	for _, candidate := range usrmergePaths(path) {
		cmd := sdk.NewCommandContext(ctx, "rpm", "-qf", "--queryformat", "%{NAME}\n", candidate)
		// rpm translates the reason that is looked for below.
		cmd.Env = append(cmd.Environ(), "LC_ALL=C")
		out, err := cmd.Output()
		if err == nil {
			name, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
			return name, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && !strings.Contains(strings.ToLower(string(exitErr.Stderr)), "cannot open") {
			continue
		}
		return "", packageQueryError("rpm", candidate, err)
	}
	return "", nil
}

func dnfHasCandidate(ctx context.Context, pkg string) bool {
	out, err := sdk.ExecCommandOutputWithContext(ctx, "dnf", "-q", "repoquery", pkg)
	return err == nil && strings.TrimSpace(out) != ""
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

// installDockerEngine installs Docker Engine based on the detected system.
// Debian and Ubuntu install Docker Engine through the apt provider in the catalog.
func (d *DockerInstaller) installDockerEngine(ctx context.Context, changes *sdk.Changes) error {
	family, err := d.dockerDistroFamily()
	if err != nil {
		return err
	}
	switch family {
	case "apt":
		return fmt.Errorf("docker engine on Debian and Ubuntu is installed through the apt provider; run `devex install docker` to install Docker Engine from the catalog")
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
	if err := checkDockerRPMConflicts(ctx); err != nil {
		return err
	}
	distro, err := d.dockerRPMRepo()
	if err != nil {
		return err
	}
	if !changes.Describing() {
		d.logger.Printf("Installing Docker Engine on %s...\n", distro)
	}

	prerequisites := []string{"ca-certificates", "curl"}
	if err := systemPackages(changes, "dnf", prerequisites, func() error {
		if err := sdk.ExecCommandWithContext(ctx, true, "dnf", append([]string{"install", "-y"}, prerequisites...)...); err != nil {
			return fmt.Errorf("failed to install Docker prerequisites ca-certificates and curl: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	repoURL := fmt.Sprintf("https://download.docker.com/linux/%s/docker-ce.repo", distro)
	changes.Download(sdk.PlannedDownload{URL: repoURL})
	if err := changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionRepository,
		Target: dockerRPMRepoPath,
		Scope:  sdk.ScopeSystem,
		Detail: "Docker's repository from " + repoURL,
	}, func() error {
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

// canStartDaemon reports whether DevEx has a way to start dockerd on this host.
func (d *DockerInstaller) canStartDaemon() bool {
	return d.hostRunsDaemon() && (d.systemdRunning() || sdk.CommandExists("service"))
}

func (d *DockerInstaller) systemdRunning() bool {
	runDir := d.systemdRunDir
	if runDir == "" {
		runDir = systemdRunDir
	}
	_, err := os.Stat(runDir)
	return err == nil
}

// startDockerService enables and starts the Docker service. Without systemd it
// only notes that the user must start dockerd.
func (d *DockerInstaller) startDockerService(ctx context.Context, changes *sdk.Changes) error {
	if !d.systemdRunning() {
		if sdk.CommandExists("service") {
			return changes.Do(sdk.PlannedAction{
				Kind:   sdk.ActionService,
				Target: "docker",
				Scope:  sdk.ScopeSystem,
				Detail: "start with service",
			}, func() error {
				if err := sdk.ExecCommandWithContext(ctx, true, "service", "docker", "start"); err != nil {
					return fmt.Errorf("failed to start the docker service; check `service docker status`: %w", err)
				}
				return nil
			})
		}
		changes.Note("The Docker service is not started: systemd is not running. Start dockerd with your service manager.")
		if !changes.Describing() {
			d.logger.Warning("Docker service was not started: systemd is unavailable. Start dockerd with your service manager.")
		}
		return nil
	}
	return changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionService,
		Target: "docker.service",
		Scope:  sdk.ScopeSystem,
		Detail: "enable and start",
	}, func() error {
		d.logger.Printf("Starting Docker service...\n")
		if err := sdk.ExecCommandWithContext(ctx, true, "systemctl", "enable", "--now", "docker.service"); err != nil {
			return fmt.Errorf("failed to enable and start docker.service; check `systemctl status docker`: %w", err)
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

// currentUser returns the user ensure-installed runs for: the invoking user
// under sudo, otherwise the current one.
func currentUser() (string, error) {
	if resolver := sdk.NewPrivilegeResolver(); resolver.Elevated {
		account, err := resolver.ResolveUser(nil)
		if err != nil {
			return "", fmt.Errorf("unable to determine the invoking user: %w", err)
		}
		return account.Username, nil
	}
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
	if user == "root" {
		// Root reaches the socket without the group.
		return nil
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
