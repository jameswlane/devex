package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	flathubName     = "flathub"
	flathubRepoFile = "https://dl.flathub.org/repo/flathub.flatpakrepo"
	// flathubRepository is the Url in Flathub's .flatpakrepo file.
	flathubRepository = "https://dl.flathub.org/repo/"
)

// remote is a remote as `flatpak remote-list` shows it.
type remote struct {
	name    string
	url     string
	options []string
}

func (r remote) disabled() bool { return slices.Contains(r.options, "disabled") }

// filtered reports whether the remote hides part of its repository.
func (r remote) filtered() bool { return slices.Contains(r.options, "filtered") }

// unverified reports whether flatpak installs from the remote without checking
// signatures.
func (r remote) unverified() bool { return slices.Contains(r.options, "no-gpg-verify") }

// unlisted reports whether flatpak searches the remote only when it is named.
func (r remote) unlisted() bool { return slices.Contains(r.options, "no-enumerate") }

// parseRemotes reads `flatpak remote-list --columns=name,url,options`.
func parseRemotes(output string) []remote {
	var remotes []remote
	for _, line := range strings.Split(output, "\n") {
		name, rest, _ := strings.Cut(line, "\t")
		url, options, _ := strings.Cut(rest, "\t")
		if name = strings.TrimSpace(name); name != "" {
			remotes = append(remotes, remote{name: name, url: strings.TrimSpace(url), options: strings.Split(strings.TrimSpace(options), ",")})
		}
	}
	return remotes
}

// findRemote returns the remote with exactly this name.
func findRemote(remotes []remote, name string) (remote, bool) {
	index := slices.IndexFunc(remotes, func(r remote) bool { return r.name == name })
	if index < 0 {
		return remote{}, false
	}
	return remotes[index], true
}

// reuseRemote checks that a remote that is already there does the job of adding
// repoFile under its name. The name alone does not say where apps come from.
func reuseRemote(ctx context.Context, target installation, existing remote, repoFile string) (sdk.ResultStatus, error) {
	if repoFile != flathubRepoFile || !sameURL(existing.url, flathubRepository) {
		url, err := repositoryURL(ctx, existing.name, repoFile)
		if err != nil {
			return sdk.StatusFailed, fmt.Errorf("remote %s already exists in the %s installation, and its repository could not be compared with %s: %w", existing.name, target.name(), repoFile, err)
		}
		if !sameURL(existing.url, url) {
			return sdk.StatusFailed, fmt.Errorf("remote %s already exists in the %s installation with another URL: it uses %s, not %s. To replace it, run `flatpak remote-delete %s %s` first", existing.name, target.name(), existing.url, url, target, existing.name)
		}
	}
	if existing.disabled() {
		return sdk.StatusFailed, fmt.Errorf("remote %s already exists in the %s installation but is disabled. Enable it with `flatpak remote-modify %s --enable %s`", existing.name, target.name(), target, existing.name)
	}
	if !existing.filtered() {
		return sdk.StatusAlreadyInstalled, nil
	}
	// Some distributions ship a remote that hides most apps. For a remote that
	// exists, flatpak only replaces its filter with the one from the file.
	if err := target.change(ctx, "remote-add", "--if-not-exists", string(target), existing.name, repoFile); err != nil {
		return sdk.StatusFailed, fmt.Errorf("failed to update the filter of remote %s: %w", existing.name, err)
	}
	return sdk.StatusInstalled, nil
}

// signingKey returns the absolute path of the GPG key file the request names, or
// an error when there is nothing to read.
func signingKey(settings FlatpakSettings) (string, error) {
	if settings.GPGImport == "" {
		return "", nil
	}
	path, err := filepath.Abs(settings.GPGImport)
	if err != nil {
		return "", fmt.Errorf("failed to read the GPG key: %w", err)
	}
	key, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("failed to read the GPG key: %w", err)
	}
	if len(key) == 0 {
		return "", fmt.Errorf("the GPG key file %s is empty", path)
	}
	return path, nil
}

// verifyRemote makes flatpak check the signatures of a remote that exists, and
// adds the key to the ones it trusts.
func verifyRemote(ctx context.Context, target installation, name, keyFile string) error {
	if err := target.change(ctx, "remote-modify", string(target), "--gpg-verify", "--gpg-import="+keyFile, name); err != nil {
		return fmt.Errorf("failed to import the GPG key for remote %s: %w", name, err)
	}
	return nil
}

func sameURL(a, b string) bool {
	return strings.TrimRight(a, "/") == strings.TrimRight(b, "/")
}

// repositoryURL returns the URL flatpak stores for a remote added from a
// .flatpakrepo file. It adds the remote to a throwaway installation, so the
// file, its redirects and the host's proxy settings are handled by flatpak.
func repositoryURL(ctx context.Context, name, repoFile string) (string, error) {
	dir, err := os.MkdirTemp("", "devex-flatpak-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	var output []byte
	for _, args := range [][]string{
		{"remote-add", "--user", name, repoFile},
		{"remote-list", "--user", "--columns=url"},
	} {
		cmd := sdk.NewCommandContext(ctx, "flatpak", args...)
		cmd.Env = append(os.Environ(), "FLATPAK_USER_DIR="+dir)
		if output, err = cmd.Output(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && len(exit.Stderr) > 0 {
				return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
			}
			return "", err
		}
	}
	return strings.TrimSpace(string(output)), nil
}

var errAddFlathubArgs = errors.New("add-flathub takes no arguments; use remote-add <name> <url> to add another remote")

// handleAddFlathub adds the Flathub repository.
func (f *FlatpakInstaller) handleAddFlathub(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, errAddFlathubArgs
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

	remotes, err := chooser.remotesOf(ctx, target)
	if err != nil {
		return nil, err
	}
	if existing, exists := findRemote(remotes, flathubName); exists {
		status, err := reuseRemote(ctx, target, existing, flathubRepoFile)
		if err != nil {
			return nil, err
		}
		f.logger.Success("Flathub repository already configured")
		return []sdk.Result{{Item: flathubName, Status: status}}, nil
	}

	if err := target.change(ctx, "remote-add", string(target), flathubName, flathubRepoFile); err != nil {
		return nil, fmt.Errorf("failed to add Flathub repository: %w", err)
	}

	f.logger.Success("Flathub repository added successfully")
	return []sdk.Result{{
		Item:   flathubName,
		Status: sdk.StatusInstalled,
		Changes: []sdk.Change{{
			Kind:   "repository",
			Action: "added",
			Name:   flathubName,
		}},
	}}, nil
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
	keyFile, err := signingKey(settings)
	if err != nil {
		return nil, err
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

	target, existing, exists, err := newInstallationChooser(cc, settings).chooseForRemote(ctx, remoteOptions(items), remoteName)
	if err != nil {
		return nil, err
	}
	if exists {
		status, err := reuseRemote(ctx, target, existing, remoteURL)
		if err != nil {
			return nil, err
		}
		if keyFile != "" {
			err := verifyRemote(ctx, target, remoteName, keyFile)
			switch {
			case err != nil && existing.unverified():
				return nil, errors.Join(err, restoreUnverifiedRemote(ctx, target, remoteName))
			case err != nil:
				return nil, err
			case existing.unverified():
				status = sdk.StatusInstalled
			}
		}
		f.logger.Success("Remote %s is already configured", remoteName)
		return results(status), nil
	}
	if keyFile != "" {
		err = addVerifiedRemote(ctx, target, remoteName, remoteURL, keyFile)
	} else {
		err = target.change(ctx, "remote-add", string(target), remoteName, remoteURL)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to add remote %s: %w", remoteName, err)
	}

	f.logger.Success("Successfully added remote: %s", remoteName)
	return results(sdk.StatusInstalled), nil
}

// takeBack undoes a change to a remote, also when the request was cancelled in
// between.
func takeBack(ctx context.Context, target installation, args ...string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return target.change(ctx, args...)
}

// addVerifiedRemote adds a remote that trusts only the given key, whatever key
// the .flatpakrepo file has. The remote stays disabled until flatpak checks its
// signatures, so nothing can be installed from it before.
func addVerifiedRemote(ctx context.Context, target installation, name, repoFile, keyFile string) error {
	err := target.change(ctx, "remote-add", string(target), "--disable", "--gpg-import="+keyFile, name, repoFile)
	if err == nil {
		err = target.change(ctx, "remote-modify", string(target), "--enable", "--gpg-verify", name)
	}
	if err == nil {
		return nil
	}
	// Flatpak 1.14 keeps a remote whose key it refused, 1.18 does not.
	if remotes, listErr := target.remotes(context.WithoutCancel(ctx)); listErr == nil {
		if _, left := findRemote(remotes, name); !left {
			return err
		}
	}
	if dropErr := takeBack(ctx, target, "remote-delete", string(target), name); dropErr != nil {
		return errors.Join(err, fmt.Errorf("the incomplete remote %s could not be removed: %w", name, dropErr))
	}
	return err
}

// restoreUnverifiedRemote puts a remote back that had no verification before.
// Flatpak 1.14 turns verification on before it reads the key, so a refused key
// would leave a remote that nothing can be installed from.
func restoreUnverifiedRemote(ctx context.Context, target installation, name string) error {
	if err := takeBack(ctx, target, "remote-modify", string(target), "--no-gpg-verify", name); err != nil {
		return fmt.Errorf("remote %s may now verify signatures without a key, and could not be put back: %w", name, err)
	}
	return nil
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

	target, _, exists, err := newInstallationChooser(cc, settings).chooseForRemote(ctx, remoteOptions(items), remoteName)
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
func (f *FlatpakInstaller) handleRemoteList(ctx context.Context, cc *sdk.CommandContext, items []FlatpakItem, settings FlatpakSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("remote-list takes no arguments")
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
	return flathubRepoFile
}

// GetKDEAppsURL returns the KDE Apps repository URL.
func (f *FlatpakInstaller) GetKDEAppsURL() string {
	return "https://distribute.kde.org/kdeapps.flatpakrepo"
}

// GetGnomeNightlyURL returns the GNOME Nightly repository URL.
func (f *FlatpakInstaller) GetGnomeNightlyURL() string {
	return "https://nightly.gnome.org/gnome-nightly.flatpakrepo"
}
