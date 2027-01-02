package setup

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/gitsettings"
)

// renderInstallPlan lists everything setup will install or change, plus any
// excluded defaults and the Total/channel-error summary without key help.
// Automated setup prints this complete and unwindowed.
func (m *SetupModel) renderInstallPlan() string {
	body, summary := m.renderInstallPlanParts()
	return strings.TrimRight(body, "\n") + "\n\n" + summary
}

// confirmationKeyHelp returns the interactive key help for the Confirmation screen.
func (m *SetupModel) confirmationKeyHelp() string {
	toggle := "skip"
	if m.selections.skipDefaultApps {
		toggle = "include"
	}
	prefix, start := "", "Enter to start installation, "
	if m.selections.planChecking {
		prefix, start = "Checking installation plan... ", ""
	}
	return fmt.Sprintf("%sUse ↑/↓ to navigate, PgUp/PgDn to scroll, Space to skip/include the highlighted default, 'c' to switch channel for a default or dependency, %s'd' to %s all default tools, 'p' to go back, or 'q' to quit.", prefix, start, toggle)
}

// renderInstallPlanParts splits the plan into the scrollable body and the
// summary footer (Total line plus any channel-error notice). Included entries
// come from the same plan the installer runs.
func (m *SetupModel) renderInstallPlanParts() (string, string) {
	plan := m.installPlan()
	var highlighted planItem
	if m.step == StepConfirmation {
		highlighted = m.confirmationRow(plan)
	}
	noteStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#6B7280"))
	cursorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7C3AED")).Bold(true)
	errorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))

	var b strings.Builder
	b.WriteString("Setup will make these changes:\n\n")
	if warning := m.selections.checkWarnings[""]; warning != "" {
		b.WriteString(errorStyle.Render(warning) + "\n\n")
	}
	for _, plugin := range installers.UnansweredPlugins() {
		b.WriteString(errorStyle.Render(fmt.Sprintf("Plugin %s did not answer the installed check, so its apps are listed as not installed.", plugin)) + "\n\n")
	}
	b.WriteString(m.renderSharedConfigWarnings(plan))

	toInstall := 0
	deferred, refused := 0, 0
	blocked := 0
	needsListUpdate := false
	section := func(title string, group planGroup) {
		items := plan
		if group == planDefault && !m.selections.skipDefaultApps {
			items = make([]planItem, 0, len(m.getDefaultApps()))
			for _, app := range m.getDefaultApps() {
				if m.selections.excludedDefaults[app.Name] {
					items = append(items, planItem{app: m.appWithSelectedChannel(app), group: planDefault})
					continue
				}
				// Keep the plugin step the plan was built with, so the item
				// shows its previewed, redacted command rather than the raw
				// install command.
				item := planItem{app: app, group: planDefault, reason: "left out"}
				for _, actual := range plan {
					if actual.app.Name == app.Name {
						item = actual
						break
					}
				}
				items = append(items, item)
			}
		}

		var lines []string
		count := 0
		for _, item := range items {
			if item.group != group {
				continue
			}
			count++
			excluded := group == planDefault && (m.selections.excludedDefaults[item.app.Name] || item.reason == "left out")
			line := "  • " + item.app.Name
			if group == planDefault {
				line = "  [x] " + item.app.Name
				if excluded {
					line = "  [ ] " + item.app.Name
				}
			}
			if highlighted.group == group && highlighted.app.Name == item.app.Name && item.app.Name != "" {
				line = cursorMark + cursorStyle.Render("> "+strings.TrimPrefix(line, " "))
			}
			if excluded {
				lines = append(lines, line+noteStyle.Render(" — skipped"))
				continue
			}
			if tag := formatSetupChannelTag(item.app); tag != "" {
				line += " " + noteStyle.Render(tag)
			}
			if item.reason != "" {
				line += noteStyle.Render(" (for " + item.reason + ")")
			}
			if item.stackNote != "" {
				line += noteStyle.Render(" (" + item.stackNote + ")")
			}
			if item.channelErr != nil {
				blocked++
				line += " — " + errorStyle.Render(item.channelErr.Error())
				lines = append(lines, line)
				continue
			}
			if warning := m.selections.checkWarnings[item.app.Name]; warning != "" {
				line += " — " + errorStyle.Render(warning)
			}
			if m.installation.failedRequirements[item.app.Name] {
				refused++
				lines = append(lines, line)
				continue
			}
			if err := m.installation.refusal(item.app.Name); err != nil {
				refused++
				msg := " — cannot install"
				// An unattended run reports the reason with its result (#1563).
				if reason := displayText(err.Error()); reason != "" && !m.git.automated {
					msg += ": " + reason
				}
				lines = append(lines, line+errorStyle.Render(msg))
				continue
			}
			if m.installation.deferredApps[item.app.Name] {
				deferred++
				reason := m.installation.deferredReasons[item.app.Name]
				if reason == "" {
					reason = "needs another terminal"
				}
				lines = append(lines, line+noteStyle.Render(" — deferred to a follow-up command ("+displayText(reason)+")"))
				if item.app.SelectedOption().IsVisualStudio() {
					lines = append(lines, m.wingetDetails(item.app)...)
				}
				continue
			}
			if changes := m.selections.installedChanges[item.app.Name]; m.selections.alreadyInstalled[item.app.Name] && len(changes) > 0 {
				lines = append(lines, line+noteStyle.Render(" — already installed"))
				lines = append(lines, changes...)
				continue
			}
			if m.selections.alreadyInstalled[item.app.Name] {
				line += noteStyle.Render(" — already installed, will skip")
			} else {
				toInstall++
				if item.pluginStep == nil && providers.Policy(item.app.SelectedOption().Provider).RefreshLists {
					needsListUpdate = true
				}
			}
			lines = append(lines, line)
			if item.app.SelectedOption().IsVisualStudio() && m.selections.alreadyInstalled[item.app.Name] {
				lines = append(lines, m.wingetDetails(item.app)...)
			} else if !m.selections.alreadyInstalled[item.app.Name] {
				lines = append(lines, m.planItemDetails(item)...)
				lines = append(lines, renderPluginNotes(dockerdesktop.InstallNotes(item.app))...)
				lines = append(lines, m.selections.installedChanges[item.app.Name]...)
				if item.app.SelectedOption().SystemRequirements.DockerDesktop {
					lines = append(lines, "      Open Docker Desktop after installation and accept its terms if asked. Wait for 'docker info' to succeed.")
				}
			}
		}
		if len(lines) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s (%d):\n%s\n\n", title, count, strings.Join(lines, "\n"))
	}

	section("📦 Default tools", planDefault)
	section("🔗 Required by your selections", planDependency)
	section("✨ Your selections", planSelected)
	m.renderBackend(&b, highlighted)
	for _, choice := range m.selections.prerequisites {
		choice.render(&b, highlighted)
	}
	m.renderConflicts(&b, highlighted)

	if m.selections.skipDefaultApps {
		b.WriteString(noteStyle.Render("[ ] Default tools skipped. Press 'd' to include them.") + "\n\n")
	}

	b.WriteString("⚙️  Also:\n")
	m.renderDependencyChoices(&b, plan)
	if needsListUpdate {
		b.WriteString("  • Update package lists once\n")
	}
	fmt.Fprintf(&b, "  • Shell: %s\n", m.getSelectedShell())
	if m.getSelectedShell() == shellrc.PowerShell {
		step := m.shellPreviewStep()
		b.WriteString(strings.Join(renderPluginPreview(*step, m.selections.pluginPreviews[step.key()]), "\n") + "\n")
	}
	b.WriteString(m.renderOhMyZshPreview())
	if theme := m.getSelectedTheme(); theme != "" {
		fmt.Fprintf(&b, "  • Theme preference: %s\n", theme)
	}
	b.WriteString(m.renderDesktopPreview())
	b.WriteString(m.renderGnomeExtensionsPreview())
	b.WriteString(m.renderAIAgentsPreview())

	b.WriteString(m.renderGitIdentityPreview())
	b.WriteString(m.renderGitDefaultsPreview())
	b.WriteString(m.renderSSHPreview())
	b.WriteString(m.hostPreview())

	var summary strings.Builder
	switch {
	case m.backendUnanswered():
		summary.WriteString("Choose how Docker runs containers, or not to install it, before starting. Enter shows the question. ")
	case m.unansweredPrerequisite() != "":
		fmt.Fprintf(&summary, "Choose whether to install %s before starting. Enter shows the question. ", displayText(m.unansweredPrerequisite()))
	case m.selections.conflicts.err != nil:
		summary.WriteString("Resolve application conflicts before starting. ")
	}
	if m.selections.planChecking {
		summary.WriteString(noteStyle.Render("Checking installed applications and terminal requirements..."))
		return b.String(), summary.String()
	}
	fmt.Fprintf(&summary, "Total: %d apps to install", toInstall)
	skipped := len(plan) - toInstall - blocked - deferred - refused
	if skipped > 0 {
		fmt.Fprintf(&summary, ", %d already installed", skipped)
	}
	if deferred > 0 {
		fmt.Fprintf(&summary, ", %d deferred", deferred)
	}
	if refused > 0 {
		fmt.Fprintf(&summary, ", %d cannot install", refused)
	}
	if blocked > 0 {
		fmt.Fprintf(&summary, ", %d channel error(s)", blocked)
		summary.WriteString("\n" + errorStyle.Render("Resolve the channel error(s) above before starting installation."))
	}
	if note := allUnavailableNote(len(plan), toInstall, skipped, blocked, deferred, refused); note != "" {
		if m.installation.waitingForDocker {
			note = "Finish the remaining applications after Docker is ready."
		}
		summary.WriteString("\n" + noteStyle.Render(note))
	}
	return b.String(), summary.String()
}

func (m *SetupModel) renderSharedConfigWarnings(plan []planItem) string {
	warnings := agentapi.SharedDestinationWarnings(planApps(plan), m.repo)
	if len(warnings) == 0 {
		return ""
	}
	warningStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#F59E0B"))
	var b strings.Builder
	for _, warning := range warnings {
		b.WriteString(warningStyle.Render(warning) + "\n\n")
	}
	return b.String()
}

func allUnavailableNote(total, toInstall, skipped, blocked, deferred, refused int) string {
	if total == 0 || toInstall > 0 || blocked > 0 || (deferred == 0 && refused == 0) {
		return ""
	}
	if skipped > 0 {
		return "No remaining applications can be installed in this terminal."
	}
	switch {
	case deferred > 0 && refused > 0:
		return "Every application in this plan is refused or deferred to another terminal."
	case refused > 0:
		return "Every application in this plan is refused and cannot be installed."
	default:
		return "Every application in this plan is deferred to another terminal."
	}
}

// gitIdentityLabel is the planned Git identity, or "" without one.
func (m *SetupModel) gitIdentityLabel() string {
	label := strings.TrimSpace(m.git.gitFullName)
	if email := strings.TrimSpace(m.git.gitEmail); email != "" {
		label = strings.TrimSpace(label + " <" + email + ">")
	}
	return label
}

// renderGitIdentityPreview shows the planned Git identity.
func (m *SetupModel) renderGitIdentityPreview() string {
	label := m.gitIdentityLabel()
	if label == "" {
		return ""
	}
	note := ""
	switch {
	case m.gitIdentityUnchanged():
		note = " (existing, unchanged)"
	case m.git.automated && m.git.identityUnknown:
		// Without tool-git the existing identity can't be read yet; the real
		// run reads it first and keeps it.
		note = " (unless already set; the current identity could not be read)"
	}
	return "  • Git identity: " + displayText(label) + note + "\n"
}

// renderGitDefaultsPreview shows the aliases and settings from system/git.yaml.
func (m *SetupModel) renderGitDefaultsPreview() string {
	var b strings.Builder
	hasAliases := false
	plannedSettings := map[string]string{}
	seenCanonical := map[string]bool{}
	for _, cfg := range m.settings.Dotfiles.Git {
		if len(cfg.Aliases) > 0 {
			hasAliases = true
		}
		for _, key := range slices.Sorted(maps.Keys(cfg.Settings)) {
			canon, ok := gitsettings.CanonicalKey(key)
			if !ok {
				canon = key
			}
			if seenCanonical[canon] {
				continue
			}
			seenCanonical[canon] = true
			plannedSettings[key] = cfg.Settings[key]
		}
	}
	if hasAliases {
		b.WriteString("  • Apply missing Git aliases from system/git.yaml. Existing values are kept.\n")
	}
	if len(plannedSettings) > 0 {
		b.WriteString("  • Apply missing Git settings from system/git.yaml. Existing values are kept.\n")
		for _, key := range slices.Sorted(maps.Keys(plannedSettings)) {
			fmt.Fprintf(&b, "      %s = %s\n", displayText(key), displayText(plannedSettings[key]))
		}
	}
	return b.String()
}

func (m *SetupModel) wingetDetails(app types.CrossPlatformApp) []string {
	preview := m.selections.pluginPreviews[wingetPreviewKey(app)]
	if preview.description != nil && len(preview.description.Notes) > 0 {
		return renderPluginNotes(preview.description.Notes)
	}
	if preview.reason != "" {
		return []string{"      " + displayText(preview.reason)}
	}
	return []string{"      winget (not previewed): " + providerSection(app.SelectedOption().Config)}
}

// downloadChecks says how a provider checks the download that a catalog entry
// names, or "" when the entry asks for no check.
func downloadChecks(section map[string]any) string {
	data, err := json.Marshal(section["verification"])
	if err != nil {
		return ""
	}
	var verification sdk.ArtifactVerification
	if json.Unmarshal(data, &verification) != nil {
		return ""
	}
	// The options override the verification block, as in the install.
	options, _ := section["options"].(map[string]any)
	if verification, err = sdk.VerificationFromOptions(verification, options); err != nil {
		return ""
	}
	if verification.SHA256 == "" && verification.ChecksumURL == "" && verification.SignatureURL == "" {
		return ""
	}
	return " (" + displayText(describeVerification(sdk.PlannedDownload{Verification: verification})) + ")"
}

// statedNotes returns what the app's plugin said about its installation, or why
// it said nothing.
func (m *SetupModel) statedNotes(app types.CrossPlatformApp) []string {
	preview := m.selections.pluginPreviews[statedPreviewKey(app)]
	switch {
	case preview.description != nil:
		return renderPluginNotes(preview.description.Notes)
	case preview.reason != "":
		return []string{"      " + displayText(preview.reason)}
	}
	return nil
}

// planItemDetails lists what installing a plan item changes: the plugin's own
// description for plugin steps, or the catalog entry's packages, commands,
// hooks and files.
func (m *SetupModel) planItemDetails(item planItem) []string {
	if item.pluginStep != nil {
		return renderPluginPreview(*item.pluginStep, m.selections.pluginPreviews[item.pluginStep.key()])
	}
	var lines []string
	opt := item.app.SelectedOption()
	pkgs := opt.Packages()
	flags := opt.Flags()
	switch {
	case item.app.SelectedOption().IsVisualStudio():
		lines = append(lines, m.wingetDetails(item.app)...)
	case providers.Policy(opt.Provider).Verb != "" && opt.InstallCommand() != "":
		lines = append(lines, fmt.Sprintf("      %s: %s", opt.Provider, opt.InstallCommand()))
	case len(pkgs) > 0 && len(flags) > 0:
		data, _ := json.Marshal(struct {
			Packages []string `json:"packages"`
			Options  []string `json:"options,omitempty"`
		}{pkgs, flags})
		lines = append(lines, fmt.Sprintf("      %s: %s", opt.Provider, data))
	case opt.InstallCommand() != "":
		lines = append(lines, fmt.Sprintf("      %s: %s", opt.Provider, opt.InstallCommand()))
	case opt.DownloadURL() != "":
		lines = append(lines, fmt.Sprintf("      %s: %s%s", opt.Provider, opt.DownloadURL(), downloadChecks(opt.Config)))
		if publisher, ok := opt.Config["publisher"].(string); ok && opt.Provider == types.InstallMethodVendor {
			lines = append(lines, "      Installs only if it is signed by "+displayText(publisher))
			lines = append(lines, m.statedNotes(item.app)...)
		}
	case opt.Provider == types.InstallMethodWindowsFeature:
		preview := m.selections.pluginPreviews[statedPreviewKey(item.app)]
		if preview.description == nil {
			lines = append(lines, "      "+displayText(item.app.Description))
		} else {
			for _, action := range preview.description.Actions {
				lines = append(lines, fmt.Sprintf("      %s: %s", displayText(action.Target), displayText(action.Detail)))
			}
		}
		lines = append(lines, m.statedNotes(item.app)...)
	case types.HasStructuredProviderFields(opt.Config):
		// A provider-owned item (mise tools and runtime_deps, say) goes to
		// the plugin as-is; show it as sent.
		lines = append(lines, fmt.Sprintf("      %s: %s", opt.Provider, providerSection(opt.Config)))
	}
	for _, hooks := range [][]types.InstallCommand{opt.Hooks.PreInstall, opt.Hooks.PostInstall} {
		for _, hook := range hooks {
			// Show only the selected shell, matching shellrc.ApplyHook.
			if hook.ShellInit != nil {
				init := map[string]string{}
				if line := hook.ShellInit[m.getSelectedShell()]; line != "" {
					init[m.getSelectedShell()] = line
				}
				hook.ShellInit = init
			}
			data, _ := json.Marshal(hook)
			lines = append(lines, "      Hook: "+string(data))
		}
	}
	configFileLine := func(kind string, file types.ConfigFile) string {
		line := fmt.Sprintf("      %s: %s → %s", kind, file.Source, file.Destination)
		if len(file.RequiresAny) > 0 {
			line += fmt.Sprintf(" (requires any existing file: %s)", strings.Join(file.RequiresAny, ", "))
		}
		return line
	}
	for _, file := range opt.ConfigFiles {
		lines = append(lines, configFileLine("Config file", file))
	}
	for _, theme := range opt.Themes {
		if theme.Name != m.getSelectedTheme() {
			continue
		}
		for _, file := range theme.Files {
			lines = append(lines, configFileLine("Theme file", file))
		}
	}
	return lines
}

// providerSection shows a provider's section as JSON, or says why it can't.
func providerSection(section map[string]any) string {
	data, err := json.Marshal(section)
	var unsupported *json.UnsupportedValueError
	switch {
	case errors.As(err, &unsupported):
		return fmt.Sprintf("this section can't be shown, because it contains %s, which JSON can't express", unsupported.Str)
	case err != nil:
		return "this section can't be shown: " + displayText(err.Error())
	}
	return string(data)
}

// renderSetupHints lists the next steps the planned apps' catalog entries
// give in setup_hint, such as how to check that a tool works.
func (m *SetupModel) renderSetupHints() string {
	var b strings.Builder
	seen := make(map[string]bool)
	for _, hint := range m.git.hostHints {
		if len(seen) == 0 {
			b.WriteString("Next steps:\n")
		}
		seen[hint] = true
		fmt.Fprintf(&b, "• %s\n", hint)
	}
	for _, item := range m.installPlan() {
		hint := strings.TrimSpace(item.app.SetupHint)
		if hint == "" || seen[hint] {
			continue
		}
		if len(seen) == 0 {
			b.WriteString("Next steps:\n")
		}
		seen[hint] = true
		fmt.Fprintf(&b, "• %s\n", hint)
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}
