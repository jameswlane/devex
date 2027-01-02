// Package main is the DevEx provider for files that vendors publish themselves:
// .dmg and .pkg files on macOS, .exe and .msi installers on Windows.
package main

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const pluginName = "package-manager-vendor"

var version = "dev" // Set by goreleaser

//go:embed metadata.yaml
var metadataYAML []byte

// installation is an application as this system knows it.
type installation struct {
	version string
	// manager is the package manager that installed the application, and removal
	// the command that removes it there. Both are empty for a vendor download.
	manager, removal string
	// product is the entry in the Installed apps list (Windows).
	product product
}

// errStillRunning says that an installer still uses its download.
var errStillRunning = errors.New("stopped waiting, but the installer can still be running")

// artifact is a download whose signature was checked. Close it after use.
type artifact struct {
	path    string
	version string // "" when the file doesn't say
	// checksum is the digest of the checked file, as "sha256:<hex>".
	checksum string
	// replaces is the installed application this one takes the place of.
	replaces *installation
	close    func()
}

// system is what macOS and Windows do differently.
type system interface {
	// find returns nil when the application is not installed.
	find(ctx context.Context, item VendorItem) (*installation, error)
	// scope is system when a change needs an administrator, with the reason.
	scope(item VendorItem, requested sdk.OperationScope) (scope sdk.OperationScope, reason string)
	// ready refuses a change that can't work now, before a download.
	ready(ctx context.Context, item VendorItem, found *installation, scope sdk.OperationScope) error
	// signedBy says which signature a download must have.
	signedBy(item VendorItem) string
	// open checks who signed a download, which must still have checksum.
	open(ctx context.Context, item VendorItem, file, checksum string) (*artifact, error)
	install(ctx context.Context, item VendorItem, file *artifact, scope sdk.OperationScope) (restart bool, err error)
	uninstall(ctx context.Context, item VendorItem, found *installation, scope sdk.OperationScope) (restart bool, err error)
}

type vendorPlugin struct {
	*sdk.Provider[VendorItem, VendorSettings]
	goos string
	host system // nil on other systems
	// settle is how long an application can stay after its uninstaller ended.
	settle time.Duration
}

func newPlugin(goos string, host system) *vendorPlugin {
	p := &vendorPlugin{goos: goos, host: host, settle: 30 * time.Second, Provider: sdk.NewProvider[VendorItem, VendorSettings](sdk.PluginInfo{
		Catalog:      sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:   sdk.APIVersion,
		Name:         pluginName,
		Version:      version,
		Description:  "Install macOS and Windows applications from the vendor's own verified download",
		Author:       "DevEx Team",
		Repository:   "https://github.com/jameswlane/devex",
		Tags:         []string{"package-manager", "vendor", "macos", "windows"},
		Provides:     []string{"vendor"},
		Roles:        []string{"desktop-apps"},
		Schemas:      []string{"item", "settings"},
		Capabilities: []string{sdk.CapabilityDownloadsArtifacts},
		Commands: []sdk.PluginCommand{
			{Name: sdk.CommandEnsureInstalled, Description: "Install applications that are missing", Usage: "Check the publisher signature and configured checksums or OpenPGP signature before installation"},
			{Name: sdk.CommandInstall, Description: "Install applications from the vendor's own file", Usage: "Check the publisher signature and configured checksums or OpenPGP signature before installation"},
			{Name: sdk.CommandUpgrade, Description: "Upgrade applications this plugin installed", Usage: "Install the vendor's file again when it holds a newer version"},
			{Name: sdk.CommandUninstall, Description: "Remove applications", Usage: "Remove the application or run the vendor's uninstaller"},
			{Name: sdk.CommandIsInstalled, Description: "Check whether applications are installed", Usage: "Report installed or not_installed for every application"},
		},
	})}
	p.Handle(sdk.CommandEnsureInstalled, each(p.install))
	p.Handle(sdk.CommandInstall, each(p.install))
	p.Handle(sdk.CommandUpgrade, each(p.upgrade))
	p.Handle(sdk.CommandUninstall, each(p.uninstall))
	p.Handle(sdk.CommandIsInstalled, each(p.isInstalled))
	p.HandleDescribe(p.describe)
	return p
}

// NewPlugin returns the plugin for this computer.
func NewPlugin() sdk.RequestHandler {
	switch runtime.GOOS {
	case "darwin":
		return newPlugin(runtime.GOOS, newMacOS())
	case "windows":
		return newPlugin(runtime.GOOS, newWindows())
	}
	return newPlugin(runtime.GOOS, nil)
}

func main() { sdk.Serve(NewPlugin()) }

// ExecuteRequest runs a request as the user who ran sudo, who then owns the
// application and can update it. Steps that need an administrator ask.
func (p *vendorPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emit); handled || err != nil {
		return results, err
	}
	return p.Provider.ExecuteRequest(ctx, req, emit)
}

// each runs handle for every item. One that fails does not stop the others.
func each(handle func(context.Context, *sdk.CommandContext, VendorItem) (sdk.Result, error)) sdk.CommandHandler[VendorItem, VendorSettings] {
	return func(ctx context.Context, cc *sdk.CommandContext, items []VendorItem, _ VendorSettings) ([]sdk.Result, error) {
		if len(items) == 0 {
			return nil, errors.New("no applications specified")
		}
		results := make([]sdk.Result, 0, len(items))
		var failures []error
		for _, item := range items {
			if err := ctx.Err(); err != nil {
				return results, errors.Join(append(failures, err)...)
			}
			result, err := handle(ctx, cc, item)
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

// find validates item and looks it up on this computer.
func (p *vendorPlugin) find(ctx context.Context, item VendorItem) (*installation, error) {
	if p.host == nil {
		return nil, errors.New("vendor downloads are for macOS and Windows")
	}
	if err := item.validate(p.goos); err != nil {
		return nil, err
	}
	return p.host.find(ctx, item)
}

func (p *vendorPlugin) isInstalled(ctx context.Context, _ *sdk.CommandContext, item VendorItem) (sdk.Result, error) {
	found, err := p.find(ctx, item)
	if found == nil || err != nil {
		return sdk.Result{Status: sdk.StatusNotInstalled}, err
	}
	return sdk.Result{Status: sdk.StatusInstalled, Version: found.version}, nil
}

func (p *vendorPlugin) install(ctx context.Context, cc *sdk.CommandContext, item VendorItem) (sdk.Result, error) {
	found, err := p.find(ctx, item)
	if err != nil {
		return sdk.Result{}, err
	}
	if found != nil {
		return sdk.Result{Status: sdk.StatusAlreadyInstalled, Version: found.version}, nil
	}
	return p.fetch(ctx, cc, item, nil)
}

// upgrade only touches an application this plugin installed. An application
// from elsewhere keeps the channel it came from.
func (p *vendorPlugin) upgrade(ctx context.Context, cc *sdk.CommandContext, item VendorItem) (sdk.Result, error) {
	found, err := p.find(ctx, item)
	if found == nil || err != nil {
		return sdk.Result{Status: sdk.StatusNotInstalled}, err
	}
	if reason, err := leftAlone(item, found); reason != "" || err != nil {
		cc.Progress(item.id(), reason, 0)
		return sdk.Result{Status: sdk.StatusSkipped, Version: found.version}, err
	}
	kept := sdk.Result{Status: sdk.StatusAlreadyInstalled, Version: found.version}
	verification, err := sdk.VerificationFromOptions(item.Verification, item.Options)
	if err != nil {
		return sdk.Result{}, err
	}
	if cc.Options.DryRun {
		return p.fetch(ctx, cc, item, found)
	}
	pin, err := sdk.LatestPin(ctx, item.URL, verification, sdk.FetchOptionsFrom(cc))
	if err != nil {
		return sdk.Result{}, fmt.Errorf("look for a new version of %s: %w", item.name(), err)
	}
	// A signature's address says nothing about what it signs today.
	if pin.SHA256 != "" || pin.Checksum != "" {
		decision, err := sdk.DecideArtifactUpgrade(pluginName, item.record(), pin, true)
		if err != nil {
			return sdk.Result{}, err
		}
		if decision == sdk.UpgradeSkip && !olderThanRecord(item, found) {
			return kept, nil
		}
	}
	return p.fetch(ctx, cc, item, found)
}

// olderThanRecord reports whether somebody put an older version in the place of
// the one that DevEx installed.
func olderThanRecord(item VendorItem, found *installation) bool {
	recorded, _, err := sdk.InstalledArtifactPin(pluginName, item.record())
	order, known := compareVersions(found.version, recorded.Version)
	return err == nil && recorded.Version != "" && known && order < 0
}

// foreignCopy says that an uninstall removes a copy DevEx did not install, or
// returns "".
func foreignCopy(item VendorItem, found *installation) string {
	if left, err := leftAlone(item, found); err != nil || left == "" {
		return ""
	}
	return fmt.Sprintf("DevEx did not install %s. This removes the copy that is there.", item.name())
}

// leftAlone says why upgrade doesn't change an application, or returns "".
func leftAlone(item VendorItem, found *installation) (string, error) {
	if found.manager != "" {
		return fmt.Sprintf("%s was installed with %s, which also upgrades it.", item.name(), found.manager), nil
	}
	_, recorded, err := sdk.InstalledArtifactPin(pluginName, item.record())
	if recorded || err != nil {
		return "", err
	}
	return fmt.Sprintf("DevEx did not install %s from its vendor's download, so it leaves the update to the application.", item.name()), nil
}

// fetch downloads, checks and installs item. found is the version it replaces.
func (p *vendorPlugin) fetch(ctx context.Context, cc *sdk.CommandContext, item VendorItem, found *installation) (sdk.Result, error) {
	scope, _ := p.host.scope(item, sdk.OperationScope(cc.Options.Scope))
	verification, err := sdk.VerificationFromOptions(item.Verification, item.Options)
	if err != nil {
		return sdk.Result{}, err
	}
	if cc.Options.DryRun {
		if err := accountTaken(item); err != nil {
			return sdk.Result{}, err
		}
		return sdk.Result{Status: sdk.StatusPlanned, Changes: change(item, "install", "", map[string]any{"verification": verification.Checks(p.host.signedBy(item))})}, nil
	}
	if err := p.host.ready(ctx, item, found, scope); err != nil {
		return sdk.Result{}, err
	}
	dir, err := os.MkdirTemp("", "devex-vendor-")
	if err != nil {
		return sdk.Result{}, err
	}
	keep := false
	defer func() {
		if keep {
			fmt.Fprintf(os.Stderr, "Delete %s yourself when the installer for %s has ended.\n", dir, item.name())
			return
		}
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: delete the download for %s yourself when its installer has ended: %s\n", item.name(), dir)
		}
	}()
	path := filepath.Join(dir, "download"+item.kind())
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		return sdk.Result{}, err
	}
	// The checksum is taken before the SDK checks a signature beside the file, so
	// a change after that check is noticed.
	var checksum string
	var file *artifact
	verified, err := sdk.FetchCheckedArtifact(ctx, item.URL, path, verification, sdk.FetchOptionsFrom(cc), func(ctx context.Context, source, destination string) error {
		err := downloadTo(cc, item.id())(ctx, source, destination)
		if err == nil {
			checksum, err = checksumOf(destination, "")
		}
		return err
	}, func(result sdk.VerificationResult) error {
		cc.Progress(item.id(), fmt.Sprintf("Checking that %s has %s (a large application takes a few minutes)", item.name(), p.host.signedBy(item)), 0)
		var openErr error
		file, openErr = p.host.open(ctx, item, path, cmp.Or(result.Checksum, checksum))
		return openErr
	})
	if file != nil {
		defer file.close()
	}
	if ctx.Err() != nil {
		return sdk.Result{}, fmt.Errorf("stopped during the download for %s, so nothing was changed: %w", item.name(), ctx.Err())
	}
	if err != nil {
		return sdk.Result{}, fmt.Errorf("nothing was installed: the download for %s failed: %w", item.name(), err)
	}

	// A download takes minutes, in which the application can start, update
	// itself or arrive from elsewhere.
	now, err := p.host.find(ctx, item)
	if err != nil {
		return sdk.Result{}, err
	}
	switch {
	case found == nil && now != nil:
		return sdk.Result{Status: sdk.StatusAlreadyInstalled, Version: now.version}, nil
	case found != nil && now == nil:
		return sdk.Result{}, fmt.Errorf("%s was removed during the download, so DevEx changed nothing", item.name())
	case now != nil && now.manager != "":
		return sdk.Result{}, fmt.Errorf("%s now belongs to %s, so DevEx changed nothing", item.name(), now.manager)
	}
	if now != nil {
		if reason, err := leftAlone(item, now); reason != "" || err != nil {
			cc.Progress(item.id(), reason, 0)
			status := sdk.StatusAlreadyInstalled
			if found != nil { // an upgrade that changes nothing
				status = sdk.StatusSkipped
			}
			return sdk.Result{Status: status, Version: now.version}, err
		}
	}
	found = now
	if err := p.host.ready(ctx, item, found, scope); err != nil {
		return sdk.Result{}, err
	}

	pin := sdk.InstalledPin(item.URL, verification, verified)
	if found != nil {
		if reason, known := notNewer(item, file, found); reason != "" {
			cc.Progress(item.id(), reason, 0)
			if !known {
				return sdk.Result{Status: sdk.StatusSkipped, Version: found.version}, nil
			}
			pin.Version = found.version
			record(item, pin)
			return sdk.Result{Status: sdk.StatusAlreadyInstalled, Version: found.version}, nil
		}
	}
	installing := strings.TrimSpace("Installing " + item.name() + " " + file.version)
	if found != nil && found.version != "" {
		installing += " in place of " + found.version
	}
	cc.Progress(item.id(), installing, 0)
	file.replaces = found
	restart, err := p.host.install(ctx, item, file, scope)
	if err != nil {
		keep = errors.Is(err, errStillRunning)
		return sdk.Result{}, fmt.Errorf("install %s: %w", item.name(), err)
	}
	noteRestart(item, restart)
	if now, err = p.host.find(ctx, item); err != nil {
		return sdk.Result{}, err
	}
	if now == nil {
		if !restart {
			return sdk.Result{}, fmt.Errorf("the installer for %s reported success, but the application is not there", item.name())
		}
		now = &installation{version: file.version}
	}
	if found != nil && !restart {
		if order, known := compareVersions(now.version, found.version); known && order <= 0 {
			return sdk.Result{}, fmt.Errorf("the installer for %s reported success, but version %s is still there", item.name(), now.version)
		}
	}
	if got := now.product.scope; got != "" && got != scope {
		fmt.Fprintf(os.Stderr, "Warning: the installer for %s used scope %s, not %s; set scope: %s on its catalog entry\n", item.name(), got, scope, got)
	}
	if !restart { // until then Windows can list the old version
		pin.Version = now.version
	}
	record(item, pin)
	result := sdk.Result{Status: sdk.StatusInstalled, Version: now.version, Changes: change(item, "installed", now.version, verified.Detail())}
	if found != nil {
		result.Status, result.Changes[0].Action = sdk.StatusUpgraded, "upgraded"
	}
	return withRestart(result, restart), nil
}

// notNewer says why a download doesn't replace the installed version, or
// returns "". An application that updated itself is never taken back. known is
// false when the versions have no order.
func notNewer(item VendorItem, file *artifact, found *installation) (reason string, known bool) {
	order, known := compareVersions(file.version, found.version)
	switch {
	case known && order <= 0:
		return fmt.Sprintf("%s %s is already up to date.", item.name(), found.version), known
	case !known:
		return fmt.Sprintf("DevEx can't tell whether the download (version %q) is newer than %s %q, so it changed nothing.", file.version, item.name(), found.version), known
	}
	return "", known
}

// record remembers which download an application came from, so that an upgrade
// can tell when the vendor publishes another one.
func record(item VendorItem, pin sdk.ArtifactPin) {
	if err := sdk.RecordArtifactPin(pluginName, item.record(), pin); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: DevEx could not save which download %s came from, so it won't upgrade it: %v\n", item.name(), err)
	}
}

func (p *vendorPlugin) uninstall(ctx context.Context, cc *sdk.CommandContext, item VendorItem) (sdk.Result, error) {
	found, err := p.find(ctx, item)
	if err != nil {
		return sdk.Result{}, err
	}
	if found == nil {
		return sdk.Result{Status: sdk.StatusNotInstalled}, nil
	}
	if found.manager != "" {
		return sdk.Result{}, fmt.Errorf("%s was installed with %s; remove it with: %s", item.name(), found.manager, found.removal)
	}
	if err := item.removable(); err != nil {
		return sdk.Result{}, err
	}
	if foreign := foreignCopy(item, found); foreign != "" {
		cc.Progress(item.id(), foreign, 0)
	}
	if cc.Options.DryRun {
		return sdk.Result{Status: sdk.StatusPlanned, Changes: change(item, "remove", found.version, nil)}, nil
	}
	scope, _ := p.host.scope(item, sdk.OperationScope(cc.Options.Scope))
	if err := p.host.ready(ctx, item, found, scope); err != nil {
		return sdk.Result{}, err
	}
	restart, err := p.host.uninstall(ctx, item, found, scope)
	if err != nil {
		return sdk.Result{}, fmt.Errorf("remove %s: %w", item.name(), err)
	}
	noteRestart(item, restart)
	left, err := p.host.find(ctx, item)
	// Many uninstallers start a copy of themselves, which does the work.
	for deadline := time.Now().Add(p.settle); left != nil && err == nil && !restart && time.Now().Before(deadline) && ctx.Err() == nil; {
		time.Sleep(min(p.settle, 500*time.Millisecond))
		left, err = p.host.find(ctx, item)
	}
	if err != nil {
		return sdk.Result{}, err
	}
	if left != nil && !restart {
		return sdk.Result{}, fmt.Errorf("the uninstaller for %s reported success, but the application is still there", item.name())
	}
	if err := sdk.ForgetArtifactPin(pluginName, item.record()); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: DevEx could not remove its record of %s: %v\n", item.name(), err)
	}
	return withRestart(sdk.Result{Status: sdk.StatusRemoved, Changes: change(item, "removed", found.version, nil)}, restart), nil
}

func change(item VendorItem, action, version string, detail map[string]any) []sdk.Change {
	return []sdk.Change{{Kind: "package", Action: action, Name: item.name(), Version: version, Detail: detail}}
}

// noteRestart comes right after the installer, so no later error hides it.
func noteRestart(item VendorItem, restart bool) {
	if restart {
		fmt.Fprintf(os.Stderr, "Notice: Restart Windows to finish with %s. DevEx does not restart it for you.\n", item.name())
	}
}

func withRestart(result sdk.Result, restart bool) sdk.Result {
	if restart {
		result.Data = []byte(`{"restart_required":true}`)
	}
	return result
}

// describe reports what a command would change, without a download.
func (p *vendorPlugin) describe(ctx context.Context, cc *sdk.CommandContext, command string, items []VendorItem, _ VendorSettings) (sdk.Description, error) {
	changes := sdk.NewChanges(true)
	for _, item := range items {
		found, err := p.find(ctx, item)
		if err != nil {
			return sdk.Description{}, err
		}
		scope, reason := p.host.scope(item, sdk.OperationScope(cc.Options.Scope))
		detail := "install from the vendor's download"
		switch command {
		case sdk.CommandInstall, sdk.CommandEnsureInstalled:
			if found != nil {
				continue
			}
		case sdk.CommandUpgrade:
			if found == nil {
				continue
			}
			if left, err := leftAlone(item, found); left != "" || err != nil {
				if err != nil {
					return sdk.Description{}, err
				}
				changes.Note(left)
				continue
			}
			detail = "upgrade from the vendor's download"
		case sdk.CommandUninstall:
			if found == nil {
				continue
			}
			if found.manager != "" {
				return sdk.Description{}, fmt.Errorf("%s was installed with %s; remove it with: %s", item.name(), found.manager, found.removal)
			}
			if err := item.removable(); err != nil {
				return sdk.Description{}, err
			}
			if foreign := foreignCopy(item, found); foreign != "" {
				changes.Note(foreign)
			}
			detail = "remove"
		default:
			return sdk.Description{}, sdk.ErrDescribeUnsupported
		}
		if command != sdk.CommandUninstall {
			if err := accountTaken(item); err != nil {
				return sdk.Description{}, err
			}
			verification, err := sdk.VerificationFromOptions(item.Verification, item.Options)
			if err != nil {
				return sdk.Description{}, err
			}
			changes.Download(sdk.PlannedDownload{URL: item.URL, Verification: verification, Detail: "must have " + p.host.signedBy(item)})
		}
		if scope == sdk.ScopeSystem {
			changes.Note(fmt.Sprintf("%s needs administrator rights: %s.", item.name(), reason))
		}
		if p.goos == "windows" {
			changes.Note(windowsPreview(item, command, found, scope))
			if scope == sdk.ScopeSystem && !sdk.NewPrivilegeResolver().Elevated {
				changes.Note("In an interactive terminal Windows will prompt for administrator rights. An unattended run needs an administrator terminal.")
			}
		}
		_ = changes.Do(sdk.PlannedAction{Kind: sdk.ActionPackage, Target: item.name(), Scope: scope, Detail: detail}, nil)
	}
	return changes.Description(pluginName, command, nil), nil
}
