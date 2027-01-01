package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// installation is one of Flatpak's two installations, named by the flag that
// selects it. The system one is changed with elevation; the user one belongs
// to the invoking user.
type installation string

const (
	systemInstallation installation = "--system"
	userInstallation   installation = "--user"
)

// name is how messages refer to the installation.
func (i installation) name() string {
	return strings.TrimPrefix(string(i), "--")
}

func (i installation) other() installation {
	if i == systemInstallation {
		return userInstallation
	}
	return systemInstallation
}

// scope is the privilege scope a change to the installation needs.
func (i installation) scope() sdk.OperationScope {
	if i == systemInstallation {
		return sdk.ScopeSystem
	}
	return sdk.ScopeUser
}

// change runs a flatpak command that modifies the installation.
func (i installation) change(ctx context.Context, args ...string) error {
	if i == systemInstallation {
		return sdk.ExecCommandWithContext(ctx, true, "flatpak", args...)
	}
	return runAsInvokingUser(ctx, args...)
}

// output returns the stdout of a flatpak command that reads the installation.
// Reads need no elevation, so system reads run as this process.
func (i installation) output(ctx context.Context, args ...string) (string, error) {
	if i == systemInstallation {
		return sdk.ExecCommandOutputWithContext(ctx, "flatpak", args...)
	}
	return outputAsInvokingUser(ctx, args...)
}

// show runs a flatpak command that prints information about the installation.
func (i installation) show(ctx context.Context, args ...string) error {
	args = append([]string{args[0], string(i)}, args[1:]...)
	if i == systemInstallation {
		return sdk.ExecCommandWithContext(ctx, false, "flatpak", args...)
	}
	return runAsInvokingUser(ctx, args...)
}

// remotes returns the installation's remotes, including disabled ones.
func (i installation) remotes(ctx context.Context) ([]remote, error) {
	output, err := i.output(ctx, "remote-list", string(i), "--show-disabled", "--columns=name,url,options")
	if err != nil {
		return nil, fmt.Errorf("failed to list %s remotes: %w", i.name(), err)
	}
	return parseRemotes(output), nil
}

// installationChooser picks the installation a request acts on. Every handler
// uses it, so checks see the installation that changes are made in.
type installationChooser struct {
	scope    string
	settings FlatpakSettings
	// fallback is used when neither the request nor an existing app or remote
	// decides. Empty means the installation with Flathub.
	fallback installation
	lists    map[installedList]map[string]string
	remotes  map[installation][]remote
	offers   map[offerList][]string
}

// offerList names a remote whose apps and runtimes are listed.
type offerList struct {
	installation
	remote string
}

// installedList is a kind of list flatpak gives of an installation.
type installedList struct {
	installation
	runtimes bool // include runtimes, not only apps
}

func newInstallationChooser(cc *sdk.CommandContext, settings FlatpakSettings) *installationChooser {
	c := &installationChooser{
		settings: settings,
		lists:    map[installedList]map[string]string{},
		remotes:  map[installation][]remote{},
		offers:   map[offerList][]string{},
	}
	if cc != nil {
		c.scope = cc.Options.Scope
	}
	return c
}

// choose returns the installation to act on, and whether has finds the app or
// remote there. The request's own scope wins. Without one, that is where the
// app or remote already is, or else the fallback. has may be nil. On an error
// the returned installation is still the one to act on.
func (c *installationChooser) choose(ctx context.Context, options map[string]any, has func(installation) (bool, error)) (installation, bool, error) {
	chosen, requested := c.requested(options)
	if !requested {
		chosen = c.fallbackInstallation(ctx)
	}
	if has == nil {
		return chosen, false, nil
	}
	found, err := has(chosen)
	if err != nil || found || requested {
		return chosen, found, err
	}
	found, err = has(chosen.other())
	if err != nil || !found {
		return chosen, false, err
	}
	return chosen.other(), true, nil
}

// chooseForApp is choose for an application, matched by its exact ID.
func (c *installationChooser) chooseForApp(ctx context.Context, options map[string]any, appID string) (installation, bool, error) {
	return c.choose(ctx, options, func(i installation) (bool, error) {
		apps, err := c.installed(ctx, installedList{installation: i})
		_, installed := apps[appID]
		return installed, err
	})
}

// chooseForRef is choose for an application or a runtime, matched by its exact ID.
func (c *installationChooser) chooseForRef(ctx context.Context, options map[string]any, id string) (installation, bool, error) {
	return c.choose(ctx, options, func(i installation) (bool, error) {
		refs, err := c.installed(ctx, installedList{installation: i, runtimes: true})
		_, installed := refs[id]
		return installed, err
	})
}

// chooseForInstall is chooseForApp for an app that comes from a remote, which
// is any remote when remoteName is empty. A new app goes to the installation
// whose remote has it, since flatpak uses only that installation's remotes.
func (c *installationChooser) chooseForInstall(ctx context.Context, options map[string]any, appID, remoteName string) (installation, bool, error) {
	target, installed, err := c.chooseForApp(ctx, options, appID)
	if _, requested := c.requested(options); installed || err != nil || requested {
		return target, installed, err
	}
	var candidates []installation
	sources := map[installation][]string{}
	for _, i := range []installation{target, target.other()} {
		if sources[i], err = c.installSources(ctx, i, remoteName); err != nil {
			return target, false, err
		}
		if len(sources[i]) > 0 {
			candidates = append(candidates, i)
		}
	}
	// Listing what a remote has can need the network, so it is only done to
	// decide between two installations.
	if len(candidates) == 1 {
		return candidates[0], false, nil
	}
	for _, i := range candidates {
		has, err := c.hasOffer(ctx, i, sources[i], appID)
		if err != nil {
			return target, false, err
		}
		if has {
			return i, false, nil
		}
	}
	return target, false, nil
}

// installSources returns the remotes flatpak would install from: the named one,
// or without a name every remote that flatpak searches.
func (c *installationChooser) installSources(ctx context.Context, i installation, remoteName string) ([]string, error) {
	remotes, err := c.remotesOf(ctx, i)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, r := range remotes {
		if r.disabled() || (remoteName == "" && r.unlisted()) || (remoteName != "" && r.name != remoteName) {
			continue
		}
		names = append(names, r.name)
	}
	return names, nil
}

// hasOffer reports whether one of the installation's remotes has the app. A
// remote that can't be read only matters when no other one has the app.
func (c *installationChooser) hasOffer(ctx context.Context, i installation, remotes []string, appID string) (bool, error) {
	var failures []error
	for _, name := range remotes {
		key := offerList{installation: i, remote: name}
		ids, ok := c.offers[key]
		if !ok {
			output, err := i.output(ctx, "remote-ls", string(i), "--all", "--columns=application", name)
			if err != nil {
				failures = append(failures, fmt.Errorf("failed to list the apps in %s remote %s: %w", i.name(), name, err))
				continue
			}
			ids = strings.Fields(output)
			c.offers[key] = ids
		}
		if slices.Contains(ids, appID) {
			return true, nil
		}
	}
	return false, errors.Join(failures...)
}

// chooseForRemote is choose for a remote, matched by its exact name. The remote
// is empty when the returned installation does not have it.
func (c *installationChooser) chooseForRemote(ctx context.Context, options map[string]any, name string) (installation, remote, bool, error) {
	var found remote
	target, exists, err := c.choose(ctx, options, func(i installation) (bool, error) {
		remotes, err := c.remotesOf(ctx, i)
		if err != nil {
			return false, err
		}
		var ok bool
		found, ok = findRemote(remotes, name)
		return ok, nil
	})
	return target, found, exists, err
}

// remotesOf returns the installation's remotes, listed once per request.
func (c *installationChooser) remotesOf(ctx context.Context, i installation) ([]remote, error) {
	if remotes, ok := c.remotes[i]; ok {
		return remotes, nil
	}
	remotes, err := i.remotes(ctx)
	if err == nil {
		c.remotes[i] = remotes
	}
	return remotes, err
}

// hasFlathub reports whether apps can be installed from the installation's Flathub.
func (c *installationChooser) hasFlathub(ctx context.Context, i installation) (bool, error) {
	names, err := c.installSources(ctx, i, flathubName)
	return len(names) > 0, err
}

// requested returns the installation the request names, if it names one.
func (c *installationChooser) requested(options map[string]any) (installation, bool) {
	user, _ := options["user"].(bool)
	system, _ := options["system"].(bool)
	switch {
	case c.scope == "user":
		return userInstallation, true
	case c.scope == "system":
		return systemInstallation, true
	case user:
		return userInstallation, true
	case system:
		return systemInstallation, true
	case c.settings.User:
		return userInstallation, true
	case c.settings.System:
		return systemInstallation, true
	}
	return "", false
}

// fallbackInstallation is the installation add-flathub set up: the system one,
// unless only the user installation has Flathub (add-flathub --user).
func (c *installationChooser) fallbackInstallation(ctx context.Context) installation {
	if c.fallback == "" {
		c.fallback = systemInstallation
		if has, err := c.hasFlathub(ctx, systemInstallation); err == nil && !has {
			if has, err := c.hasFlathub(ctx, userInstallation); err == nil && has {
				c.fallback = userInstallation
			}
		}
	}
	return c.fallback
}

// used returns the installations a command without operands acts on: the
// requested one, or else each one that has something installed.
func (c *installationChooser) used(ctx context.Context) ([]installation, error) {
	if i, ok := c.requested(nil); ok {
		return []installation{i}, nil
	}
	var used []installation
	for _, i := range []installation{systemInstallation, userInstallation} {
		refs, err := c.installed(ctx, installedList{installation: i, runtimes: true})
		if err != nil {
			return nil, err
		}
		if len(refs) > 0 {
			used = append(used, i)
		}
	}
	return used, nil
}

// installed returns the versions on the list by ID. The result is kept until
// changed is called.
func (c *installationChooser) installed(ctx context.Context, list installedList) (map[string]string, error) {
	if versions, ok := c.lists[list]; ok {
		return versions, nil
	}
	args := []string{"list", "--app", string(list.installation), "--columns=application,version"}
	if list.runtimes {
		args[1] = "--all" // without it flatpak hides locale and debug runtimes
	}
	output, err := list.output(ctx, args...)
	if err != nil {
		return nil, err
	}
	versions := map[string]string{}
	for _, line := range strings.Split(output, "\n") {
		id, version, _ := strings.Cut(line, "\t")
		if id = strings.TrimSpace(id); id != "" {
			versions[id] = strings.TrimSpace(version)
		}
	}
	c.lists[list] = versions
	return versions, nil
}

// changed drops what is known about the installation's apps and runtimes.
func (c *installationChooser) changed(i installation) {
	delete(c.lists, installedList{installation: i})
	delete(c.lists, installedList{installation: i, runtimes: true})
}

// chooseForInfo returns the installation to read a package from, or false when
// it is in neither and none was requested.
func (c *installationChooser) chooseForInfo(ctx context.Context, options map[string]any, name string) (installation, bool) {
	target, installed, _ := c.chooseForRef(ctx, options, name)
	_, requested := c.requested(options)
	return target, installed || requested
}

// show runs a flatpak command that prints information, limited to the
// requested installation. Without one it covers the system installation and the
// invoking user's, never root's own under sudo.
func (c *installationChooser) show(ctx context.Context, args ...string) error {
	i, ok := c.requested(nil)
	if !ok {
		return runAsInvokingUser(ctx, args...)
	}
	return i.show(ctx, args...)
}

// search runs flatpak search. Under sudo only root can refresh the system
// catalog and only the invoking user has their own remotes, so each
// installation with remotes is searched as its owner.
func (c *installationChooser) search(ctx context.Context, term string) error {
	if _, requested := c.requested(nil); requested || !switchToInvokingUser() {
		return c.show(ctx, "search", term)
	}
	searched := false
	var failures []error
	for _, i := range []installation{systemInstallation, userInstallation} {
		remotes, err := c.remotesOf(ctx, i)
		if err != nil || !slices.ContainsFunc(remotes, func(r remote) bool { return !r.disabled() }) {
			continue
		}
		searched = true
		if err := i.show(ctx, "search", term); err != nil {
			failures = append(failures, err)
		}
	}
	if !searched {
		return systemInstallation.show(ctx, "search", term)
	}
	return errors.Join(failures...)
}

// switchToInvokingUser reports whether a command on the user's behalf must run
// as the account behind sudo. Under sudo this process is root, so flatpak would
// use root's installation instead of the invoking user's. Plain root, with no
// SUDO_USER, keeps its own user installation.
func switchToInvokingUser() bool {
	resolver := sdk.NewPrivilegeResolver()
	if !resolver.Elevated || resolver.Getenv == nil {
		return false
	}
	invoking := resolver.Getenv("SUDO_USER")
	return invoking != "" && invoking != "root"
}

// userPrivilege runs an operation as the invoking user.
var userPrivilege = sdk.OperationPrivilege{Scope: sdk.ScopeUser}

func runAsInvokingUser(ctx context.Context, args ...string) error {
	if !switchToInvokingUser() {
		return sdk.ExecCommandWithContext(ctx, false, "flatpak", args...)
	}
	return sdk.ExecOperationWithContext(ctx, userPrivilege, "flatpak", args...)
}

func outputAsInvokingUser(ctx context.Context, args ...string) (string, error) {
	if !switchToInvokingUser() {
		return sdk.ExecCommandOutputWithContext(ctx, "flatpak", args...)
	}
	var stdout, stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: userPrivilege,
		Name:      "flatpak",
		Args:      args,
	}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if reason := strings.TrimSpace(stderr.String()); err != nil && reason != "" {
		err = fmt.Errorf("%w: %s", err, reason)
	}
	return stdout.String(), err
}
