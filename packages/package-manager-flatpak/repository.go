package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// handleAddFlathub adds the Flathub repository.
func (f *FlatpakInstaller) handleAddFlathub(ctx context.Context, cc *sdk.CommandContext, _ []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// This command decides where Flathub goes, so it does not follow a Flathub
	// that is already there.
	chooser := newInstallationChooser(cc, settings)
	chooser.fallback = systemInstallation
	target, _, _ := chooser.choose(ctx, nil, nil)

	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: "flathub", Status: sdk.StatusPlanned}}, nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Adding Flathub repository...\n")

	exists, err := target.hasRemote(ctx, "flathub")
	if err != nil {
		f.logger.Warning("Failed to check existing remotes: %v", err)
	} else if exists {
		f.logger.Success("Flathub repository already configured")
		return []sdk.Result{{Item: "flathub", Status: sdk.StatusAlreadyInstalled}}, nil
	}

	flathubURL := "https://dl.flathub.org/repo/flathub.flatpakrepo"
	installArgs := []string{"remote-add", "--if-not-exists", string(target), "flathub", flathubURL}

	if err := target.change(ctx, installArgs...); err != nil {
		return nil, fmt.Errorf("failed to add Flathub repository: %w", err)
	}

	f.logger.Success("Flathub repository added successfully")
	return []sdk.Result{{
		Item:   "flathub",
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{{
			Kind:   "repository",
			Action: "added",
			Name:   "flathub",
		}},
	}}, nil
}

// hasRemoteName reports whether output from `flatpak remote-list --columns=name`
// contains a line matching target exactly after trimming whitespace.
func hasRemoteName(output, target string) bool {
	for _, line := range strings.Split(output, "\n") {
		if strings.TrimSpace(line) == target {
			return true
		}
	}
	return false
}

// handleRemoteAdd adds a new remote repository.
func (f *FlatpakInstaller) handleRemoteAdd(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var remoteName, remoteURL string
	// Every request item gets a result keyed to its own ID.
	resultIDs := []string{}
	for _, item := range items {
		if item.ID != "" {
			resultIDs = append(resultIDs, item.ID)
		}
	}
	switch {
	case settings.Name != "" && settings.URL != "":
		if len(items) > 0 {
			return nil, fmt.Errorf("remote-add takes <name> <url> or --name and --url, not both")
		}
		remoteName, remoteURL = settings.Name, settings.URL
	case len(items) == 1 && items[0].Name != "" && items[0].URL != "":
		remoteName, remoteURL = items[0].Name, items[0].URL
	default:
		// Operands: remote-add NAME URL, nothing more.
		var vals []string
		for _, item := range items {
			vals = append(vals, item.effectivePackages()...)
		}
		if len(vals) > 2 {
			return nil, fmt.Errorf("remote-add takes exactly <name> <url>, got %d values", len(vals))
		}
		if len(vals) == 2 {
			remoteName, remoteURL = vals[0], vals[1]
		}
	}
	if remoteName == "" || remoteURL == "" {
		return nil, fmt.Errorf("remote-add requires: <name> <url>")
	}

	if err := f.validateRemoteName(remoteName); err != nil {
		return nil, fmt.Errorf("invalid remote name: %w", err)
	}
	if err := f.validateRemoteURL(remoteURL); err != nil {
		return nil, fmt.Errorf("invalid remote URL: %w", err)
	}

	results := func(status sdk.ResultStatus) []sdk.Result {
		if len(resultIDs) == 0 {
			return []sdk.Result{{Item: remoteName, Status: status}}
		}
		out := make([]sdk.Result, 0, len(resultIDs))
		for _, id := range resultIDs {
			out = append(out, sdk.Result{Item: id, Status: status})
		}
		return out
	}
	if cc != nil && cc.Options.DryRun {
		return results(sdk.StatusPlanned), nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Adding remote: %s (%s)\n", remoteName, remoteURL)

	target, _, _ := newInstallationChooser(cc, settings).choose(ctx, remoteOptions(items), nil)
	if err := target.change(ctx, "remote-add", "--if-not-exists", string(target), remoteName, remoteURL); err != nil {
		return nil, fmt.Errorf("failed to add remote %s: %w", remoteName, err)
	}

	f.logger.Success("Successfully added remote: %s", remoteName)
	return results(sdk.StatusInstalled), nil
}

// handleRemoteRemove removes a remote repository.
func (f *FlatpakInstaller) handleRemoteRemove(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// One remote per call, so no named remote is silently left in place.
	if len(items) > 1 || (settings.Name != "" && len(items) > 0) || (len(items) == 1 && len(items[0].effectivePackages()) > 1) {
		return nil, fmt.Errorf("remote-remove takes exactly one remote name")
	}
	remoteName := settings.Name
	if remoteName == "" && len(items) > 0 {
		if items[0].Name != "" {
			remoteName = items[0].Name
		} else if pkgs := items[0].effectivePackages(); len(pkgs) > 0 {
			remoteName = pkgs[0]
		}
	}
	if remoteName == "" {
		return nil, fmt.Errorf("no remote name specified")
	}
	if err := f.validateRemoteName(remoteName); err != nil {
		return nil, fmt.Errorf("invalid remote name: %w", err)
	}
	resultItem := remoteName
	if len(items) == 1 && items[0].ID != "" {
		resultItem = items[0].ID
	}
	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: resultItem, Status: sdk.StatusPlanned}}, nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Removing remote: %s\n", remoteName)

	target, exists, err := newInstallationChooser(cc, settings).choose(ctx, remoteOptions(items), func(i installation) (bool, error) {
		return i.hasRemote(ctx, remoteName)
	})
	if err != nil {
		f.logger.Warning("Failed to check if remote exists: %v", err)
	} else if !exists {
		f.logger.Printf("Remote %s does not exist, skipping\n", remoteName)
		return []sdk.Result{{Item: resultItem, Status: sdk.StatusNotInstalled}}, nil
	}

	if err := target.change(ctx, "remote-delete", string(target), remoteName); err != nil {
		return nil, fmt.Errorf("failed to remove remote %s: %w", remoteName, err)
	}

	f.logger.Success("Successfully removed remote: %s", remoteName)
	return []sdk.Result{{Item: resultItem, Status: sdk.StatusRemoved}}, nil
}

// handleRemoteList lists configured remotes.
func (f *FlatpakInstaller) handleRemoteList(ctx context.Context, cc *sdk.CommandContext, _ []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}
	f.logger.Println("Configured Flatpak remotes:")
	if err := newInstallationChooser(cc, settings).show(ctx, "remote-list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "flatpak", Status: sdk.StatusInstalled}}, nil
}

// remoteOptions returns the options of the item that names the remote.
func remoteOptions(items []FlatpakItem) map[string]any {
	if len(items) == 0 {
		return nil
	}
	return items[0].Options
}

// GetFlathubURL returns the standard Flathub repository URL.
func (f *FlatpakInstaller) GetFlathubURL() string {
	return "https://dl.flathub.org/repo/flathub.flatpakrepo"
}

// GetKDEAppsURL returns the KDE Apps repository URL.
func (f *FlatpakInstaller) GetKDEAppsURL() string {
	return "https://distribute.kde.org/kdeapps.flatpakrepo"
}

// GetGnomeNightlyURL returns the GNOME Nightly repository URL.
func (f *FlatpakInstaller) GetGnomeNightlyURL() string {
	return "https://nightly.gnome.org/gnome-nightly.flatpakrepo"
}
