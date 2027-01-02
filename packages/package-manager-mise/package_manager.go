package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// MiseToolSpec describes one structured tool entry managed by mise.
type MiseToolSpec struct {
	Tool            string            `json:"tool" devex:"required,source=tool,prefix=backend,options=backend_options,description=Mise tool name or backend package identifier"`
	Version         string            `json:"version,omitempty" devex:"description=Tool version or alias such as lts or latest"`
	Backend         string            `json:"backend,omitempty" devex:"enum=aqua|cargo|github|go|npm|pipx|ubi,description=Mise backend prefix for non-core tools"`
	BackendOptions  map[string]string `json:"backend_options,omitempty" devex:"description=Inline mise tool options such as python=3.12"`
	KeepOnUninstall bool              `json:"keep_on_uninstall,omitempty" devex:"description=Keep this prerequisite runtime installed when uninstalling the item"`
}

// ToolKey returns the unversioned canonical tool identifier ([backend:]tool)
// used by mise unuse, mise ls --json, and upgrade matching.
func (s MiseToolSpec) ToolKey() (string, error) {
	if err := validateMiseToolSpec(s); err != nil {
		return "", err
	}
	if s.Backend != "" {
		return s.Backend + ":" + s.Tool, nil
	}
	return s.Tool, nil
}

// Format renders the structured tool entry as a validated mise CLI tool spec:
// [backend:]tool[[k=v,...]][@version].
func (s MiseToolSpec) Format() (string, error) {
	key, err := s.ToolKey()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(key)
	if len(s.BackendOptions) > 0 {
		keys := make([]string, 0, len(s.BackendOptions))
		for k := range s.BackendOptions {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('[')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(s.BackendOptions[k])
		}
		b.WriteByte(']')
	}
	if s.Version != "" {
		b.WriteByte('@')
		b.WriteString(s.Version)
	}
	return b.String(), nil
}

// UpgradeTarget returns the argument passed to `mise upgrade`: pinned versions
// (anything other than "" or "latest") keep their @version prefix so mise
// upgrades within that prefix; latest/unversioned specs pass the tool key.
func (s MiseToolSpec) UpgradeTarget() (string, error) {
	key, err := s.ToolKey()
	if err != nil {
		return "", err
	}
	if s.Version != "" && s.Version != "latest" {
		return key + "@" + s.Version, nil
	}
	return key, nil
}

// MiseRuntimeDep describes a native shared library required by a tool before
// installation (for example libatomic.so.1 for Node 25+ on Linux).
type MiseRuntimeDep struct {
	Library  string            `json:"library" devex:"required,description=Shared library soname checked before installing"`
	OS       string            `json:"os,omitempty" devex:"enum=linux|darwin|windows,description=Operating system where this runtime dependency applies"`
	Packages map[string]string `json:"packages" devex:"required,description=System package name per native package manager (apt|dnf|zypper)"`
}

// MiseItem is the structured per-item payload accepted by the Mise plugin.
type MiseItem struct {
	ID          string           `json:"id,omitempty" devex:"operands=install:tool|ensure-installed:tool|upgrade:tool,describes=install|ensure-installed,description=Identifier the plugin reports results under"`
	Tools       []MiseToolSpec   `json:"tools,omitempty" devex:"description=Ordered list of mise tools managed by this item"`
	Global      *bool            `json:"global,omitempty" devex:"description=Manage tools in global mise config when true or project local config when false"`
	RuntimeDeps []MiseRuntimeDep `json:"runtime_deps,omitempty" devex:"description=Native shared libraries required by these tools before installation"`
	Query       string           `json:"query,omitempty" devex:"description=Search query string"`
}

func (i MiseItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if len(i.Tools) > 0 {
		if formatted, err := i.Tools[0].Format(); err == nil {
			return formatted
		}
		return i.Tools[0].Tool
	}
	return i.Query
}

// resolveTools returns the structured tools declared on the item, or parses
// item.ID when invoked via positional CLI operands (`devex plugin run` or
// template plugin steps).
func (i MiseItem) resolveTools() ([]MiseToolSpec, error) {
	if i.Tools != nil && len(i.Tools) == 0 {
		return nil, fmt.Errorf("item %q lists no tools", i.ID)
	}
	if len(i.Tools) > 0 {
		for _, spec := range i.Tools {
			if err := validateMiseToolSpec(spec); err != nil {
				return nil, fmt.Errorf("invalid tool specification %q: %w", spec.Tool, err)
			}
		}
		return i.Tools, nil
	}
	if strings.TrimSpace(i.ID) != "" {
		spec, err := parseToolOperand(i.ID)
		if err != nil {
			return nil, fmt.Errorf("invalid tool specification '%s': %w", i.ID, err)
		}
		return []MiseToolSpec{spec}, nil
	}
	return nil, fmt.Errorf("no tools specified")
}

// primaryTools returns the tools owned by this item, excluding prerequisite
// runtimes marked keep_on_uninstall. It is empty when every tool is kept.
func (i MiseItem) primaryTools() ([]MiseToolSpec, error) {
	all, err := i.resolveTools()
	if err != nil {
		return nil, err
	}
	primary := make([]MiseToolSpec, 0, len(all))
	for _, spec := range all {
		if !spec.KeepOnUninstall {
			primary = append(primary, spec)
		}
	}
	return primary, nil
}

// MiseWriteTargets configures where mise writes global tool pins.
type MiseWriteTargets struct {
	Tools string `json:"tools,omitempty" devex:"description=Global mise config file path written by mise use --global and edited on uninstall"`
}

// MiseSettings holds provider-wide settings and command flags for Mise.
type MiseSettings struct {
	sdk.SettingsBase
	Settings           map[string]any    `json:"settings,omitempty" devex:"source=url,keys=^[a-zA-Z][a-zA-Z0-9_]*(\\.[a-zA-Z][a-zA-Z0-9_]*)*$,description=Mise settings forwarded via MISE_* environment variables"`
	WriteTargets       *MiseWriteTargets `json:"write_targets,omitempty" devex:"description=Global mise config file targets for tool pins"`
	TrustedConfigPaths []string          `json:"trusted_config_paths,omitempty" devex:"description=Directories whose mise config files are automatically trusted"`
	ShellActivation    *bool             `json:"shell_activation,omitempty" devex:"description=Configure shell activation during ensure-installed (defaults to true)"`
	Global             *bool             `json:"global,omitempty" devex:"description=Target global mise config (defaults to true)"`
	All                bool              `json:"all,omitempty" devex:"description=Show all available versions in list"`
	Current            bool              `json:"current,omitempty" devex:"description=Show only currently active versions in list"`
	Outdated           bool              `json:"outdated,omitempty" devex:"description=Show outdated tools in list"`
	Query              string            `json:"query,omitempty" devex:"description=Search query string"`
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
	prov.HandleItemFromOperand(func(operand string) (any, error) {
		spec, err := parseToolOperand(operand)
		if err != nil {
			return nil, err
		}
		return MiseItem{Tools: []MiseToolSpec{spec}}, nil
	})
	prov.Handle(sdk.CommandInstall, m.handleInstall)
	prov.Handle(sdk.CommandUninstall, m.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, m.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, m.handleUpgrade)
	prov.Handle(sdk.CommandList, m.handleList)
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

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (m *MisePlugin) Schema() map[string]any {
	if m.provider == nil {
		m.initProvider(m.PackageManagerPlugin.Info())
	}
	return m.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (m *MisePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if m.provider == nil {
		m.initProvider(m.PackageManagerPlugin.Info())
	}
	if m.logger == nil {
		m.logger = sdk.NewDefaultLogger(false)
	}
	req, err := m.installRuntimeDepsAsRoot(ctx, req)
	if err != nil {
		return nil, err
	}
	if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emit); handled || err != nil {
		return results, err
	}
	// mise's official installer puts mise in ~/.local/bin, which a fresh login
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

// addUserBinToPath prepends the directory an installer put mise in when mise
// is installed there but not yet reachable on PATH: ~/.local/bin for mise's
// official install.sh (and install.ps1 on Windows), and on Windows winget's per-user Links
// or package directory, which installers add to the user PATH only for new
// terminals.
func addUserBinToPath() {
	if sdk.CommandExists("mise") {
		return
	}
	dir := miseInstallDir()
	if dir == "" {
		return
	}
	_ = os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// miseInstallDir returns the directory holding an installed mise that PATH
// may not include yet, or "" when there is none.
func miseInstallDir() string {
	if targetOS == "windows" {
		var dirs []string
		// mise's PowerShell installer puts mise.exe in ~\.local\bin and updates
		// the user PATH only for new terminals. Check it before winget dirs.
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			dirs = append(dirs, filepath.Join(home, ".local", "bin"))
		}
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			// winget links portable packages into Links, or, when it can't create
			// the link, puts the package's own bin directory on PATH instead.
			winget := filepath.Join(local, "Microsoft", "WinGet")
			dirs = append(dirs, filepath.Join(winget, "Links"))
			if pkgs, err := filepath.Glob(filepath.Join(winget, "Packages", "jdx.mise_*", "mise", "bin")); err == nil {
				dirs = append(dirs, pkgs...)
			}
		}
		for _, dir := range dirs {
			if info, err := os.Stat(filepath.Join(dir, "mise.exe")); err == nil && !info.IsDir() { // #nosec G703 -- only checks the folders mise's installers use
				return dir
			}
		}
		return ""
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	userBin := filepath.Join(home, ".local", "bin")
	if info, err := os.Stat(filepath.Join(userBin, "mise")); err != nil || info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return ""
	}
	return userBin
}
