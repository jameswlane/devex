// Package main is the DevEx provider for what belongs to Windows itself:
// optional features, and Windows Subsystem for Linux (WSL).
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const pluginName = "package-manager-windows-feature"

// wslRecord is the record that DevEx installed WSL. Every other record is the
// name of a feature DevEx turned on.
const wslRecord = "wsl"

var version = "dev" // Set by goreleaser

//go:embed metadata.yaml
var metadataYAML []byte

type featurePlugin struct {
	*sdk.Provider[FeatureItem, FeatureSettings]
	goos    string
	windows windowsOS
}

func newPlugin(goos string, windows windowsOS) *featurePlugin {
	p := &featurePlugin{goos: goos, windows: windows, Provider: sdk.NewProvider[FeatureItem, FeatureSettings](sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        pluginName,
		Version:     version,
		Description: "Turn on Windows optional features, or install WSL without a Linux distribution",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "windows-feature", "wsl", "windows"},
		Provides:    []string{"windows-feature"},
		Roles:       []string{"system-packages"},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandInstall, Description: "Turn on Windows features or install WSL", Usage: "Turn on the listed features that are off, or install WSL without a distribution"},
			{Name: sdk.CommandUninstall, Description: "Turn off what DevEx turned on", Usage: "Turn off the features that DevEx turned on, or remove the WSL that DevEx installed"},
			{Name: sdk.CommandIsInstalled, Description: "Check whether Windows features are on or WSL is installed", Usage: "Report installed or not_installed for every item"},
		},
	})}
	p.Handle(sdk.CommandInstall, p.each(p.installFeatures, p.installWSL))
	p.Handle(sdk.CommandUninstall, p.each(p.uninstallFeatures, p.uninstallWSL))
	p.Handle(sdk.CommandIsInstalled, p.each(p.featuresInstalled, p.wslInstalled))
	p.HandleDescribe(p.describe)
	return p
}

// NewPlugin returns the plugin for this computer.
func NewPlugin() sdk.RequestHandler { return newPlugin(runtime.GOOS, newWindows()) }

func main() { sdk.Serve(NewPlugin()) }

func (p *featurePlugin) check(item FeatureItem) error {
	if p.goos != "windows" {
		return errors.New("Windows features are only for Windows") //nolint:staticcheck // Starts with a name.
	}
	return item.validate()
}

type handler func(context.Context, *sdk.CommandContext, FeatureItem) (sdk.Result, error)

// each handles every item. One that fails does not stop the others.
func (p *featurePlugin) each(features, wsl handler) sdk.CommandHandler[FeatureItem, FeatureSettings] {
	return func(ctx context.Context, cc *sdk.CommandContext, items []FeatureItem, _ FeatureSettings) ([]sdk.Result, error) {
		if len(items) == 0 {
			return nil, errors.New("no Windows feature specified")
		}
		results := make([]sdk.Result, 0, len(items))
		var failures []error
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return results, errors.Join(append(failures, err)...)
			}
			var result sdk.Result
			err := p.check(item)
			switch {
			case err != nil:
			case item.WSL:
				result, err = wsl(ctx, cc, item)
			default:
				result, err = features(ctx, cc, item)
			}
			result.Item = item.id()
			if err != nil {
				result.Status, result.Error = sdk.StatusFailed, err.Error()
				failures = append(failures, err)
			}
			results = append(results, result)
		}
		return results, errors.Join(failures...)
	}
}

func (p *featurePlugin) featuresInstalled(ctx context.Context, _ *sdk.CommandContext, item FeatureItem) (sdk.Result, error) {
	state, err := p.windows.readFeatures(ctx, item.Features)
	if err != nil {
		return sdk.Result{}, err
	}
	if len(state.named(feature.off)) > 0 {
		return sdk.Result{Status: sdk.StatusNotInstalled}, nil
	}
	return withRestart(sdk.Result{Status: sdk.StatusInstalled}, state.waits()), nil
}

func (p *featurePlugin) installFeatures(ctx context.Context, cc *sdk.CommandContext, item FeatureItem) (sdk.Result, error) {
	state, err := p.windows.readFeatures(ctx, item.Features)
	if err != nil {
		return sdk.Result{}, err
	}
	off := state.named(feature.off)
	if len(off) == 0 {
		noteRestart(state.waits())
		return withRestart(sdk.Result{Status: sdk.StatusAlreadyInstalled}, state.waits()), nil
	}
	return p.switchFeatures(ctx, cc, item, off, true)
}

func (p *featurePlugin) uninstallFeatures(ctx context.Context, cc *sdk.CommandContext, item FeatureItem) (sdk.Result, error) {
	state, err := p.windows.readFeatures(ctx, item.Features)
	if err != nil {
		return sdk.Result{}, err
	}
	on := state.named(feature.on)
	if !cc.Options.DryRun {
		forget(state.named(feature.off)...)
	}
	if len(on) == 0 {
		return sdk.Result{Status: sdk.StatusNotInstalled}, nil
	}
	ours, others, err := split(on)
	if err != nil {
		return sdk.Result{}, err
	}
	if len(ours) == 0 {
		cc.Progress(item.id(), staysOn(others), 0)
		return sdk.Result{Status: sdk.StatusSkipped, Error: staysOn(others)}, nil
	}
	if len(others) > 0 {
		cc.Progress(item.id(), staysOn(others), 0)
	}
	return p.switchFeatures(ctx, cc, item, ours, false)
}

// switchFeatures turns the named features on or off, and keeps a record of the
// ones DevEx turned on.
func (p *featurePlugin) switchFeatures(ctx context.Context, cc *sdk.CommandContext, item FeatureItem, names []string, on bool) (sdk.Result, error) {
	status, word, done := sdk.StatusRemoved, "off", feature.off
	if on {
		status, word, done = sdk.StatusInstalled, "on", feature.on
	}
	if cc.Options.DryRun {
		return sdk.Result{Status: sdk.StatusPlanned, Changes: switched(names, word)}, nil
	}
	what := "turn " + word + " " + strings.Join(names, ", ")
	cc.Progress(item.id(), "Waiting for Windows to "+what, 0)
	restart, changeErr := p.windows.change(ctx, what, powershell(), switchArguments(on, names)...)
	var auth *sdk.AuthorizationError
	if ctx.Err() != nil || errors.As(changeErr, &auth) {
		return sdk.Result{}, changeErr
	}
	// Windows can have switched some of them before it failed.
	state, err := p.windows.read(ctx, names)
	if err != nil {
		return sdk.Result{}, errors.Join(changeErr, err)
	}
	changed := state.named(done)
	if restart {
		changed = names // Some changes only show after the restart.
	}
	if on {
		record(changed...)
	} else {
		forget(changed...)
	}
	result := sdk.Result{Status: status, Changes: switched(changed, word)}
	if changeErr == nil && len(changed) < len(names) {
		changeErr = fmt.Errorf("could not %s: Windows reported success, but the state is still the same", what)
	}
	if changeErr != nil && len(changed) > 0 {
		changeErr = fmt.Errorf("%w (now %s: %s)", changeErr, word, strings.Join(changed, ", "))
	}
	restart = restart || len(changed) > 0 && state.waits()
	noteRestart(restart)
	return withRestart(result, restart), changeErr
}

func (p *featurePlugin) wslInstalled(ctx context.Context, _ *sdk.CommandContext, _ FeatureItem) (sdk.Result, error) {
	installed, version, state, err := p.windows.readWSL(ctx)
	if !installed || err != nil {
		return sdk.Result{Status: sdk.StatusNotInstalled}, err
	}
	return withRestart(sdk.Result{Status: sdk.StatusInstalled, Version: version}, state.waits()), nil
}

func (p *featurePlugin) installWSL(ctx context.Context, cc *sdk.CommandContext, item FeatureItem) (sdk.Result, error) {
	installed, version, before, err := p.windows.readWSL(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	if installed {
		noteRestart(before.waits())
		return withRestart(sdk.Result{Status: sdk.StatusAlreadyInstalled, Version: version}, before.waits()), nil
	}
	if before.Forbidden {
		return sdk.Result{}, errForbidden
	}
	off := before.named(feature.off)
	if cc.Options.DryRun {
		return sdk.Result{Status: sdk.StatusPlanned, Changes: append(wslChange("install", ""), switched(off, "on")...)}, nil
	}
	what := "install WSL"
	if len(off) > 0 {
		what += " and turn on " + strings.Join(off, ", ")
	}
	cc.Progress(item.id(), "Waiting for Windows to "+what+", without a Linux distribution", 0)
	restart, err := p.windows.change(ctx, what, wslProgram(), "--install", "--no-distribution")
	if err != nil {
		var auth *sdk.AuthorizationError
		if ctx.Err() == nil && !errors.As(err, &auth) && !before.exact {
			err = fmt.Errorf("%w; to see what WSL says, run 'wsl --install --no-distribution' in a terminal opened with Run as administrator", err)
		}
		return sdk.Result{}, err
	}
	installed, version, after, err := p.windows.readWSL(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	var turnedOn []string
	for _, name := range after.named(feature.on) {
		if slices.Contains(off, name) {
			turnedOn = append(turnedOn, name)
		}
	}
	// WSL exits with 0 also when its features wait for a restart.
	restart = restart || len(turnedOn) > 0 || after.waits()
	noteRestart(restart)
	if !installed && !restart {
		return sdk.Result{}, errors.New("wsl.exe reported success, but WSL is not there")
	}
	record(wslRecord)
	return withRestart(sdk.Result{Status: sdk.StatusInstalled, Version: version, Changes: append(wslChange("installed", version), switched(turnedOn, "on")...)}, restart), nil
}

func (p *featurePlugin) uninstallWSL(ctx context.Context, cc *sdk.CommandContext, item FeatureItem) (sdk.Result, error) {
	installed, version, err := p.windows.wsl(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	if !installed {
		if !cc.Options.DryRun {
			forget(wslRecord)
		}
		return sdk.Result{Status: sdk.StatusNotInstalled}, nil
	}
	keep, err := p.keepWSL(ctx)
	if err != nil {
		return sdk.Result{}, err
	}
	if keep != "" {
		cc.Progress(item.id(), keep, 0)
		return sdk.Result{Status: sdk.StatusSkipped, Error: keep}, nil
	}
	if cc.Options.DryRun {
		return sdk.Result{Status: sdk.StatusPlanned, Changes: wslChange("remove", version)}, nil
	}
	cc.Progress(item.id(), "Waiting for Windows to remove WSL. "+wslFeaturesStay, 0)
	restart, err := p.windows.change(ctx, "remove WSL", wslProgram(), "--uninstall")
	if err != nil {
		return sdk.Result{}, err
	}
	noteRestart(restart)
	if installed, _, err = p.windows.wsl(ctx); err != nil {
		return sdk.Result{}, err
	}
	if installed && !restart {
		return sdk.Result{}, errors.New("wsl.exe reported success, but WSL is still there")
	}
	forget(wslRecord)
	return withRestart(sdk.Result{Status: sdk.StatusRemoved, Changes: wslChange("removed", version)}, restart), nil
}

var errForbidden = errors.New("an organization policy turned off WSL on this PC (AllowWSL is 0 in HKEY_LOCAL_MACHINE\\SOFTWARE\\Policies\\WSL), so DevEx does not install it; ask whoever manages this PC")

const wslFeaturesStay = "The Windows features that WSL uses, such as " + machinePlatform + ", stay on."

// keepWSL says why DevEx leaves WSL alone, or returns "". It refuses to remove
// a WSL that has distributions, because their files would go away with it.
func (p *featurePlugin) keepWSL(ctx context.Context) (string, error) {
	ours, _, err := split([]string{wslRecord})
	if err != nil {
		return "", err
	}
	if len(ours) == 0 {
		return "DevEx did not install WSL, so it stays. To remove it yourself, run: wsl --uninstall", nil
	}
	names, err := p.windows.distributions(ctx)
	if err != nil {
		return "", err
	}
	if len(names) > 0 {
		return "", fmt.Errorf("WSL stays, because removing it takes away these Linux distributions with all their files: %s; remove each one first with: wsl --unregister <name>", strings.Join(names, ", "))
	}
	return "", nil
}

// split separates the features DevEx turned on from the ones that were on
// before.
func split(names []string) (ours, others []string, err error) {
	for _, name := range names {
		_, recorded, err := sdk.InstalledArtifactPin(pluginName, strings.ToLower(name))
		switch {
		case err != nil:
			return nil, nil, err
		case recorded:
			ours = append(ours, name)
		default:
			others = append(others, name)
		}
	}
	return ours, others, nil
}

// record remembers what DevEx turned on, so that uninstall leaves everything
// else alone. An SDK pin is a file per name, of which only its being there
// counts.
func record(names ...string) {
	for _, name := range names {
		if err := sdk.RecordArtifactPin(pluginName, strings.ToLower(name), sdk.ArtifactPin{URL: "windows-feature:" + name}); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: DevEx could not save that it turned on %s, so uninstall will leave it on: %v\n", name, err)
		}
	}
}

func forget(names ...string) {
	for _, name := range names {
		if err := sdk.ForgetArtifactPin(pluginName, strings.ToLower(name)); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: DevEx could not remove its record of %s: %v\n", name, err)
		}
	}
}

func staysOn(names []string) string {
	return "DevEx did not turn on " + strings.Join(names, ", ") + ", so uninstall leaves it on."
}

func switched(names []string, state string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(names))
	for _, name := range names {
		changes = append(changes, sdk.Change{Kind: "windows-feature", Action: "turn " + state, Name: name})
	}
	return changes
}

func wslChange(action, version string) []sdk.Change {
	return []sdk.Change{{Kind: "package", Action: action, Name: "WSL", Version: version}}
}

const restartNote = "Restart Windows to finish. DevEx does not restart it for you."

func noteRestart(restart bool) {
	if restart {
		fmt.Fprintln(os.Stderr, restartNote)
	}
}

func withRestart(result sdk.Result, restart bool) sdk.Result {
	if restart {
		result.Data = []byte(`{"restart_required":true}`)
	}
	return result
}

// describe reports what a command would change. It needs no administrator
// rights.
func (p *featurePlugin) describe(ctx context.Context, _ *sdk.CommandContext, command string, items []FeatureItem, _ FeatureSettings) (sdk.Description, error) {
	if command != sdk.CommandInstall && command != sdk.CommandUninstall {
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
	changes := sdk.NewChanges(true)
	planned := false
	do := func(kind sdk.ActionKind, target, detail string) {
		planned = true
		_ = changes.Do(sdk.PlannedAction{Kind: kind, Target: target, Scope: sdk.ScopeSystem, Detail: detail}, nil)
	}
	for _, item := range items {
		err := p.check(item)
		switch {
		case err != nil:
		case item.WSL:
			err = p.describeWSL(ctx, command, changes, do)
		default:
			err = p.describeFeatures(ctx, command, item, changes, do)
		}
		if err != nil {
			return sdk.Description{}, err
		}
	}
	if planned {
		changes.Note("This needs administrator rights, because it changes Windows for every user of this PC.")
		changes.Note("Windows can need a restart afterwards. DevEx never restarts it.")
	}
	return changes.Description(pluginName, command, nil), nil
}

type plan func(kind sdk.ActionKind, target, detail string)

func (p *featurePlugin) describeFeatures(ctx context.Context, command string, item FeatureItem, changes *sdk.Changes, do plan) error {
	state, err := p.windows.readFeatures(ctx, item.Features)
	if err != nil {
		return err
	}
	if command == sdk.CommandInstall {
		off := state.named(feature.off)
		for _, name := range off {
			do(sdk.ActionShell, name, "turn on this Windows feature")
		}
		if len(off) == 0 && state.waits() {
			changes.Note(restartNote)
		}
		return nil
	}
	ours, others, err := split(state.named(feature.on))
	if err != nil {
		return err
	}
	for _, name := range ours {
		do(sdk.ActionShell, name, "turn off this Windows feature, which DevEx turned on")
	}
	if len(others) > 0 {
		changes.Note(staysOn(others))
	}
	return nil
}

func (p *featurePlugin) describeWSL(ctx context.Context, command string, changes *sdk.Changes, do plan) error {
	const target = "Windows Subsystem for Linux"
	installed, _, state, err := p.windows.readWSL(ctx)
	if err != nil {
		return err
	}
	if command == sdk.CommandInstall {
		switch {
		case installed && state.waits():
			changes.Note(restartNote)
		case installed:
		case state.Forbidden:
			return errForbidden
		default:
			do(sdk.ActionPackage, target, "download and install it from Microsoft, without a Linux distribution")
			for _, name := range state.named(feature.off) {
				do(sdk.ActionShell, name, "turn on this Windows feature, which WSL needs")
			}
		}
		return nil
	}
	if !installed {
		return nil
	}
	keep, err := p.keepWSL(ctx)
	if err != nil {
		return err
	}
	if keep != "" {
		changes.Note(keep)
		return nil
	}
	do(sdk.ActionPackage, target, "remove it")
	changes.Note(wslFeaturesStay)
	return nil
}
