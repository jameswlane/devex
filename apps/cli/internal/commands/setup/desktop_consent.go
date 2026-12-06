package setup

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Preview only plugins already loaded at the plugin step; never download or
// initialize plugins while constructing a confirmation or dry-run view.
func (m *SetupModel) refreshDesktopPreview(ctx context.Context) {
	m.selections.desktopSettings = false
	m.selections.desktopPreview = ""
	m.selections.desktopPlugin = ""
	if !m.system.hasDesktop || m.pluginBootstrap == nil {
		return
	}
	desktop := strings.ToLower(m.system.detectedPlatform.DesktopEnv)
	if desktop == "plasma" {
		desktop = "kde"
	}
	if desktop != "gnome" && desktop != "kde" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	name := "desktop-" + desktop
	preview, err := describeDesktop(ctx, installedPlugins{m.pluginBootstrap}, name)
	if err != nil {
		return
	}
	m.selections.desktopPlugin = name
	m.selections.desktopPreview = preview
}

// installedPlugins runs only plugins already on disk, so building a preview
// never downloads or replaces one before the user accepts the plan.
type installedPlugins struct{ bootstrap *bootstrap.PluginBootstrap }

func (p installedPlugins) RunPluginWithOptions(ctx context.Context, name string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Response, error) {
	return p.bootstrap.RunInstalledPlugin(ctx, name, req, opts)
}

func describeDesktop(ctx context.Context, manager configurationPluginExecutor, name string) (string, error) {
	var output configurationOutput
	resp, err := manager.RunPluginWithOptions(ctx, name, sdk.NewRequest(sdk.CommandDescribe), sdk.PluginRunOptions{
		IO: sdk.OperationIO{Stdout: &output},
	})
	if err != nil {
		return "", err
	}
	raw := []byte(output.String())
	for _, res := range resp.Results {
		if len(res.Data) > 0 {
			raw = res.Data
			break
		}
	}
	var commands [][]string
	if err := json.Unmarshal(raw, &commands); err != nil {
		return "", err
	}
	if len(commands) == 0 {
		return "", fmt.Errorf("empty desktop plan")
	}
	for _, command := range commands {
		if len(command) == 0 {
			return "", fmt.Errorf("empty desktop command")
		}
	}
	data, err := json.Marshal(commands)
	return string(data), err
}

func (m *SetupModel) renderDesktopPreview() string {
	if m.selections.desktopPreview == "" {
		return "  • Desktop settings: skipped (no supported preview available)\n"
	}
	state := "[ ] disabled"
	if m.selections.desktopSettings {
		state = "[x] enabled"
	}
	var commands [][]string
	if err := json.Unmarshal([]byte(m.selections.desktopPreview), &commands); err != nil {
		return "  • Desktop settings: skipped (invalid preview)\n"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "  • Desktop settings %s (press 's' to toggle):\n", state)
	for _, command := range commands {
		data, _ := json.Marshal(command)
		fmt.Fprintf(&b, "      %s\n", data)
	}
	return b.String()
}

func (m *SetupModel) applyDesktopPreview(ctx context.Context, manager configurationPluginExecutor) error {
	if !m.selections.desktopSettings || m.selections.desktopPreview == "" {
		return nil
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(m.selections.desktopPreview)))
	// Record previous values even if the plugin fails partway; restoring an
	// unchanged setting is harmless.
	m.systemUndo.changes = append(m.systemUndo.changes, m.captureDesktopSettings(ctx)...)
	return runConfigurationPlugin(ctx, manager, m.selections.desktopPlugin, desktopConfigurationRequest(hash))
}
