package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/viper"
	"golang.org/x/term"

	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

// hostReason starts the reason of a plan item that the Git host needs.
const hostReason = "vcs-host: "

func (m *SetupModel) vcsHostName() string { return m.selections.stack.Roles["vcs-host"] }

// The tool itself is not a catalog install option. Resolve its manifest
// prerequisites with the same channel and deduplication rules as other tools.
func (m *SetupModel) hostRequirements(existing map[string]bool) []planItem {
	name := m.vcsHostName()
	if name == "" {
		return nil
	}
	p, ok := providers.VCSHost(name)
	if !ok {
		return []planItem{{app: types.CrossPlatformApp{Name: name}, group: planDependency, channelErr: fmt.Errorf("no vcs-host plugin provides %q", name)}}
	}
	deps := m.newPlanDependencies()
	// Walk with an empty visiting map: name is a Git host, not a catalog app, so it may require an app of the same name.
	deps.walk(name, []string{name}, types.InstallOption{Provider: name, DependsOn: p.Requires}, map[string]bool{})
	items := deps.items(hostReason, existing)
	for _, app := range p.Requires {
		key := dependencyKey(deps.aliases[dependencyKey(app)])
		if key == "" || !existing[key] {
			items = append(items, planItem{app: types.CrossPlatformApp{Name: app}, group: planDependency, channelErr: fmt.Errorf("%s requires %s, unavailable for this platform", name, app)})
		}
	}
	return items
}

// missingHostPrerequisite names the Git host tools omitted with a prerequisite.
func (m *SetupModel) missingHostPrerequisite() (string, []string) {
	var missing []string
	for _, choice := range m.selections.prerequisites {
		if m.git.automated || !choice.declined() {
			continue
		}
		for _, item := range m.hostRequirements(map[string]bool{}) {
			if slices.Contains(choice.dropped, item.app.Name) {
				missing = append(missing, item.app.Name)
			}
		}
		if len(missing) > 0 {
			return displayText(choice.need.Name), missing
		}
	}
	return "", nil
}

// homebrewOnPath lets plugins find what Homebrew installed in this run: this
// process started without Homebrew's folder on PATH. Call the returned function
// to put PATH back.
func homebrewOnPath() (restore func()) {
	before, dir := os.Getenv("PATH"), homebrew.Find()
	if dir == "" || slices.Contains(filepath.SplitList(before), dir) {
		return func() {}
	}
	_ = os.Setenv("PATH", before+string(os.PathListSeparator)+dir)
	return func() { _ = os.Setenv("PATH", before) }
}

func (m *SetupModel) hostPreview() string {
	name := m.vcsHostName()
	if name == "" {
		return ""
	}
	if dependency, missing := m.missingHostPrerequisite(); len(missing) > 0 {
		return fmt.Sprintf("  • %s: not set up, because %s is needed for %s\n", name, dependency, displayText(strings.Join(missing, ", ")))
	}
	auth := "auth (sign in if needed)"
	if m.git.automated || !hostTerminal(m.ctx) {
		auth = "auth-status (skip signed-out hosts)"
	}
	key := ""
	if m.git.sshMode != "" {
		key = ", ssh-key (upload " + m.git.sshPath + ".pub)"
	}
	hosts := ""
	if configured := m.settings.Plugins["tool-"+name]["hosts"]; configured != nil {
		hosts = fmt.Sprintf(" %v", configured)
	}
	return fmt.Sprintf("  • %s%s: ensure-installed, %s%s, setup-git (HTTPS credentials). Undo keeps sign-in.\n", name, hosts, auth, key)
}

var hostTerminal = func(ctx context.Context) bool {
	return !sdk.IsUnattended(ctx) && interaction.IsInteractiveMode() && term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
}

func (m *SetupModel) configureVCSHost(ctx context.Context, plugins configurationPluginExecutor) error {
	name := m.vcsHostName()
	if name == "" {
		return nil
	}
	if viper.GetBool("dry-run") {
		// A preview never signs in, uploads keys or writes Git settings.
		m.installation.addChange("Dry run: " + name + " host setup not run")
		return nil
	}
	provider, ok := providers.VCSHost(name)
	if !ok {
		return fmt.Errorf("no vcs-host plugin provides %q", name)
	}
	if dependency, missing := m.missingHostPrerequisite(); len(missing) > 0 {
		m.git.hostHints = append(m.git.hostHints, fmt.Sprintf("%s isn't set up, because %s is needed for %s. Run 'devex setup' again to change that.", name, dependency, displayText(strings.Join(missing, ", "))))
		return nil
	}
	defer homebrewOnPath()()
	interactive := !m.git.automated && hostTerminal(ctx)
	run := func(command, host string) (vcshost.Report, error) {
		req := sdk.NewRequest(command)
		req.Options.Unattended = !interactive
		if host != "" {
			req.Settings, _ = sdk.MarshalSettings(vcshost.Settings{Hosts: []string{host}})
		}
		if command == "ssh-key" || ((command == "auth" || command == "auth-status") && m.git.sshMode != "") {
			payload := vcshost.Item{ID: host}
			if command == "ssh-key" {
				payload.Path = m.git.sshPath + ".pub"
			} else {
				payload.UploadKey = true
			}
			item, _ := sdk.MarshalItem(payload)
			req.Items = []json.RawMessage{item}
		}
		streams := sdk.OperationIO{Stdout: io.Discard, Stderr: io.Discard}
		if command == "auth" {
			// The foreground installation has released Bubble Tea's terminal.
			// The protocol uses private files, so stdout can go directly to the user.
			streams = sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}
		}
		resp, runErr := plugins.RunPluginWithOptions(ctx, provider.Plugin, req, sdk.PluginRunOptions{IO: streams})
		var report vcshost.Report
		if len(resp.Results) == 1 && json.Unmarshal(resp.Results[0].Data, &report) == nil {
			for _, change := range report.Changes {
				m.installation.addChange(displayText(change))
			}
			for i := range report.Undo {
				u := &report.Undo[i]
				gist := name == "github" && host == "github.com" && u.Host == "gist.github.com" && u.KeyID == 0
				if !u.Valid() || string(u.Service) != name || (u.Host != host && !gist) {
					return report, errors.New("invalid vcs-host undo record")
				}
				description := "Git credential helper for " + u.Host
				if u.KeyID > 0 {
					description = fmt.Sprintf("SSH key %d uploaded to %s", u.KeyID, u.Host)
				}
				m.systemUndo.changes = append(m.systemUndo.changes, setupundo.Change{Kind: setupundo.KindVCSHost, Description: description, HostChange: u})
			}
			if report.NextStep != "" {
				m.git.hostHints = append(m.git.hostHints, displayText(report.NextStep))
			}
		} else if runErr == nil && resp.Err() == nil {
			return report, fmt.Errorf("invalid %s %s result", provider.Plugin, command)
		}
		if err := resp.Err(); err != nil {
			return report, fmt.Errorf("%s %s: %w", provider.Plugin, command, err)
		}
		if runErr != nil {
			return report, fmt.Errorf("%s %s: %w", provider.Plugin, command, runErr)
		}
		if resp.Results[0].Status != sdk.StatusInstalled && report.NextStep == "" {
			return report, fmt.Errorf("%s %s did not complete", provider.Plugin, command)
		}
		return report, nil
	}
	verified, err := run("ensure-installed", "")
	if err != nil {
		return err
	}
	if len(verified.Hosts) == 0 {
		return errors.New("vcs-host did not report any hosts")
	}
	auth := "auth-status"
	if interactive {
		auth = "auth"
	}
	for _, host := range verified.Hosts {
		report, err := run(auth, host)
		if err != nil {
			return err
		}
		if report.NextStep != "" {
			continue
		}
		if m.git.sshMode != "" {
			if _, err = run("ssh-key", host); err != nil {
				return err
			}
		}
		if _, err = run("setup-git", host); err != nil {
			return err
		}
	}
	return nil
}

func (m *SetupModel) printHostResults(out io.Writer) {
	for _, change := range m.installation.getChanges() {
		fmt.Fprintln(out, change)
	}
	for _, hint := range m.git.hostHints {
		fmt.Fprintln(out, "Next step:", hint)
	}
}
