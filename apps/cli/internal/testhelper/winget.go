package testhelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// startEnv is the environment from before a spec isolates the home folder. Go
// would otherwise download its modules there, as files the cleanup can't delete.
var startEnv = os.Environ()

// BuildOldWinget builds a package-only plugin for commands and TUI specs.
func BuildOldWinget(ctx context.Context, dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", Executable(dir, "devex-plugin-package-manager-winget"), "../testhelper/testdata/oldwinget") //nolint:gosec // fixed fixture in this repository
	cmd.Env = startEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("build fixture: %s: %w", out, err)
	}
	return nil
}

// WingetSource exposes just enough of an installed plugin to check whether a
// preview reaches describe with a compatible item schema.
type WingetSource struct {
	store    *pluginschema.Store
	studio   bool
	Describe func(string, sdk.Request) (sdk.Description, error)
}

func NewWingetSource(home string, studio bool) *WingetSource {
	w := &WingetSource{studio: studio}
	w.store = pluginschema.NewStore(home, w)
	return w
}

func (w *WingetSource) Schemas() *pluginschema.Store { return w.store }
func (*WingetSource) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{"package-manager-winget": {PluginInfo: sdk.PluginInfo{Name: "package-manager-winget", Version: "1.0.0", Commands: []sdk.PluginCommand{{Name: sdk.CommandIsInstalled}}}}}
}
func (w *WingetSource) RunInstalledPlugin(_ context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	if req.Command != sdk.CommandSchema {
		return sdk.Response{Results: []sdk.Result{{Item: "IDE", Status: sdk.StatusInstalled}}}, nil
	}
	properties := map[string]any{"id": map[string]string{"type": "string"}, "packages": map[string]string{"type": "array"}}
	if w.studio {
		properties["visual_studio"] = map[string]string{"type": "object"}
	}
	data, err := json.Marshal(map[string]any{"properties": map[string]any{"item": map[string]any{"type": "object", "properties": properties, "additionalProperties": false}}})
	return sdk.Response{Results: []sdk.Result{{Data: data, Status: sdk.StatusInstalled}}}, err
}
func (w *WingetSource) DescribePlugin(_ context.Context, name string, req sdk.Request) (sdk.Description, error) {
	if w.Describe == nil {
		return sdk.Description{}, errors.New("unexpected describe call")
	}
	return w.Describe(name, req)
}
