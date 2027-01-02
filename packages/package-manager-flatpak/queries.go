package main

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleRepositoryStatus reports problems with where one package comes from.
// It is not an sdk package query, because those do not receive the scope.
func (f *FlatpakInstaller) handleRepositoryStatus(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 1 {
		return nil, fmt.Errorf("%s requires one package", sdk.CommandRepositoryStatus)
	}
	name := items[0].ID
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, "\x00\r\n") {
		return nil, fmt.Errorf("invalid package name %q", name)
	}

	declared, appID := installSource(items[0], settings, name)
	if appID == "" || strings.HasPrefix(appID, "-") {
		return nil, fmt.Errorf("invalid application ID %q", appID)
	}
	chooser := newInstallationChooser(cc, settings)
	target, output, args, err := chooser.originOf(ctx, items[0].Options, appID)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		var reason string
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			reason = string(exit.Stderr)
		}
		return nil, sdk.QueryError("flatpak "+strings.Join(args, " "), reason, err)
	}
	origin := strings.TrimSpace(output)
	if declared != "" && origin == declared {
		return sdk.QueryResult(name, nil, nil)
	}
	official, err := chooser.fromFlathub(ctx, target, origin)
	if err != nil {
		return nil, err
	}
	var issues []string
	if !official {
		issues = append(issues, fmt.Sprintf("Flatpak package %s not from official Flathub repository", name))
	}
	return sdk.QueryResult(name, issues, nil)
}

// originOf returns the remote an app came from, the installation that says so,
// and the arguments of the last query.
func (c *installationChooser) originOf(ctx context.Context, options map[string]any, name string) (installation, string, []string, error) {
	// flatpak translates the labels of its other info output.
	query := func(i installation) (string, []string, error) {
		args := []string{"info", "--show-origin", string(i), name}
		output, err := i.output(ctx, args...)
		return output, args, err
	}
	target, ok := c.chooseForInfo(ctx, options, name)
	if ok {
		output, args, err := query(target)
		return target, output, args, err
	}
	// A name with a branch, such as org.example.App//stable, isn't on
	// flatpak's lists. Each installation has remotes of its own, so ask which
	// one has the app.
	for _, i := range []installation{target, target.other()} {
		if output, args, err := query(i); err == nil || ctx.Err() != nil {
			return i, output, args, err
		}
	}
	args := []string{"info", "--show-origin", name}
	output, err := outputAsInvokingUser(ctx, args...)
	return target, output, args, err
}

// fromFlathub reports whether the remote an app came from is Flathub. Its URL
// decides, because a remote can have any name: an app installed from a
// .flatpakref file has one of its own, such as "gimp-origin".
func (c *installationChooser) fromFlathub(ctx context.Context, i installation, origin string) (bool, error) {
	remotes, err := c.remotesOf(ctx, i)
	if err != nil {
		return false, err
	}
	found, _ := findRemote(remotes, origin)
	// Flathub has its beta apps in another repository on the same host.
	return strings.HasPrefix(found.url, flathubHost), nil
}
