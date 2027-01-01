package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type DockerRunOptions struct {
	Image      string
	Name       string
	Ports      []string
	Env        []string
	Volumes    []string
	Restart    string
	Detach     bool
	Command    []string
	ExtraFlags []string
}

func appendOptionStrings(dst []string, raw any) []string {
	switch v := raw.(type) {
	case string:
		if v != "" {
			return append(dst, v)
		}
	case []string:
		return append(dst, v...)
	case []any:
		for _, elem := range v {
			if s, ok := elem.(string); ok && s != "" {
				dst = append(dst, s)
			}
		}
	}
	return dst
}

// buildRunSpecForItem constructs validated `docker run` options and argv from a typed v2 DockerItem and DockerSettings.
func (d *DockerInstaller) buildRunSpecForItem(item DockerItem, settings DockerSettings) (DockerRunOptions, []string, error) {
	var args []string
	var image string
	if targets := item.imageTargets(); len(targets) > 0 {
		image = targets[0]
	}
	if image == "" {
		return DockerRunOptions{}, nil, fmt.Errorf("no image specified")
	}
	args = append(args, image)

	if name := runName(item, settings); name != "" {
		args = append(args, "--name", name)
	}

	var ports []string
	ports = append(ports, settings.Ports...)
	ports = append(ports, settings.Port...)
	ports = append(ports, item.Ports...)
	if item.Port != "" {
		ports = append(ports, item.Port)
	}
	ports = appendOptionStrings(ports, item.Options["port"])
	ports = appendOptionStrings(ports, item.Options["ports"])
	ports = appendOptionStrings(ports, item.Options["p"])
	for _, p := range ports {
		args = append(args, "--port", p)
	}

	var envs []string
	envs = append(envs, settings.Env...)
	envs = append(envs, item.Env...)
	envs = appendOptionStrings(envs, item.Options["env"])
	envs = appendOptionStrings(envs, item.Options["e"])
	for _, e := range envs {
		args = append(args, "--env", e)
	}

	var vols []string
	vols = append(vols, settings.Volumes...)
	vols = append(vols, settings.Volume...)
	vols = append(vols, item.Volumes...)
	if item.Volume != "" {
		vols = append(vols, item.Volume)
	}
	vols = appendOptionStrings(vols, item.Options["volume"])
	vols = appendOptionStrings(vols, item.Options["volumes"])
	vols = appendOptionStrings(vols, item.Options["v"])
	for _, v := range vols {
		args = append(args, "--volume", v)
	}

	restart := item.Restart
	if restart == "" {
		if s, ok := item.Options["restart"].(string); ok {
			restart = s
		}
	}
	if restart == "" {
		restart = settings.Restart
	}
	if restart != "" {
		args = append(args, "--restart", restart)
	}

	detach := true
	if settings.Detach != nil {
		detach = *settings.Detach
	}
	if item.Detach != nil {
		detach = *item.Detach
	}
	if b, ok := item.Options["detach"].(bool); ok {
		detach = b
	}
	if !detach {
		args = append(args, "--detach=false")
	}

	if len(item.Command) > 0 {
		args = append(args, "--")
		args = append(args, item.Command...)
	}

	options, err := d.parseDockerRunOptions(args)
	if err != nil {
		return DockerRunOptions{}, nil, err
	}
	return options, buildDockerRunArgsFromOptions(options), nil
}

// BuildDockerRunArgs converts typed template/plugin args into a safe docker run invocation.
func (d *DockerInstaller) BuildDockerRunArgs(args []string) ([]string, error) {
	options, err := d.parseDockerRunOptions(args)
	if err != nil {
		return nil, err
	}
	return buildDockerRunArgsFromOptions(options), nil
}

func buildDockerRunArgsFromOptions(options DockerRunOptions) []string {
	runArgs := []string{"run"}
	if options.Detach {
		runArgs = append(runArgs, "-d")
	}
	if options.Name != "" {
		runArgs = append(runArgs, "--name", options.Name)
	}
	for _, port := range options.Ports {
		runArgs = append(runArgs, "-p", port)
	}
	for _, env := range options.Env {
		runArgs = append(runArgs, "-e", env)
	}
	for _, volume := range options.Volumes {
		runArgs = append(runArgs, "-v", volume)
	}
	if options.Restart != "" {
		runArgs = append(runArgs, "--restart", options.Restart)
	}
	runArgs = append(runArgs, options.ExtraFlags...)
	runArgs = append(runArgs, options.Image)
	runArgs = append(runArgs, options.Command...)

	return runArgs
}

const containerInspectFormat = "{{.State.Status}}\t{{.Config.Image}}"

type inspectedContainer struct {
	exists bool
	status string
	image  string
}

func isNoSuchContainerError(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(lower, "no such container") || strings.Contains(lower, "no such object")
}

// inspectContainer looks up an existing container by name through the same
// sudo access path as other docker commands. Only "no such container" /
// "no such object" counts as absent; any other failure is returned.
func (d *DockerInstaller) inspectContainer(ctx context.Context, name string) (inspectedContainer, error) {
	stdout, stderr, err := d.captureDocker(ctx, "container", "inspect", "--format", containerInspectFormat, name)
	if err != nil {
		if isNoSuchContainerError(stderr) || isNoSuchContainerError(stdout) {
			return inspectedContainer{exists: false}, nil
		}
		classified := d.classifyDockerError(ctx, err)
		if msg := strings.TrimSpace(stderr); msg != "" && !strings.Contains(classified.Error(), msg) {
			return inspectedContainer{}, fmt.Errorf("failed to inspect container %s (%s): %w", name, msg, classified)
		}
		return inspectedContainer{}, fmt.Errorf("failed to inspect container %s: %w", name, classified)
	}
	status, image, _ := strings.Cut(strings.TrimSpace(stdout), "\t")
	return inspectedContainer{
		exists: true,
		status: strings.ToLower(strings.TrimSpace(status)),
		image:  strings.TrimSpace(image),
	}, nil
}

// handleInstall handles container installation/running.
func (d *DockerInstaller) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if settings.Engine && len(items) == 0 {
		return d.handleEnsureInstalled(ctx, cc, nil, settings)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no image specified")
	}

	specs := make([]DockerRunOptions, 0, len(items))
	runCmds := make([][]string, 0, len(items))
	for _, item := range items {
		spec, runCmd, err := d.buildRunSpecForItem(item, settings)
		if err != nil {
			return nil, err
		}
		specs = append(specs, spec)
		runCmds = append(runCmds, runCmd)
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{
				Item:   item.itemID(),
				Status: sdk.StatusPlanned,
			})
		}
		return results, nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}

	if !d.hostRunsDaemon() {
		if err := d.checkDesktopEngine(ctx, true); err != nil {
			return nil, err
		}
	}

	results := make([]sdk.Result, 0, len(items))
	var started, alreadyRunning int
	for i, item := range items {
		spec := specs[i]
		runCmd := runCmds[i]

		if spec.Name != "" {
			info, err := d.inspectContainer(ctx, spec.Name)
			if err != nil {
				return results, err
			}
			if info.exists {
				if info.image != "" && info.image != spec.Image {
					d.logger.Warning("Container %s already exists using image %s (requested %s); keeping the existing container", spec.Name, info.image, spec.Image)
				}
				switch info.status {
				case "running", "restarting":
					msg := fmt.Sprintf("container %s is already running", spec.Name)
					d.logger.Printf("Container %s is already running\n", spec.Name)
					if cc != nil {
						cc.Progress(item.itemID(), msg, 100)
					}
					results = append(results, sdk.Result{
						Item:   item.itemID(),
						Status: sdk.StatusAlreadyInstalled,
					})
					alreadyRunning++
					continue
				case "created", "exited":
					d.logger.Printf("Starting existing container %s (image: %s)\n", spec.Name, info.image)
					if err := d.runDocker(ctx, "start", spec.Name); err != nil {
						return results, fmt.Errorf("failed to start container %s: %w", spec.Name, err)
					}
					results = append(results, sdk.Result{
						Item:   item.itemID(),
						Status: sdk.StatusInstalled,
						Changes: []sdk.Change{{
							Kind:   "container",
							Action: "started",
							Name:   item.itemID(),
						}},
					})
					started++
					continue
				case "paused":
					d.logger.Printf("Unpausing existing container %s (image: %s)\n", spec.Name, info.image)
					if err := d.runDocker(ctx, "unpause", spec.Name); err != nil {
						return results, fmt.Errorf("failed to unpause container %s: %w", spec.Name, err)
					}
					results = append(results, sdk.Result{
						Item:   item.itemID(),
						Status: sdk.StatusInstalled,
						Changes: []sdk.Change{{
							Kind:   "container",
							Action: "unpaused",
							Name:   item.itemID(),
						}},
					})
					started++
					continue
				default:
					return results, fmt.Errorf("container %s already exists in state %q; remove it manually if you want to recreate it", spec.Name, info.status)
				}
			}
		}

		d.logger.Printf("Running container from image: %s\n", spec.Image)
		if err := d.runDocker(ctx, runCmd...); err != nil {
			return results, fmt.Errorf("failed to run container: %w", err)
		}
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: sdk.StatusInstalled,
			Changes: []sdk.Change{{
				Kind:   "container",
				Action: "started",
				Name:   item.itemID(),
			}},
		})
		started++
	}

	switch {
	case started > 0 && alreadyRunning == 0:
		if started == 1 {
			d.logger.Success("Container started successfully")
		} else {
			d.logger.Success("Started %d containers", started)
		}
	case started == 0 && alreadyRunning > 0:
		if alreadyRunning == 1 {
			d.logger.Success("Container is already running")
		} else {
			d.logger.Success("All %d containers are already running", alreadyRunning)
		}
	case started > 0 && alreadyRunning > 0:
		d.logger.Success("Started %d container(s); %d already running", started, alreadyRunning)
	}
	return results, nil
}

// handleUninstall removes containers.
func (d *DockerInstaller) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no containers specified")
	}

	var rawArgs []string
	force := settings.Force
	volumes := settings.WithVolumes
	for _, item := range items {
		if item.Force {
			force = true
		}
		if item.WithVolumes {
			volumes = true
		}
		targets, err := d.containerTargets(item, settings)
		if err != nil {
			return nil, err
		}
		if len(targets) == 0 {
			return nil, fmt.Errorf("no containers specified")
		}
		rawArgs = append(rawArgs, targets...)
	}
	if force {
		rawArgs = append(rawArgs, "--force")
	}
	if volumes {
		rawArgs = append(rawArgs, "--volumes")
	}

	removeArgs, containers, err := d.BuildDockerRemoveArgs(rawArgs)
	if err != nil {
		return nil, err
	}
	if len(containers) == 0 {
		return nil, fmt.Errorf("no containers specified")
	}

	if cc != nil && cc.Options.DryRun {
		results := make([]sdk.Result, 0, len(items))
		for _, item := range items {
			results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned})
		}
		return results, nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}

	d.logger.Printf("Removing containers: %s\n", strings.Join(containers, ", "))
	for _, container := range containers {
		if err := d.runDocker(ctx, "stop", container); err != nil {
			d.logger.Warning("Failed to stop container %s: %v", container, err)
		}
	}
	if err := d.runDocker(ctx, removeArgs...); err != nil {
		return nil, fmt.Errorf("failed to remove containers: %w", err)
	}

	d.logger.Success("Containers removed successfully")
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: sdk.StatusRemoved,
			Changes: []sdk.Change{{
				Kind:   "container",
				Action: "removed",
				Name:   item.itemID(),
			}},
		})
	}
	return results, nil
}

// handleStart starts stopped containers.
func (d *DockerInstaller) handleStart(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	containers := collectDockerTargets(items)
	if len(containers) == 0 {
		return nil, fmt.Errorf("no containers specified")
	}
	if err := d.ValidateContainerArgs(containers); err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedDockerResults(items), nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, append([]string{"start"}, containers...)...); err != nil {
		return nil, err
	}
	return installedDockerResults(items), nil
}

// handleStop stops running containers.
func (d *DockerInstaller) handleStop(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	containers := collectDockerTargets(items)
	if len(containers) == 0 {
		return nil, fmt.Errorf("no containers specified")
	}
	if err := d.ValidateContainerArgs(containers); err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedDockerResults(items), nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, append([]string{"stop"}, containers...)...); err != nil {
		return nil, err
	}
	return installedDockerResults(items), nil
}

// handleRestart restarts containers.
func (d *DockerInstaller) handleRestart(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	containers := collectDockerTargets(items)
	cmdArgs, err := d.BuildDockerRestartArgs(containers)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return plannedDockerResults(items), nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, cmdArgs...); err != nil {
		return nil, err
	}
	return installedDockerResults(items), nil
}

// handleList lists containers.
func (d *DockerInstaller) handleList(ctx context.Context, _ *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("list takes no arguments")
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	listArgs := []string{"ps"}
	if settings.All {
		listArgs = append(listArgs, "-a")
	}
	if err := d.runDocker(ctx, listArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "docker", Status: sdk.StatusInstalled}}, nil
}

// handleLogs shows container logs.
func (d *DockerInstaller) handleLogs(ctx context.Context, _ *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	containers := collectDockerTargets(items)
	if len(items) > 1 || len(containers) > 1 {
		return nil, fmt.Errorf("logs takes one container")
	}
	if len(containers) == 0 {
		return nil, fmt.Errorf("no container specified")
	}
	if err := d.ValidateContainerName(containers[0]); err != nil {
		return nil, err
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	cmdArgs := []string{"logs"}
	if settings.Follow {
		cmdArgs = append(cmdArgs, "-f")
	}
	if settings.Tail != "" {
		if err := d.ValidateCommandArg(settings.Tail); err != nil {
			return nil, err
		}
		cmdArgs = append(cmdArgs, "--tail", settings.Tail)
	}
	cmdArgs = append(cmdArgs, containers[0])
	if err := d.runDocker(ctx, cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: containers[0], Status: sdk.StatusInstalled}}, nil
}

// handleExec executes commands in containers.
func (d *DockerInstaller) handleExec(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// One container per call; the words after -- are its command.
	if len(items) != 1 {
		return nil, fmt.Errorf("docker exec takes one container and its command after --, for example: exec demo -- echo hello")
	}
	item := items[0]
	targets := item.effectiveTargets()
	if len(targets) != 1 {
		return nil, fmt.Errorf("docker exec takes one container, got %d", len(targets))
	}
	container := targets[0]
	rawArgs := append([]string{container}, item.Command...)
	cmdArgs, err := d.BuildDockerExecArgs(rawArgs)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: item.itemID(), Status: sdk.StatusPlanned}}, nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: item.itemID(), Status: sdk.StatusInstalled}}, nil
}

func collectDockerTargets(items []DockerItem) []string {
	var targets []string
	for _, item := range items {
		targets = append(targets, item.effectiveTargets()...)
	}
	return targets
}

func plannedDockerResults(items []DockerItem) []sdk.Result {
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned})
	}
	return results
}

func installedDockerResults(items []DockerItem) []sdk.Result {
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusInstalled})
	}
	return results
}

func (d *DockerInstaller) parseDockerRunOptions(args []string) (DockerRunOptions, error) {
	if len(args) == 0 {
		return DockerRunOptions{}, fmt.Errorf("no image specified")
	}

	options := DockerRunOptions{Detach: true}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			options.Command = append(options.Command, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") {
			if options.Image == "" {
				if err := d.ValidateImageName(arg); err != nil {
					return DockerRunOptions{}, err
				}
				options.Image = arg
				continue
			}
			options.Command = append(options.Command, arg)
			continue
		}

		name, value, hasValue := splitDockerFlag(arg)
		takeValue := func() (string, error) {
			if hasValue {
				return value, nil
			}
			i++
			if i >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", name)
			}
			return args[i], nil
		}

		switch name {
		case "--name":
			v, err := takeValue()
			if err != nil {
				return DockerRunOptions{}, err
			}
			if err := d.ValidateContainerName(v); err != nil {
				return DockerRunOptions{}, err
			}
			options.Name = v
		case "--port", "-p":
			v, err := takeValue()
			if err != nil {
				return DockerRunOptions{}, err
			}
			if err := d.ValidatePortMapping(v); err != nil {
				return DockerRunOptions{}, err
			}
			options.Ports = append(options.Ports, v)
		case "--env", "-e":
			v, err := takeValue()
			if err != nil {
				return DockerRunOptions{}, err
			}
			if err := d.ValidateEnvVar(v); err != nil {
				return DockerRunOptions{}, err
			}
			options.Env = append(options.Env, v)
		case "--volume", "-v":
			v, err := takeValue()
			if err != nil {
				return DockerRunOptions{}, err
			}
			if err := d.ValidateVolumeMount(v); err != nil {
				return DockerRunOptions{}, err
			}
			options.Volumes = append(options.Volumes, v)
		case "--restart":
			v, err := takeValue()
			if err != nil {
				return DockerRunOptions{}, err
			}
			if err := d.ValidateRestartPolicy(v); err != nil {
				return DockerRunOptions{}, err
			}
			options.Restart = v
		case "--detach", "-d":
			options.Detach = !hasValue || value != "false"
		default:
			return DockerRunOptions{}, fmt.Errorf("unsupported docker install flag: %s", name)
		}
	}
	if options.Image == "" {
		return DockerRunOptions{}, fmt.Errorf("no image specified")
	}
	if err := d.ValidateCommand(options.Command); err != nil {
		return DockerRunOptions{}, err
	}
	return options, nil
}

func (d *DockerInstaller) BuildDockerRemoveArgs(args []string) ([]string, []string, error) {
	removeArgs := []string{"rm"}
	containers := make([]string, 0, len(args))
	var forceSeen, volumeSeen bool
	for _, arg := range args {
		switch arg {
		case "--force", "-f":
			if !forceSeen {
				removeArgs = append(removeArgs, "-f")
				forceSeen = true
			}
		case "--volumes", "-v":
			if !volumeSeen {
				removeArgs = append(removeArgs, "-v")
				volumeSeen = true
			}
		default:
			if strings.HasPrefix(arg, "-") {
				return nil, nil, fmt.Errorf("unsupported docker remove flag: %s", arg)
			}
			if err := d.ValidateContainerName(arg); err != nil {
				return nil, nil, err
			}
			containers = append(containers, arg)
		}
	}
	removeArgs = append(removeArgs, containers...)
	return removeArgs, containers, nil
}

func (d *DockerInstaller) BuildDockerRestartArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("no containers specified")
	}
	if err := d.ValidateContainerArgs(args); err != nil {
		return nil, err
	}
	return append([]string{"restart"}, args...), nil
}

func (d *DockerInstaller) BuildDockerStatusArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("no containers specified")
	}
	if err := d.ValidateContainerArgs(args); err != nil {
		return nil, err
	}
	return append([]string{"inspect", "--format={{.Name}} {{.State.Status}}"}, args...), nil
}

func (d *DockerInstaller) BuildDockerExecArgs(args []string) ([]string, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("exec requires container and command")
	}
	if err := d.ValidateContainerName(args[0]); err != nil {
		return nil, err
	}
	if err := d.ValidateCommand(args[1:]); err != nil {
		return nil, err
	}

	execArgs := []string{"exec", "-i"}
	if stdoutIsTerminal() {
		execArgs = append(execArgs, "-t")
	}
	return append(execArgs, args...), nil
}

func stdoutIsTerminal() bool {
	info, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

func splitDockerFlag(arg string) (name string, value string, hasValue bool) {
	if before, after, ok := strings.Cut(arg, "="); ok {
		return before, after, true
	}
	return arg, "", false
}
