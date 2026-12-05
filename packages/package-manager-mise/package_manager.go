package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// MiseItem is the per-item payload accepted by the Mise plugin.
type MiseItem struct {
	sdk.PackagesItem
	Global bool   `json:"global,omitempty"`
	Local  bool   `json:"local,omitempty"`
	Query  string `json:"query,omitempty"`
}

func (i MiseItem) effectiveTools() []string {
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i MiseItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.Query
}

// MiseSettings holds provider-wide settings for Mise commands.
type MiseSettings struct {
	Global   bool   `json:"global,omitempty"`
	Local    bool   `json:"local,omitempty"`
	All      bool   `json:"all,omitempty"`
	Current  bool   `json:"current,omitempty"`
	Outdated bool   `json:"outdated,omitempty"`
	Query    string `json:"query,omitempty"`
}

// MisePlugin implements Mise development tool version manager functionality over protocol v2.
type MisePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[MiseItem, MiseSettings]
	logger   sdk.Logger
}

// InitLogger sets the logger for the plugin.
func (m *MisePlugin) InitLogger(logger sdk.Logger) {
	if logger != nil {
		m.logger = logger
	}
}

func (m *MisePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[MiseItem, MiseSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, m.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, m.handleInstall)
	prov.Handle(sdk.CommandUninstall, m.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, m.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, m.handleUpgrade)
	prov.Handle(sdk.CommandList, m.handleList)
	prov.Handle("update", m.handleUpdate)
	prov.Handle("search", m.handleSearch)
	prov.HandleDescribe(m.handleDescribe)
	m.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (m *MisePlugin) Info() sdk.PluginInfo {
	if m.provider != nil {
		return m.provider.Info()
	}
	return m.PackageManagerPlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (m *MisePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if m.provider == nil {
		m.initProvider(m.PackageManagerPlugin.Info())
	}
	if m.logger == nil {
		m.logger = sdk.NewDefaultLogger(false)
	}
	// The mise.run installer puts mise in ~/.local/bin, which a fresh login
	// session often lacks on PATH. Find it there so the steps after
	// ensure-installed can run in the same DevEx invocation.
	addUserBinToPath()
	return m.provider.ExecuteRequest(ctx, req, emit)
}

func (m *MisePlugin) checkAvailable() error {
	if !m.IsAvailable() {
		return fmt.Errorf("mise is not available on this system")
	}
	return nil
}

// addUserBinToPath prepends ~/.local/bin to PATH when mise is installed there
// but is not already reachable on PATH.
func addUserBinToPath() {
	if sdk.CommandExists("mise") {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	userBin := filepath.Join(home, ".local", "bin")
	if info, err := os.Stat(filepath.Join(userBin, "mise")); err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return
	}
	_ = os.Setenv("PATH", userBin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
