package rpm

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ItemID keeps catalog IDs and package names intact but never reports URL credentials.
func ItemID(id string, packages []string, fallback ...string) string {
	if id == "" && len(packages) > 0 {
		id = packages[0]
	}
	for _, value := range fallback {
		if id != "" {
			break
		}
		id = value
	}
	return sdk.ShownOperand(id)
}

// RemovalMessage gives progress events and terminal output the same safe text.
func RemovalMessage(specs []string) string {
	return "Removing packages: " + shownList(specs)
}

// CommandError names the packages of a failed command. The item's own name is
// often the application's, and the command only returns its exit status.
func CommandError(command string, packages []string, err error) error {
	return fmt.Errorf("%s %s: %w", command, shownList(packages), err)
}

func shownList(specs []string) string {
	shown := make([]string, len(specs))
	for i, spec := range specs {
		shown[i] = sdk.ShownOperand(spec)
	}
	return strings.Join(shown, ", ")
}

// InstallItem separates package names used in database queries from the URL
// used to install one package. DNF and YUM normalize version relations first.
type InstallItem struct {
	ID           string
	Packages     []string
	URL          string
	Verification sdk.ArtifactVerification
	Options      map[string]any
}

func (i InstallItem) Sources() []string {
	if i.URL != "" {
		return []string{i.URL}
	}
	return i.Packages
}

// InstallPackages binds checks to each source before deduplicating a batch.
func InstallPackages[T interface{ RPMItem() InstallItem }](items []T) ([]string, Files, error) {
	files := Files{}
	seen := make(map[string]bool)
	var packages []string
	for _, raw := range items {
		item := raw.RPMItem()
		sources := item.Sources()
		if len(sources) == 0 {
			return nil, nil, errors.New("no packages specified")
		}
		if item.URL != "" {
			if len(item.Packages) > 1 {
				return nil, nil, errors.New("an RPM URL accepts at most one package name")
			}
			if !strings.Contains(item.URL, "://") {
				return nil, nil, errors.New("RPM downloads require an HTTPS URL")
			}
		}
		if err := files.Add(sources, item.Verification, item.Options); err != nil {
			return nil, nil, err
		}
		for _, pkg := range sources {
			if !seen[pkg] {
				packages = append(packages, pkg)
				seen[pkg] = true
			}
		}
	}
	if len(packages) == 0 {
		return nil, nil, errors.New("no packages specified")
	}
	return packages, files, nil
}

// Apply installs or upgrades a DNF or YUM batch after every file passes.
func Apply[T interface{ RPMItem() InstallItem }](ctx context.Context, cc *sdk.CommandContext, items []T, backend func() (string, error), command string) ([]sdk.Result, error) {
	packages, files, err := InstallPackages(items)
	if err != nil {
		return nil, err
	}
	defer files.Close()
	action, status := command, sdk.StatusPlanned
	if !cc.Options.DryRun {
		name, err := backend()
		if err != nil {
			return nil, err
		}
		if err := files.Prepare(ctx, sdk.FetchOptionsFrom(cc)); err != nil {
			return nil, err
		}
		paths := files.Paths(packages)
		if command == sdk.CommandInstall {
			action, status = "installed", sdk.StatusInstalled
			message := "Installing packages: " + strings.Join(paths, ", ")
			cc.Progress("", message, 50)
			fmt.Println(message)
		} else {
			action, status = "upgraded", sdk.StatusUpgraded
		}
		if err := sdk.ExecCommandWithContext(ctx, true, name, append([]string{command, "--assumeyes"}, paths...)...); err != nil {
			return nil, CommandError(command, packages, err)
		}
	}
	results := make([]sdk.Result, 0, len(items))
	for _, raw := range items {
		item := raw.RPMItem()
		results = append(results, sdk.Result{Item: item.ID, Status: status, Changes: files.Changes(item.Sources(), action)})
	}
	return results, nil
}
