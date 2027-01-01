package commands

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// describeInstallTimeout bounds how long a dry run waits for one plugin.
const describeInstallTimeout = 30 * time.Second

// errOwnInstall marks an app that DevEx installs with its own script or hooks.
var errOwnInstall = errors.New("no plugin installs this application")

// installDescriber asks each app's plugin what installing it changes here.
type installDescriber struct {
	plugins *bootstrap.PreviewPlugins
	// settings are the run's plugin settings, whose secrets are redacted.
	settings map[string]map[string]any
	// listed holds the changes an earlier app already makes, such as the line
	// that activates mise for every mise tool.
	listed map[sdk.PlannedAction]bool
	// checked holds the lines about download checks that an earlier app already
	// shows, such as the signature of mise's installer for every mise tool.
	checked map[string]bool
}

// newInstallDescriber returns a describer that may fetch a missing plugin into
// DevEx's cache when fetch is set.
func newInstallDescriber(fetch bool, settings map[string]map[string]any) *installDescriber {
	plugins, err := bootstrap.NewPreviewPlugins(fetch)
	if err != nil {
		log.Debug("Plugins can't describe this dry run", "error", err)
	}
	return &installDescriber{plugins: plugins, settings: settings, listed: map[sdk.PlannedAction]bool{}, checked: map[string]bool{}}
}

// prepare finds the plugins that install apps, all at once.
func (d *installDescriber) prepare(ctx context.Context, apps []types.CrossPlatformApp) {
	if d.plugins == nil {
		return
	}
	needs := map[string][]string{}
	for _, app := range apps {
		// Building the request names the plugin. An app it can't be built for
		// is reported when that app is described.
		_, _, _ = installers.InstallRequest(app, func(name, minVersion string) (sdk.PluginMetadata, error) {
			needs[name] = append(needs[name], minVersion)
			return sdk.PluginMetadata{}, nil
		})
	}
	d.plugins.Prepare(ctx, needs)
}

// installChanges is what installing one app changes.
type installChanges struct {
	// system is whether any change is system-wide, listed below or not.
	system bool
	// actions are the changes no earlier app in the plan already makes, with
	// sensitive values redacted.
	actions []sdk.PlannedAction
	// sideLines describe the actions beside the app itself, and the checksum
	// files and signatures its downloads are checked against.
	sideLines []string
	// checksumFiles and signatures are the addresses of those files.
	checksumFiles []string
	signatures    []string
	plugin        sdk.PluginInfo
}

// describe returns the changes that installing app makes. The plugin is set
// even when it can't describe them.
func (d *installDescriber) describe(ctx context.Context, app types.CrossPlatformApp) (installChanges, error) {
	var changes installChanges
	if app.SelectedOption().Provider == types.InstallMethodConfig {
		return changes, nil // the preview lists its files and hooks
	}
	if d.plugins == nil {
		return changes, bootstrap.ErrPluginNotInstalled
	}
	plugin, req, err := installers.InstallRequest(app, func(name, minVersion string) (sdk.PluginMetadata, error) {
		metadata, err := d.plugins.Metadata(name, minVersion)
		changes.plugin = metadata.PluginInfo
		return metadata, err
	})
	if err == nil && plugin == "" {
		err = errOwnInstall
		if opt := app.SelectedOption(); opt.Provider != "script" && !opt.IsHookDrivenCurlpipe() {
			// The provider isn't known here, as offline before the first install.
			err = bootstrap.ErrPluginNotInstalled
		}
	}
	if err != nil {
		return changes, err
	}
	ctx, cancel := context.WithTimeout(ctx, describeInstallTimeout)
	defer cancel()
	var description sdk.Description
	if app.SelectedOption().IsVisualStudio() {
		description, err = installers.DescribeVisualStudio(ctx, d.plugins.Source(plugin), req)
	} else {
		description, err = d.plugins.Describe(ctx, plugin, req)
	}
	if err != nil {
		if app.SelectedOption().IsVisualStudio() {
			changes.sideLines = []string{terminalText(err.Error())}
		}
		log.Debug("A plugin did not describe its install", "app", app.Name, "plugin", plugin, "error", err)
		return changes, err
	}
	installsForUser := slices.ContainsFunc(description.Actions, func(action sdk.PlannedAction) bool {
		return action.Kind == sdk.ActionPackage && action.Scope == sdk.ScopeUser
	})
	redact := state.AuditRedactor(struct {
		Option  types.InstallOption
		Plugins map[string]map[string]any
	}{app.SelectedOption(), d.settings})
	if app.SelectedOption().IsVisualStudio() {
		for _, note := range description.Notes {
			changes.sideLines = append(changes.sideLines, terminalText(redact(note)))
		}
	}
	showCheck := func(line string) {
		if !d.checked[line] {
			d.checked[line] = true
			changes.sideLines = append(changes.sideLines, line)
		}
	}
	for _, download := range description.Downloads {
		if checksums := download.Verification.ChecksumURL; checksums != "" {
			checksums = shownURL(checksums, redact)
			changes.checksumFiles = append(changes.checksumFiles, checksums)
			showCheck("Would check " + shownURL(download.URL, redact) + " against checksum file " + checksums)
		}
		if signature := download.Verification.SignatureURL; signature != "" {
			signature = shownURL(signature, redact)
			changes.signatures = append(changes.signatures, signature)
			line := "Would check " + shownURL(download.URL, redact) + " against signature " + signature
			if key := download.Verification.Fingerprint; key != "" {
				line += " from key " + terminalText(key)
			}
			showCheck(line)
		}
	}
	for _, action := range description.Actions {
		changes.system = changes.system || action.Scope == sdk.ScopeSystem
		if d.listed[action] {
			continue
		}
		d.listed[action] = true
		action.Target, action.Detail = redact(action.Target), redact(action.Detail)
		changes.actions = append(changes.actions, action)
		if line := sideChangeLine(action, installsForUser); line != "" {
			changes.sideLines = append(changes.sideLines, line)
		}
	}
	return changes, nil
}

// undescribedNote ends the scope detail of an app whose changes are unknown.
func undescribedNote(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errOwnInstall):
		return "; what its script changes is unknown"
	default:
		return "; its plugin can't describe its work"
	}
}

// startupFiles are the shell startup files an install can add lines to.
var startupFiles = []string{
	".bashrc", ".bash_profile", ".bash_login", ".profile",
	".zshrc", ".zprofile", ".zshenv", "config.fish",
}

// sideChangeLine describes a change an install makes beside the app itself: a
// line in a shell startup file, or a system package when the plugin installs
// the app for the user. It returns "" for any other change.
func sideChangeLine(change sdk.PlannedAction, installsForUser bool) string {
	target, detail := terminalText(change.Target), terminalText(change.Detail)
	switch {
	case change.Kind == sdk.ActionPackage && change.Scope == sdk.ScopeSystem && installsForUser:
		if strings.HasPrefix(detail, "install ") {
			return "Would " + detail + ": " + target
		}
		return "Would install " + target + " (scope: system)"
	case change.Kind == sdk.ActionFile && slices.Contains(startupFiles, filepath.Base(change.Target)):
		if strings.HasPrefix(detail, "append ") {
			return "Would " + detail + " to " + target
		}
		return "Would change " + target
	}
	return ""
}

// shownURL returns address without its user, query and fragment, which can carry
// credentials, and with the known secrets in its path redacted.
func shownURL(address string, redact func(string) string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return redact(address)
	}
	return terminalText(parsed.Scheme + "://" + parsed.Host + redact(parsed.EscapedPath()))
}

// terminalText keeps text from a plugin on one line, without escape sequences.
func terminalText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}
