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

	// flatpak translates the labels of its other info output.
	args := []string{"info", "--show-origin"}
	query := outputAsInvokingUser
	chooser := newInstallationChooser(cc, settings)
	target, ok := chooser.chooseForInfo(ctx, items[0].Options, name)
	if ok {
		args = append(args, string(target))
		query = target.output
	}
	args = append(args, name)
	output, err := query(ctx, args...)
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
	official, err := chooser.fromFlathub(ctx, target, strings.TrimSpace(output))
	if err != nil {
		return nil, err
	}
	var issues []string
	if !official {
		issues = append(issues, fmt.Sprintf("Flatpak package %s not from official Flathub repository", name))
	}
	return sdk.QueryResult(name, issues, nil)
}

// fromFlathub reports whether the remote an app came from is Flathub. An app
// installed from a .flatpakref file has a remote of its own, such as
// "gimp-origin", with Flathub's URL.
func (c *installationChooser) fromFlathub(ctx context.Context, i installation, origin string) (bool, error) {
	if strings.Contains(origin, flathubName) {
		return true, nil
	}
	remotes, err := c.remotesOf(ctx, i)
	if err != nil {
		return false, err
	}
	found, _ := findRemote(remotes, origin)
	return sameURL(found.url, flathubRepository), nil
}
