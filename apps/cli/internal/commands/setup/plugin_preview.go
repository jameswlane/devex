package setup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/installpreview"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/spf13/viper"
)

// pluginStep is a plan item that installs by running a plugin command, such as
// a plugin's `ensure-installed`.
type pluginStep struct {
	plugin  string
	command string
	args    []string
	// minVersion is the oldest plugin release the step needs, if any.
	minVersion string
}

func (s pluginStep) key() string {
	return strings.Join(append([]string{s.plugin + "@" + s.minVersion, s.command}, s.args...), "\x00")
}

// commandLine is the command line the step runs.
func (s pluginStep) commandLine() string {
	return types.JoinCommandWords(append([]string{s.plugin, s.command}, s.args...))
}

// pluginPreview is a plugin step's description, or why there is none.
type pluginPreview struct {
	description *sdk.Description
	reason      string
	// display is the step's command line with the flag values its plugin
	// marked x-devex-secret replaced, read while the preview was built. It is
	// empty when the step was not previewed.
	display string
	// failed means the plugin rejected the step or could not be prepared,
	// rather than being unable to preview it.
	failed bool
	// notReady means plugins were not installed, so nothing was asked.
	notReady bool
}

// pluginPreviewTimeout bounds one describe call.
const pluginPreviewTimeout = 10 * time.Second

// describePluginStep is replaced in tests.
var describePluginStep = func(ctx context.Context, plugins *bootstrap.PluginBootstrap, step pluginStep) (sdk.Description, error) {
	if plugins == nil {
		return sdk.Description{}, errPluginsNotReady
	}
	req, err := sdk.RequestFromArgs(step.command, step.args)
	if err != nil {
		return sdk.Description{}, err
	}
	req.Options.AllowPartial = true
	return plugins.DescribePlugin(ctx, step.plugin, req)
}

var errPluginsNotReady = errors.New("plugins are not installed yet")

// pluginInstallTimeout bounds installing or updating one plugin for a preview.
const pluginInstallTimeout = 30 * time.Second

// ensurePreviewPlugin installs a step's plugin, or updates one older than the
// step needs, so the Confirmation screen can preview it; tests replace it.
var ensurePreviewPlugin = func(ctx context.Context, plugins *bootstrap.PluginBootstrap, step pluginStep) error {
	if plugins == nil {
		return errPluginsNotReady
	}
	_, err := plugins.EnsurePluginVersionWithContext(ctx, step.plugin, step.minVersion)
	return err
}

// refreshPluginPreviews describes every plugin step in plan that will run.
func (m *SetupModel) refreshPluginPreviews(ctx context.Context, plan []planItem) {
	m.refreshWithPreviews(ctx, plan, nil)
}

func (m *SetupModel) refreshWithPreviews(ctx context.Context, plan []planItem, slow map[string]pluginPreview) {
	m.selections.pluginPreviews = computePluginPreviewsWith(ctx, m.pluginBootstrap, m.settings.HomeDir, plan, m.selections.alreadyInstalled, m.shellPreviewStep(), slow)
	if ctx.Err() != nil {
		return
	}
	skip := skippedApps(m.selections.alreadyInstalled, m.installation.deferredApps, m.installation.refused)
	m.selections.installedChanges = computeInstalledChanges(shellrc.WithShell(ctx, m.getSelectedShell()), m.repo, m.settings, plan, m.selections.alreadyInstalled, skip)
}

// skippedApps returns the planned applications that this run doesn't install.
func skippedApps(installed, deferred map[string]bool, refused []tui.AppResult) map[string]bool {
	skip := maps.Clone(deferred)
	if skip == nil {
		skip = map[string]bool{}
	}
	for name, ok := range installed {
		skip[name] = skip[name] || ok
	}
	for _, failure := range refused {
		skip[failure.Name] = true
	}
	return skip
}

// Collect hook details while simulating new installs, then preview updates
// against the resulting startup files.
func computeInstalledChanges(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, plan []planItem, installed, skip map[string]bool) map[string][]string {
	var hooks tui.HookPreview
	pending := map[string][]string{}
	for _, item := range plan {
		if item.channelErr != nil || skip[item.app.Name] {
			continue
		}
		pre, post, _ := hooks.Steps(ctx, item.app, settings.Plugins)
		if shellrc.SelectedShell(ctx) != shellrc.PowerShell {
			continue
		}
		for _, step := range slices.Concat(pre, post) {
			if step.File != "" || step.Error != "" {
				pending[item.app.Name] = append(pending[item.app.Name], step.Lines()...)
			}
		}
	}
	maps.Copy(pending, tui.PreviewInstalledChanges(ctx, repo, settings, planApps(plan), installed, &hooks))
	return pending
}

func computePluginPreviews(ctx context.Context, plugins *bootstrap.PluginBootstrap, homeDir string, plan []planItem, skip map[string]bool, shellStep *pluginStep) map[string]pluginPreview {
	return computePluginPreviewsWith(ctx, plugins, homeDir, plan, skip, shellStep, nil)
}

func computePluginPreviewsWith(ctx context.Context, plugins *bootstrap.PluginBootstrap, homeDir string, plan []planItem, skip map[string]bool, shellStep *pluginStep, slow map[string]pluginPreview) map[string]pluginPreview {
	previews := map[string]pluginPreview{}
	for _, item := range plan {
		if ctx.Err() != nil {
			return previews
		}
		if prior, ok := slow[item.app.Name]; ok {
			switch {
			case item.app.SelectedOption().IsVisualStudio():
				previews[wingetPreviewKey(item.app)] = prior
			case item.app.SelectedOption().StatesItsChanges():
				previews[statedPreviewKey(item.app)] = prior
			case item.pluginStep != nil:
				prior.display = displayCommandWith(ctx, plugins, *item.pluginStep)
				previews[item.pluginStep.key()] = prior
			}
			continue
		}
		if item.channelErr == nil && item.app.SelectedOption().IsVisualStudio() && plugins != nil {
			previews[wingetPreviewKey(item.app)] = previewWinget(ctx, plugins, item.app)
			continue
		}
		if item.channelErr == nil && item.app.SelectedOption().StatesItsChanges() && plugins != nil && !skip[item.app.Name] {
			previews[statedPreviewKey(item.app)] = previewStated(ctx, plugins, item.app)
			continue
		}
		if item.pluginStep == nil || item.channelErr != nil || skip[item.app.Name] {
			continue
		}
		key := item.pluginStep.key()
		if _, done := previews[key]; done {
			continue
		}
		previews[key] = previewPluginStepWith(ctx, plugins, homeDir, *item.pluginStep)
	}
	if shellStep != nil && ctx.Err() == nil {
		preview := previewPluginStepWith(ctx, plugins, homeDir, *shellStep)
		if shellStep.command == "setup" && preview.description == nil {
			preview.reason += profileSummary(ctx)
		}
		previews[shellStep.key()] = preview
	}
	return previews
}

// A dry run cannot install tool-shell to ask it for its defaults.
func profileSummary(ctx context.Context) string {
	editions, err := powershell.Editions(ctx)
	if err != nil {
		return " — would fail: " + err.Error()
	}
	var paths []string
	for _, e := range editions {
		line := e.Name + " " + e.Profile
		if e.Blocked != "" {
			line += " would fail: " + e.Blocked
		}
		paths = append(paths, line)
	}
	return " — " + strings.Join(paths, ", ")
}

func wingetPreviewKey(app types.CrossPlatformApp) string { return "winget:" + app.Name }

func previewWinget(ctx context.Context, plugins installers.WingetDescriber, app types.CrossPlatformApp) pluginPreview {
	// Leave room for the plugin's 20-second SDK catalog lookup.
	req, err := installers.BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
	if err != nil {
		return previewFailure("invalid winget item", err)
	}
	req.Options.Scope = app.SelectedOption().Scope
	desc, err := installpreview.Run(ctx, installpreview.Timeout, func(ctx context.Context) (sdk.Description, error) {
		return installers.DescribeVisualStudio(ctx, plugins, req)
	})
	if errors.Is(err, installpreview.ErrTimeout) {
		return pluginPreview{reason: installpreview.TimeoutNote(installpreview.Timeout)}
	}
	if err != nil {
		return previewFailure("winget preview unavailable", err)
	}
	return pluginPreview{description: &desc}
}

func statedPreviewKey(app types.CrossPlatformApp) string {
	return app.SelectedOption().Provider + ":" + app.Name
}

// describeStated is replaced in tests.
var describeStated = func(ctx context.Context, plugins *bootstrap.PluginBootstrap, plugin string, req sdk.Request) (sdk.Description, error) {
	return plugins.DescribePlugin(ctx, plugin, req)
}

// previewStated finds out what an installation changes here, and whether it
// needs an administrator and why, which only its plugin knows.
func previewStated(ctx context.Context, plugins *bootstrap.PluginBootstrap, app types.CrossPlatformApp) pluginPreview {
	plugin := "package-manager-" + app.SelectedOption().Provider
	if ctx.Err() != nil {
		return previewFailure("preview stopped", ctx.Err())
	}
	if !viper.GetBool("dry-run") {
		if preview, failed := ensurePreviewPluginWith(ctx, plugins, pluginStep{plugin: plugin}); failed {
			return preview
		}
	}

	req, err := installers.BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
	if err != nil {
		return previewFailure("invalid "+app.SelectedOption().Provider+" item", err)
	}
	req.Options.Scope = app.SelectedOption().Scope
	description, err := installpreview.Run(ctx, pluginPreviewTimeout, func(ctx context.Context) (sdk.Description, error) { return describeStated(ctx, plugins, plugin, req) })
	if errors.Is(err, installpreview.ErrTimeout) {
		return pluginPreview{reason: installpreview.TimeoutNote(pluginPreviewTimeout)}
	}
	if err != nil {
		return previewFailure("DevEx couldn't check whether this needs administrator rights", err)
	}
	return pluginPreview{description: &description}
}

// previewPluginStep installs or updates the step's plugin, then describes the
// step.
func (m *SetupModel) previewPluginStep(ctx context.Context, step pluginStep) pluginPreview {
	return previewPluginStepWith(ctx, m.pluginBootstrap, m.settings.HomeDir, step)
}

func previewPluginStepWith(ctx context.Context, plugins *bootstrap.PluginBootstrap, homeDir string, step pluginStep) pluginPreview {
	if !viper.GetBool("dry-run") {
		// A dry run changes nothing, not even the plugin directory; the
		// preview then says the plugin is not installed yet.
		if preview, failed := ensurePreviewPluginWith(ctx, plugins, step); failed {
			preview.display = displayCommandWith(ctx, plugins, step)
			return preview
		}
	}
	preview := describePluginStepWith(ctx, plugins, homeDir, step)
	if ctx.Err() == nil {
		preview.display = displayCommandWith(ctx, plugins, step)
	}
	return preview
}

// displayCommandWith reads the step's plugin schema here, where a plugin can be
// asked, so the plan is drawn without a secret in it and without running
// anything during a redraw.
func displayCommandWith(ctx context.Context, plugins *bootstrap.PluginBootstrap, step pluginStep) string {
	// Reading the schema runs the plugin, which the plan must not wait on.
	ctx, cancel := context.WithTimeout(ctx, pluginPreviewTimeout)
	defer cancel()
	return pluginschema.NewChecker(plugins.Schemas()).RedactKnownSecrets(ctx, step.commandLine())
}

// ensurePreviewPluginWith installs or updates a step's plugin. When that fails,
// it returns the preview to show instead: describing an older plugin could
// show changes from a version the install will refuse to run.
func ensurePreviewPluginWith(ctx context.Context, plugins *bootstrap.PluginBootstrap, step pluginStep) (pluginPreview, bool) {
	ctx, cancel := context.WithTimeout(ctx, pluginInstallTimeout)
	defer cancel()
	err := ensurePreviewPlugin(ctx, plugins, step)
	if err == nil || errors.Is(err, errPluginsNotReady) {
		return pluginPreview{}, false
	}
	log.Warn("Could not install the plugin to preview its step", "plugin", step.plugin, "error", err)
	return previewFailure("the plugin could not be installed or updated", err), true
}

func describePluginStepWith(ctx context.Context, plugins *bootstrap.PluginBootstrap, homeDir string, step pluginStep) pluginPreview {
	limit := pluginPreviewTimeout
	if step.plugin == "tool-shell" && step.command == "powershell-modules" {
		limit = installpreview.Timeout
	}

	description, err := installpreview.Run(ctx, limit, func(ctx context.Context) (sdk.Description, error) { return describePluginStep(ctx, plugins, step) })

	if err == nil {
		err = checkPreviewPolicy(homeDir, description)
	}
	switch {
	case err == nil:
		return pluginPreview{description: &description}
	case errors.Is(err, sdk.ErrDescribeUnsupported):
		return pluginPreview{reason: "the plugin can't preview this step"}
	case errors.Is(err, errPluginsNotReady):
		return pluginPreview{reason: err.Error(), notReady: true}
	case errors.Is(err, installpreview.ErrTimeout):
		return pluginPreview{reason: installpreview.TimeoutNote(limit)}
	default:
		return previewFailure("the preview failed", err)
	}
}

// checkPreviewPolicy refuses a step that would download from a source the
// organization policy denies, before setup changes anything.
func checkPreviewPolicy(homeDir string, description sdk.Description) error {
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil {
		return err
	}
	return policy.CheckDescription(description)
}

// previewFailure is a preview that shows err's first line, bounded.
func previewFailure(prefix string, err error) pluginPreview {
	reason, _, _ := strings.Cut(err.Error(), "\n")
	if runes := []rune(reason); len(runes) > maxPreviewReason {
		reason = string(runes[:maxPreviewReason]) + "…"
	}
	return pluginPreview{reason: prefix + ": " + reason, failed: true}
}

// maxPreviewReason bounds the failure reason shown on one Confirmation line
// without cutting off recovery commands such as `devex plugin update`.
const maxPreviewReason = 240

// displayText makes plugin-supplied text safe for one terminal line: control
// characters, including newlines and escape sequences, become spaces.
func displayText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

// renderPluginPreview lists a plugin step's changes with the same detail as a
// catalog entry, or one line saying the step was not previewed.
func renderPluginPreview(step pluginStep, preview pluginPreview) []string {
	// The preview carries the command with its secret values already
	// replaced. A step whose preview was stopped has no such text, and its
	// schema can't be asked here, so every flag value stays hidden.
	shown := displayText(preview.display)
	if preview.display == "" {
		shown = displayText(pluginschema.RedactFlagValues(step.commandLine()))
	}
	description := preview.description
	if description == nil {
		reason := preview.reason
		if reason == "" {
			reason = "no preview available"
		}
		return []string{fmt.Sprintf("      plugin: Run %s — not previewed (%s)", shown, displayText(reason))}
	}
	if description.AlreadySatisfied {
		return append([]string{fmt.Sprintf("      plugin: %s — nothing to change", shown)}, renderPluginNotes(description.Notes)...)
	}
	lines := []string{"      plugin: " + shown}
	for _, download := range description.Downloads {
		lines = append(lines, fmt.Sprintf("      Download: %s (%s)", displayText(download.URL), displayText(describeVerification(download))))
	}
	for _, action := range description.Actions {
		line := fmt.Sprintf("      %s: %s", actionLabel(action.Kind), displayText(action.Target))
		if action.Detail != "" {
			line += " — " + displayText(action.Detail)
		}
		if action.Scope == sdk.ScopeSystem {
			line += " (system, needs sudo)"
		} else {
			line += " (user)"
		}
		lines = append(lines, line)
	}
	return append(lines, renderPluginNotes(description.Notes)...)
}

func renderPluginNotes(notes []string) []string {
	lines := make([]string, 0, len(notes))
	for _, note := range notes {
		lines = append(lines, "      Note: "+displayText(note))
	}
	return lines
}

func actionLabel(kind sdk.ActionKind) string {
	switch kind {
	case sdk.ActionPackage:
		return "Package"
	case sdk.ActionRepository:
		return "Repository"
	case sdk.ActionService:
		return "Service"
	case sdk.ActionGroup:
		return "Group"
	case sdk.ActionFile:
		return "File"
	case sdk.ActionDownload:
		return "Download"
	default:
		return "Command"
	}
}

func describeVerification(download sdk.PlannedDownload) string {
	verification := download.Verification
	var checks []string
	if verification.SignatureURL != "" {
		check := "signature"
		if verification.Fingerprint != "" {
			check += " from key " + verification.Fingerprint
		}
		checks = append(checks, check)
	}
	if verification.SHA256 != "" {
		checks = append(checks, "sha256 "+verification.SHA256)
	}
	if verification.ChecksumURL != "" {
		checks = append(checks, "checksum file "+sdk.ShownURL(verification.ChecksumURL))
	}
	if len(checks) == 0 && download.Detail != "" {
		return download.Detail
	}
	if len(checks) == 0 {
		return "not verified"
	}
	result := "verified by " + strings.Join(checks, " and ")
	if download.Detail != "" {
		result += ", " + download.Detail
	}
	return result
}
