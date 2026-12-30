// Package main implements the Docker package manager plugin for the DevEx CLI.
// This plugin provides comprehensive Docker container and image management capabilities
// along with automated Docker Engine installation and configuration.
package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// DockerItem is the per-item payload accepted by the Docker plugin.
type DockerItem struct {
	sdk.PackagesItem `devex:"operands=install:image|ensure-installed:image|pull:image|upgrade:image|build:context,describes=install|ensure-installed"`

	Image       string   `json:"image,omitempty" devex:"source=image,description=Image reference that is pulled and run"`
	Container   string   `json:"container,omitempty"`
	Name        string   `json:"name,omitempty"`
	Ports       []string `json:"ports,omitempty"`
	Port        string   `json:"port,omitempty"`
	Env         []string `json:"env,omitempty" devex:"secret,description=Environment values passed into the container"`
	Volumes     []string `json:"volumes,omitempty"`
	Volume      string   `json:"volume,omitempty"`
	Restart     string   `json:"restart,omitempty"`
	Detach      *bool    `json:"detach,omitempty"`
	Command     []string `json:"command,omitempty"`
	Force       bool     `json:"force,omitempty"`
	WithVolumes bool     `json:"with_volumes,omitempty"`
	Tag         string   `json:"tag,omitempty"`
	File        string   `json:"file,omitempty" devex:"source=url"`
	Context     string   `json:"context,omitempty" devex:"source=context"`
	BuildArgs   []string `json:"build_args,omitempty" devex:"secret,description=Values passed into the image build"`
	Target      string   `json:"target,omitempty"`
	NoCache     bool     `json:"no_cache,omitempty"`
	Pull        bool     `json:"pull,omitempty"`
	Project     string   `json:"project,omitempty"`
	Subcommand  []string `json:"subcommand,omitempty"`
}

// imageTargets returns the images an item pulls or runs. A container name is
// never one: organization policy checks only the fields listed here.
func (i DockerItem) imageTargets() []string {
	i.Container = ""
	return i.effectiveTargets()
}

func (i DockerItem) effectiveTargets() []string {
	if i.Container != "" {
		return []string{i.Container}
	}
	if i.Image != "" {
		return []string{i.Image}
	}
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

// runName is the container name that install passes to docker run --name:
// the item name, then a non-empty options.name, then the provider-wide name.
func runName(item DockerItem, settings DockerSettings) string {
	if item.Name != "" {
		return item.Name
	}
	if name, ok := item.Options["name"].(string); ok && name != "" {
		return name
	}
	return settings.Name
}

// containerTargets uses the name assigned at run time for both discovery and
// removal, then an explicit container. The image reference remains the
// request ID, even on a name miss.
func (d *DockerInstaller) containerTargets(item DockerItem, settings DockerSettings) ([]string, error) {
	name := runName(item, settings)
	if name == "" {
		name = item.Container
	}
	if name == "" {
		return item.effectiveTargets(), nil
	}
	if err := d.ValidateContainerName(name); err != nil {
		return nil, err
	}
	return []string{name}, nil
}

func (i DockerItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if i.Name != "" {
		return i.Name
	}
	if i.Container != "" {
		return i.Container
	}
	if i.Image != "" {
		return i.Image
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return "docker"
}

// DockerSettings holds provider-wide settings for Docker commands.
type DockerSettings struct {
	AddUser     bool           `json:"add_user,omitempty"`
	Name        string         `json:"name,omitempty"`
	Port        sdk.StringList `json:"port,omitempty"`
	Ports       sdk.StringList `json:"ports,omitempty"`
	Env         sdk.StringList `json:"env,omitempty" devex:"secret,description=Environment values passed into the container"`
	Volume      sdk.StringList `json:"volume,omitempty"`
	Volumes     sdk.StringList `json:"volumes,omitempty"`
	Restart     string         `json:"restart,omitempty"`
	Detach      *bool          `json:"detach,omitempty"`
	Engine      bool           `json:"engine,omitempty"`
	Force       bool           `json:"force,omitempty"`
	WithVolumes bool           `json:"with_volumes,omitempty"`
	All         bool           `json:"all,omitempty"`
	Follow      bool           `json:"follow,omitempty"`
	Tail        string         `json:"tail,omitempty"`
	Interactive bool           `json:"interactive,omitempty"`
	TTY         bool           `json:"tty,omitempty"`
	Tag         string         `json:"tag,omitempty"`
	File        string         `json:"file,omitempty" devex:"source=url"`
	Context     string         `json:"context,omitempty" devex:"source=context"`
	BuildArg    sdk.StringList `json:"build_arg,omitempty" devex:"secret,description=Value passed into the image build"`
	BuildArgs   sdk.StringList `json:"build_args,omitempty" devex:"secret,description=Values passed into the image build"`
	Target      string         `json:"target,omitempty"`
	NoCache     bool           `json:"no_cache,omitempty"`
	Pull        bool           `json:"pull,omitempty"`
	Filter      string         `json:"filter,omitempty"`
	Format      string         `json:"format,omitempty"`
	Digests     bool           `json:"digests,omitempty"`
	NoTrunc     bool           `json:"no_trunc,omitempty"`
	Quiet       bool           `json:"quiet,omitempty"`
	Project     string         `json:"project,omitempty"`
	ProjectName string         `json:"project_name,omitempty"`
}

// DockerInstaller implements Docker container management and Docker Engine installation over protocol v2.
type DockerInstaller struct {
	*sdk.PackageManagerPlugin
	provider      *sdk.Provider[DockerItem, DockerSettings]
	logger        sdk.Logger
	osReleasePath string
	// systemdRunDir overrides /run/systemd/system in tests.
	systemdRunDir string
	// dockerPIDFile overrides /run/docker.pid in tests.
	dockerPIDFile string
	// procRoot overrides /proc in tests.
	procRoot string
	// goos overrides runtime.GOOS in tests.
	goos string
	// systemBinaryDirs overrides the standard non-Windows system binary
	// directories (/usr/local/sbin, /usr/sbin, /sbin) checked after PATH for
	// daemon binaries such as dockerd. nil uses the default directories; a
	// non-nil empty slice disables the fallback in tests.
	systemBinaryDirs []string
	// waitForDaemon overrides waitForDockerDaemon in tests.
	waitForDaemon func(context.Context) bool
	// dockerSudo caches whether this session must run docker through sudo.
	dockerSudo *bool
	// dockerHost is the socket elevated docker commands are pointed at.
	dockerHost string
}

// SetLogger overrides the plugin logger (used in tests).
func (d *DockerInstaller) SetLogger(logger sdk.Logger) {
	if logger != nil {
		d.logger = logger
	}
}

func (d *DockerInstaller) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[DockerItem, DockerSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, d.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, d.handleInstall)
	prov.Handle(sdk.CommandUninstall, withoutCommand(sdk.CommandUninstall, d.handleUninstall))
	prov.Handle(sdk.CommandIsInstalled, withoutCommand(sdk.CommandIsInstalled, d.handleIsInstalled))
	prov.Handle(sdk.CommandUpgrade, withoutCommand(sdk.CommandUpgrade, d.handleUpgrade))
	prov.Handle(sdk.CommandList, withoutCommand(sdk.CommandList, d.handleList))
	prov.Handle("remove-engine", withoutCommand("remove-engine", d.handleRemoveEngine))
	prov.Handle("status", withoutCommand("status", d.handleStatus))
	prov.Handle("start", withoutCommand("start", d.handleStart))
	prov.Handle("stop", withoutCommand("stop", d.handleStop))
	prov.Handle("restart", withoutCommand("restart", d.handleRestart))
	prov.Handle("logs", withoutCommand("logs", d.handleLogs))
	prov.Handle("exec", d.handleExec)
	prov.Handle("build", withoutCommand("build", d.handleBuild))
	prov.Handle("pull", withoutCommand("pull", d.handlePull))
	prov.Handle("push", withoutCommand("push", d.handlePush))
	prov.Handle("images", withoutCommand("images", d.handleImages))
	prov.Handle("rmi", withoutCommand("rmi", d.handleRmi))
	prov.Handle("compose", withoutCommand("compose", d.handleCompose))
	prov.HandleDescribe(d.handleDescribe)
	d.provider = prov
}

// withoutCommand refuses items that carry a command for operations that
// never run one, so words after -- are not silently dropped. Only install
// and exec run a command inside a container, and ensure-installed passes
// image items on to install.
func withoutCommand(name string, h sdk.CommandHandler[DockerItem, DockerSettings]) sdk.CommandHandler[DockerItem, DockerSettings] {
	return func(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
		for _, item := range items {
			if len(item.Command) > 0 {
				return nil, fmt.Errorf("docker %s does not run a command; remove the words after --", name)
			}
		}
		return h(ctx, cc, items, settings)
	}
}

// Info returns the plugin's protocol v2 manifest.
func (d *DockerInstaller) Info() sdk.PluginInfo {
	if d.provider != nil {
		return d.provider.Info()
	}
	return d.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (d *DockerInstaller) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if d.provider == nil {
		d.initProvider(d.PackageManagerPlugin.Info())
	}
	if d.logger == nil {
		d.logger = sdk.NewDefaultLogger(false)
	}
	return d.provider.ExecuteRequest(ctx, req, emit)
}

func (d *DockerInstaller) checkDockerAvailable() error {
	if !d.isDockerAvailable() {
		return fmt.Errorf("docker is not installed on this system")
	}
	return nil
}

// isDockerAvailable checks if Docker is available.
func (d *DockerInstaller) isDockerAvailable() bool {
	return sdk.CommandExists("docker")
}

// isDockerDaemonRunning checks if Docker daemon is running.
func (d *DockerInstaller) isDockerDaemonRunning(ctx context.Context) bool {
	return d.runDocker(ctx, "info") == nil
}

// handleStatus checks Docker daemon status and optionally inspects containers.
func (d *DockerInstaller) handleStatus(ctx context.Context, _ *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	st, err := d.dockerStatus(ctx, true)
	if err != nil {
		return nil, err
	}
	switch st.State {
	case dockerStateAbsent:
		d.logger.ErrorMsg("Docker is not installed")
		return nil, fmt.Errorf("docker is not installed on this system")
	case dockerStatePartlyInstalled:
		d.logger.ErrorMsg("Docker is only partly installed: %s", st.Detail)
		return nil, fmt.Errorf("docker is only partly installed: %s", st.Detail)
	case dockerStateStopped:
		d.logger.ErrorMsg("Docker daemon is not running")
		return nil, fmt.Errorf("docker daemon is not running; %s", d.startDaemonHint())
	case dockerStateNoAccess:
		if st.sudoErr != nil {
			return nil, fmt.Errorf("%w; %s", st.sudoErr, dockerGroupReloginHint)
		}
	case dockerStateReady:
	}
	d.logger.Success("Docker daemon is running")

	var containers []string
	for _, item := range items {
		containers = append(containers, item.effectiveTargets()...)
	}
	if len(containers) > 0 {
		inspectArgs, err := d.BuildDockerStatusArgs(containers)
		if err != nil {
			return nil, err
		}
		if err := d.runDocker(ctx, inspectArgs...); err != nil {
			return nil, fmt.Errorf("failed to inspect containers: %w", err)
		}
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
		}
		return results, nil
	}

	if err := d.runDocker(ctx, "version"); err != nil {
		d.logger.Warning("Failed to get Docker version: %v", err)
	}
	return []sdk.Result{{Item: "docker", Status: sdk.StatusInstalled}}, nil
}

// handleIsInstalled checks if Docker (no items) or specified containers exist, returning per-item results with exit 0.
func (d *DockerInstaller) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		st, err := d.dockerStatus(ctx, false)
		if err != nil {
			return nil, err
		}
		status := sdk.StatusNotInstalled
		switch st.State {
		case dockerStateReady, dockerStateNoAccess, dockerStateStopped:
			status = sdk.StatusInstalled
		}
		return []sdk.Result{{Item: "docker", Status: status}}, nil
	}

	containers := make([][]string, len(items))
	for i, item := range items {
		targets, err := d.containerTargets(item, settings)
		if err != nil {
			return nil, err
		}
		containers[i] = targets
		if len(targets) == 0 {
			return nil, fmt.Errorf("no containers specified")
		}
		for _, target := range targets {
			if err := d.ValidateCommandArg(target); err != nil {
				return nil, fmt.Errorf("invalid target: %w", err)
			}
		}
	}

	if !d.isDockerAvailable() {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusNotInstalled})
		}
		return results, nil
	}

	output, err := d.runDockerOutput(ctx, "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		return nil, fmt.Errorf("failed to query docker containers: %w", err)
	}
	existing := make(map[string]bool)
	for _, line := range strings.Split(output, "\n") {
		name := strings.TrimSpace(line)
		if name != "" {
			existing[name] = true
		}
	}

	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		status := sdk.StatusInstalled
		for _, target := range containers[i] {
			if !existing[target] {
				status = sdk.StatusNotInstalled
				break
			}
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: status,
		})
	}
	return results, nil
}
