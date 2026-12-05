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

	scopeFlag := "--system"
	useSudo := true
	if (cc != nil && cc.Options.Scope == "user") || settings.User {
		scopeFlag = "--user"
		useSudo = false
	}

	if cc != nil && cc.Options.DryRun {
		return []sdk.Result{{Item: "flathub", Status: sdk.StatusPlanned}}, nil
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}

	f.logger.Printf("Adding Flathub repository...\n")

	output, err := sdk.ExecCommandOutputWithContext(ctx, "flatpak", "remote-list", scopeFlag, "--columns=name")
	if err != nil {
		f.logger.Warning("Failed to check existing remotes: %v", err)
	} else if hasRemoteName(output, "flathub") {
		f.logger.Success("Flathub repository already configured")
		return []sdk.Result{{Item: "flathub", Status: sdk.StatusAlreadyInstalled}}, nil
	}

	flathubURL := "https://dl.flathub.org/repo/flathub.flatpakrepo"
	installArgs := []string{"remote-add", "--if-not-exists", scopeFlag, "flathub", flathubURL}

	if err := sdk.ExecCommandWithContext(ctx, useSudo, "flatpak", installArgs...); err != nil {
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

	systemWide := settings.System || (cc != nil && cc.Options.Scope == "system")
	addArgs := []string{"remote-add", "--if-not-exists", remoteName, remoteURL}
	if systemWide {
		addArgs = []string{"remote-add", "--if-not-exists", "--system", remoteName, remoteURL}
	}

	if err := sdk.ExecCommandWithContext(ctx, systemWide, "flatpak", addArgs...); err != nil {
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

	if exists, err := f.remoteExists(ctx, remoteName); err != nil {
		f.logger.Warning("Failed to check if remote exists: %v", err)
	} else if !exists {
		f.logger.Printf("Remote %s does not exist, skipping\n", remoteName)
		return []sdk.Result{{Item: resultItem, Status: sdk.StatusNotInstalled}}, nil
	}

	if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", "remote-delete", remoteName); err != nil {
		return nil, fmt.Errorf("failed to remove remote %s: %w", remoteName, err)
	}

	f.logger.Success("Successfully removed remote: %s", remoteName)
	return []sdk.Result{{Item: resultItem, Status: sdk.StatusRemoved}}, nil
}

// handleRemoteList lists configured remotes.
func (f *FlatpakInstaller) handleRemoteList(ctx context.Context, _ *sdk.CommandContext, _ []FlatpakItem, _ FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := f.checkAvailable(); err != nil {
		return nil, err
	}
	f.logger.Println("Configured Flatpak remotes:")
	if err := sdk.ExecCommandWithContext(ctx, false, "flatpak", "remote-list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "flatpak", Status: sdk.StatusInstalled}}, nil
}

// remoteExists checks if a remote repository exists.
func (f *FlatpakInstaller) remoteExists(ctx context.Context, remoteName string) (bool, error) {
	output, err := sdk.ExecCommandOutputWithContext(ctx, "flatpak", "remote-list")
	if err != nil {
		return false, err
	}
	lines := strings.Split(output, "\n")
	for _, line := range lines {
		if strings.Contains(line, remoteName) {
			return true, nil
		}
	}
	return false, nil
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
