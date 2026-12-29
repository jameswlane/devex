package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleBuild builds Docker images.
func (d *DockerInstaller) handleBuild(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 1 {
		return nil, fmt.Errorf("docker build accepts only one build context")
	}
	var rawArgs []string
	tag := settings.Tag
	file := settings.File
	buildCtx := settings.Context
	target := settings.Target
	noCache := settings.NoCache
	pull := settings.Pull
	var buildArgs []string
	buildArgs = append(buildArgs, settings.BuildArg...)
	buildArgs = append(buildArgs, settings.BuildArgs...)

	if len(items) > 0 {
		item := items[0]
		if item.Tag != "" {
			tag = item.Tag
		}
		if item.File != "" {
			file = item.File
		}
		// One build context: from the item's context or its operand (never its
		// ID alone), or from --context.
		var contexts []string
		for _, c := range append([]string{item.Context}, item.Packages...) {
			if c != "" && !slices.Contains(contexts, c) {
				contexts = append(contexts, c)
			}
		}
		if len(contexts) > 1 {
			return nil, fmt.Errorf("docker build accepts only one build context, got %s", strings.Join(contexts, ", "))
		}
		itemCtx := ""
		if len(contexts) == 1 {
			itemCtx = contexts[0]
		}
		if itemCtx != "" && buildCtx != "" && itemCtx != buildCtx {
			return nil, fmt.Errorf("docker build got two build contexts: %s and --context=%s", itemCtx, buildCtx)
		}
		if itemCtx != "" {
			buildCtx = itemCtx
		}
		if item.Target != "" {
			target = item.Target
		}
		if item.NoCache {
			noCache = true
		}
		if item.Pull {
			pull = true
		}
		buildArgs = append(buildArgs, item.BuildArgs...)
	}

	if tag != "" {
		rawArgs = append(rawArgs, "--tag", tag)
	}
	if file != "" {
		rawArgs = append(rawArgs, "--file", file)
	}
	for _, ba := range buildArgs {
		rawArgs = append(rawArgs, "--build-arg", ba)
	}
	if target != "" {
		rawArgs = append(rawArgs, "--target", target)
	}
	if noCache {
		rawArgs = append(rawArgs, "--no-cache")
	}
	if pull {
		rawArgs = append(rawArgs, "--pull")
	}
	if buildCtx == "" {
		buildCtx = "."
	}
	rawArgs = append(rawArgs, buildCtx)

	cmdArgs, err := d.BuildDockerBuildArgs(rawArgs)
	if err != nil {
		return nil, err
	}
	// The result answers the request item; a build without one is keyed by
	// its tag or context.
	resultItem := tag
	if len(items) > 0 {
		resultItem = items[0].itemID()
	} else if resultItem == "" {
		resultItem = buildCtx
	}
	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: resultItem, Status: sdk.StatusPlanned}}, nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, cmdArgs...); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: resultItem, Status: sdk.StatusInstalled}}, nil
}

func (d *DockerInstaller) BuildDockerBuildArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		args = []string{"."}
	}

	buildArgs := []string{"build"}
	contexts := 0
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
		case "--tag", "-t":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateImageName(v); err != nil {
				return nil, err
			}
			buildArgs = append(buildArgs, "-t", v)
		case "--file", "-f":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateDockerBuildPath(v); err != nil {
				return nil, err
			}
			buildArgs = append(buildArgs, "-f", v)
		case "--build-arg":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateEnvVar(v); err != nil {
				return nil, err
			}
			buildArgs = append(buildArgs, "--build-arg", v)
		case "--target":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateCommandArg(v); err != nil {
				return nil, err
			}
			buildArgs = append(buildArgs, "--target", v)
		case "--no-cache", "--pull":
			if hasValue {
				return nil, fmt.Errorf("flag %s does not accept a value", name)
			}
			buildArgs = append(buildArgs, name)
		default:
			if len(arg) > 0 && arg[0] == '-' {
				return nil, fmt.Errorf("unsupported docker build flag: %s", name)
			}
			if err := d.ValidateDockerBuildPath(arg); err != nil {
				return nil, err
			}
			contexts++
			if contexts > 1 {
				return nil, fmt.Errorf("docker build accepts only one build context")
			}
			buildArgs = append(buildArgs, arg)
		}
	}
	if contexts == 0 {
		return nil, fmt.Errorf("docker build context is required")
	}
	return buildArgs, nil
}

// handleUpgrade pulls updated versions of the requested Docker images.
func (d *DockerInstaller) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	results, err := d.handlePull(ctx, cc, items, settings)
	if err != nil {
		return results, err
	}
	if cc == nil || !cc.Options.DryRun {
		for i := range results {
			results[i].Status = sdk.StatusUpgraded
		}
	}
	return results, nil
}

// handlePull pulls Docker images.
func (d *DockerInstaller) handlePull(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var images []string
	for _, item := range items {
		targets := item.imageTargets()
		if len(targets) == 0 {
			return nil, fmt.Errorf("no image specified")
		}
		images = append(images, targets...)
	}
	cmdArgs, err := d.BuildDockerPullArgs(images)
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

func (d *DockerInstaller) BuildDockerPullArgs(args []string) ([]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("no image specified")
	}
	for _, image := range args {
		if err := d.ValidateImageName(image); err != nil {
			return nil, err
		}
	}
	return append([]string{"pull"}, args...), nil
}

// handlePush pushes Docker images.
func (d *DockerInstaller) handlePush(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, _ DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	images := collectDockerTargets(items)
	if len(images) == 0 {
		return nil, fmt.Errorf("no image specified")
	}
	for _, image := range images {
		if err := d.ValidateImageName(image); err != nil {
			return nil, err
		}
	}
	if cc != nil && cc.Options.DryRun {
		return plannedDockerResults(items), nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, append([]string{"push"}, images...)...); err != nil {
		return nil, err
	}
	return installedDockerResults(items), nil
}

// handleImages lists Docker images.
func (d *DockerInstaller) handleImages(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	repositories := collectDockerTargets(items)
	if len(items) > 1 || len(repositories) > 1 {
		return nil, fmt.Errorf("images takes at most one repository")
	}
	var rawArgs []string
	if settings.Filter != "" {
		rawArgs = append(rawArgs, "--filter", settings.Filter)
	}
	if settings.Format != "" {
		rawArgs = append(rawArgs, "--format", settings.Format)
	}
	if settings.All {
		rawArgs = append(rawArgs, "--all")
	}
	if settings.Digests {
		rawArgs = append(rawArgs, "--digests")
	}
	if settings.NoTrunc {
		rawArgs = append(rawArgs, "--no-trunc")
	}
	if settings.Quiet {
		rawArgs = append(rawArgs, "--quiet")
	}
	rawArgs = append(rawArgs, repositories...)

	cmdArgs, err := d.BuildDockerImagesArgs(rawArgs)
	if err != nil {
		return nil, err
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	if err := d.runDocker(ctx, cmdArgs...); err != nil {
		return nil, err
	}
	return cc.ItemResults("docker", sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (d *DockerInstaller) BuildDockerImagesArgs(args []string) ([]string, error) {
	imageArgs := []string{"images"}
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
		case "--filter", "-f":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateDockerFilter(v); err != nil {
				return nil, err
			}
			imageArgs = append(imageArgs, "-f", v)
		case "--format":
			v, err := takeValue()
			if err != nil {
				return nil, err
			}
			if err := d.ValidateDockerFormat(v); err != nil {
				return nil, err
			}
			imageArgs = append(imageArgs, "--format", v)
		case "--all", "-a", "--digests", "--no-trunc", "--quiet", "-q":
			if hasValue {
				return nil, fmt.Errorf("flag %s does not accept a value", name)
			}
			imageArgs = append(imageArgs, name)
		default:
			if len(arg) > 0 && arg[0] == '-' {
				return nil, fmt.Errorf("unsupported docker images flag: %s", name)
			}
			if err := d.ValidateImageReferencePattern(arg); err != nil {
				return nil, err
			}
			imageArgs = append(imageArgs, arg)
		}
	}
	return imageArgs, nil
}

// handleRmi removes Docker images.
func (d *DockerInstaller) handleRmi(ctx context.Context, cc *sdk.CommandContext, items []DockerItem, settings DockerSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	images := collectDockerTargets(items)
	if len(images) == 0 {
		return nil, fmt.Errorf("no images specified")
	}
	for _, image := range images {
		if err := d.ValidateImageName(image); err != nil {
			return nil, err
		}
	}
	if cc != nil && cc.Options.DryRun {
		return plannedDockerResults(items), nil
	}
	if err := d.checkDockerAvailable(); err != nil {
		return nil, err
	}
	cmdArgs := []string{"rmi"}
	if settings.Force {
		cmdArgs = append(cmdArgs, "-f")
	}
	cmdArgs = append(cmdArgs, images...)
	if err := d.runDocker(ctx, cmdArgs...); err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{Item: item.itemID(), Status: sdk.StatusRemoved})
	}
	return results, nil
}
