package commands

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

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
	// switching holds the apps that remove another channel first.
	switching map[string]bool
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
	installpreview.Prepare(ctx, d.plugins, apps)
}

// installChanges is what installing one app changes.
type installChanges struct {
	partial bool
	// system is whether any change is system-wide, listed below or not.
	system bool
	// scope is where a vendor download installs: its plugin finds out whether
	// this account needs an administrator, so its manifest can't say it.
	scope sdk.OperationScope
	// actions are the changes no earlier app in the plan already makes, with
	// sensitive values redacted.
	actions []sdk.PlannedAction
	// sideLines describe the actions beside the app itself, and the checksum
	// files and signatures its downloads are checked against.
	sideLines []string
	// notes are what the plugin says about the install, such as why it needs
	// administrator rights.
	notes []string
	// downloads are the files of a vendor download, and who must have signed them.
	downloads []string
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
	description, plugin, err := installpreview.Describe(ctx, d.plugins, app, d.settings, d.switching[app.Name])
	changes.partial = description.Partial
	changes.plugin = plugin
	changes.notes = dockerdesktop.InstallNotes(app)
	changes.sideLines = slices.Clone(changes.notes)
	if err != nil {
		if app.SelectedOption().IsVisualStudio() && refusedReason(err) == "" && !errors.Is(err, installpreview.ErrTimeout) {
			changes.sideLines = []string{terminalText(err.Error())}
		}
		log.Debug("A plugin did not describe its install", "app", app.Name, "plugin", plugin.Name, "error", err)
		return changes, err
	}
	installsForUser := slices.ContainsFunc(description.Actions, func(action sdk.PlannedAction) bool {
		return action.Kind == sdk.ActionPackage && action.Scope == sdk.ScopeUser
	})
	redact := installpreview.Redactor(app.SelectedOption(), d.settings)
	if opt := app.SelectedOption(); opt.IsVisualStudio() || opt.StatesItsChanges() {
		for _, note := range description.Notes {
			note = terminalText(redact(note))
			changes.notes = append(changes.notes, note)
			changes.sideLines = append(changes.sideLines, note)
		}
	}
	showCheck := func(line string) {
		if !d.checked[line] {
			d.checked[line] = true
			changes.sideLines = append(changes.sideLines, line)
		}
	}
	for _, download := range description.Downloads {
		if app.SelectedOption().Provider == types.InstallMethodVendor {
			line := shownURL(download.URL, redact)
			if download.Detail != "" {
				line += ", which " + terminalText(redact(download.Detail))
			}
			changes.downloads = append(changes.downloads, line)
			changes.sideLines = append(changes.sideLines, "Would download "+line)
		}
		if download.Verification.SHA256 != "" && app.SelectedOption().Provider == types.InstallMethodVendor {
			showCheck("Would check the SHA256 of " + shownURL(download.URL, redact))
		}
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
	actions, refusal := moduleRefusal(description, redact)
	for _, action := range actions {
		if app.SelectedOption().StatesItsChanges() && (changes.scope == "" || action.Scope == sdk.ScopeSystem) {
			changes.scope = action.Scope
		}
		changes.system = changes.system || action.Scope == sdk.ScopeSystem
		if d.listed[action] {
			continue
		}
		d.listed[action] = true
		if isSourceURL(action) {
			action.Target = shownURL(action.Target, redact) // redact would hide the whole address
		} else {
			action.Target = redact(action.Target)
		}
		action.Detail = redact(action.Detail)
		changes.actions = append(changes.actions, action)
		line := sideChangeLine(description.Command, action, installsForUser)
		if app.SelectedOption().Provider == types.InstallMethodWindowsFeature {
			line = "Would " + terminalText(action.Detail) + ": " + terminalText(action.Target)
		}
		if line != "" {
			changes.sideLines = append(changes.sideLines, line)
		}
	}
	return changes, refusal
}

// moduleRefusal returns the changes a description makes, and the error of the
// PowerShell modules among them that would fail. The others still change.
func moduleRefusal(description sdk.Description, redact func(string) string) ([]sdk.PlannedAction, error) {
	if description.Command != powerShellModulesCommand {
		return description.Actions, nil
	}
	var actions []sdk.PlannedAction
	var reasons []string
	for _, action := range description.Actions {
		if reason, ok := strings.CutPrefix(action.Detail, "fail: "); ok {
			reasons = append(reasons, terminalText(redact(reason)))
		} else {
			actions = append(actions, action)
		}
	}
	if len(reasons) == 0 {
		return actions, nil
	}
	return actions, &installpreview.RefusedError{Reason: strings.Join(reasons, "; ")}
}

// refusedReason returns why an app's plugin refuses to install it, or "" when
// err doesn't say that it does.
func refusedReason(err error) string {
	var refused *installpreview.RefusedError
	if errors.As(err, &refused) {
		return refused.Reason
	}
	return ""
}

// undescribedNote ends the scope detail of an app whose changes are unknown.
func undescribedNote(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, installpreview.ErrTimeout):
		return "; " + installpreview.TimeoutNote(installpreview.Timeout)
	case errors.Is(err, installpreview.ErrOwnInstall):
		return "; what its script changes is unknown"
	default:
		return "; its plugin can't describe its work"
	}
}

// powerShellModulesCommand is the tool-shell command that installs and removes
// the PowerShell modules a user lists.
const powerShellModulesCommand = "powershell-modules"

// startupFiles are the shell startup files an install can add lines to.
var startupFiles = []string{
	".bashrc", ".bash_profile", ".bash_login", ".profile",
	".zshrc", ".zprofile", ".zshenv", "config.fish", shellrc.ProfileName,
}

// sideChangeLine describes a change an install makes beside the app itself: a
// line in a shell startup file, a system package when the plugin installs the
// app for the user, or the address of a package source. The entry's name says
// nothing about the PowerShell modules it manages, so each of those gets a line.
// It returns "" for any other change.
func sideChangeLine(command string, change sdk.PlannedAction, installsForUser bool) string {
	target, detail := terminalText(change.Target), terminalText(change.Detail)
	switch {
	case command == powerShellModulesCommand, change.Kind == sdk.ActionPackage && strings.HasPrefix(detail, "verify "):
		return "Would " + detail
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
	case isSourceURL(change):
		return "Would use " + cmp.Or(detail, "package source") + ": " + target
	}
	return ""
}

// isSourceURL reports whether change names a package source by its address.
// Other repository changes name a file or a tap.
func isSourceURL(change sdk.PlannedAction) bool {
	return change.Kind == sdk.ActionRepository && strings.HasPrefix(strings.ToLower(change.Target), "https://")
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
