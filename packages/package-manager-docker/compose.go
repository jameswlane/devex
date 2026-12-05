package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// BuildDockerComposeArgs normalizes template-friendly compose flags into Docker CLI order.
func (d *DockerInstaller) BuildDockerComposeArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("no compose command specified")
	}

	globalArgs := []string{"compose"}
	commandArgs := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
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
		case "--file", "-f":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateComposeFilePath(v); err != nil {
				return nil, err
			}
			globalArgs = append(globalArgs, "-f", v)
		case "--project", "--project-name", "-p":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateContainerName(v); err != nil {
				return nil, err
			}
			globalArgs = append(globalArgs, "-p", v)
		case "--detach":
			commandArgs = append(commandArgs, "-d")
		default:
			if strings.HasPrefix(arg, "-") {
				commandArgs = append(commandArgs, arg)
				continue
			}
			if err := d.ValidateCommandArg(arg); err != nil {
				return nil, err
			}
			commandArgs = append(commandArgs, arg)
		}
	}
	if len(commandArgs) == 0 {
		return nil, fmt.Errorf("no compose command specified")
	}
	return append(globalArgs, commandArgs...), nil
}

// handleCompose handles Docker Compose operations.
func (d *DockerInstaller) handleCompose(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var rawArgs []string
	file := settings.File
	project := settings.Project
	if project == "" {
		project = settings.ProjectName
	}
	detach := settings.Detach != nil && *settings.Detach

	if len(items) > 0 {
		if items[0].File != "" {
			file = items[0].File
		}
		if items[0].Project != "" {
			project = items[0].Project
		}
		if items[0].Detach != nil {
			detach = *items[0].Detach
		}
		if len(items[0].Subcommand) > 0 {
			rawArgs = append(rawArgs, items[0].Subcommand...)
		} else {
			rawArgs = append(rawArgs, collectDockerTargets(items)...)
		}
	}
	if file != "" {
		rawArgs = append(rawArgs, "--file", file)
	}
	if project != "" {
		rawArgs = append(rawArgs, "--project", project)
	}
	if detach {
		rawArgs = append(rawArgs, "--detach")
	}
	if settings.WithVolumes {
		rawArgs = append(rawArgs, "--volumes")
	}

	composeArgs, err := d.BuildDockerComposeArgs(rawArgs)
	if err != nil {
		return nil, err
	}
	if cc != nil && cc.Options.DryRun {
		return composeResults(items, sdk.StatusPlanned), nil
	}

	composeCmd := "docker"
	fallbackArgs := composeArgs[1:]

	if !sdk.CommandExists("docker") {
		return nil, fmt.Errorf("docker is not installed")
	}

	if err := sdk.ExecCommandWithContext(ctx, false, "docker", "compose", "version"); err != nil {
		if sdk.CommandExists("docker-compose") {
			composeCmd = "docker-compose"
			composeArgs = fallbackArgs
		} else {
			return nil, fmt.Errorf("docker compose is not available")
		}
	}

	if err := d.runDockerTool(ctx, composeCmd, composeArgs...); err != nil {
		return nil, err
	}
	return composeResults(items, sdk.StatusInstalled), nil
}

// composeResults answers every request item: one compose call serves them all.
func composeResults(items []DockerItem, status sdk.ResultStatus) []sdk.Result {
	if len(items) == 0 {
		return []sdk.Result{{Item: "compose", Status: status}}
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: status})
	}
	return results
}
