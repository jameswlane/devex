package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// ShellItem is a typed per-item payload accepted by tool-shell commands.
type ShellItem struct {
	ID       string   `json:"id,omitempty" devex:"describes=oh-my-zsh|powershell-modules"`
	Packages []string `json:"packages,omitempty"`
	Shell    string   `json:"shell,omitempty"`
	Action   string   `json:"action,omitempty"`
	Path     string   `json:"path,omitempty"`
}

// ShellSettings holds provider-wide settings for tool-shell commands.
type ShellSettings struct {
	SelectedShell        string          `json:"selected_shell,omitempty"`
	Shell                string          `json:"shell,omitempty"`
	Action               string          `json:"action,omitempty"`
	Theme                *string         `json:"theme,omitempty"`
	Plugins              json.RawMessage `json:"plugins,omitempty"`
	BackupDir            string          `json:"backup_dir,omitempty"`
	ConfigPath           string          `json:"config_path,omitempty"`
	PowerShellModules    json.RawMessage `json:"powershell_modules,omitempty" devex:"description=PowerShell modules to manage for the current user"`
	PowerShellRepository string          `json:"powershell_repository,omitempty" devex:"source=repository,description=Trusted PowerShellGet repository (default PSGallery)"`
}

// ShellPlugin implements the Shell configuration plugin over protocol v2.
type ShellPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[ShellItem, ShellSettings]
}

func (p *ShellPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[ShellItem, ShellSettings](info)
	prov.Handle("setup", p.handleSetup)
	prov.Handle("switch", p.handleSwitch)
	prov.Handle("config", p.handleConfig)
	prov.Handle("backup", p.handleBackup)
	prov.Handle(ohMyZshCommand, p.handleOhMyZsh)
	prov.Handle(psModulesCommand, p.handlePowerShellModules)
	prov.HandleDescribe(p.handleDescribe)
	prov.HandleSchema(p.configSchema)
	p.provider = prov
}

func (p *ShellPlugin) configSchema() map[string]any {
	doc := sdk.SchemaDocument(
		p.BasePlugin.Info().Name,
		p.BasePlugin.Info().Version,
		reflect.TypeOf(ShellItem{}),
		reflect.TypeOf(ShellSettings{}),
	)
	props, _ := doc["properties"].(map[string]any)
	settings, _ := props["settings"].(map[string]any)
	settingsProps, _ := settings["properties"].(map[string]any)
	if settingsProps != nil {
		settingsProps["powershell_modules"] = map[string]any{
			"type":        "array",
			"description": "PowerShell modules to manage for the current user",
			"items": map[string]any{
				"oneOf": []any{
					map[string]any{"type": "string"},
					map[string]any{
						"type": "object",
						"properties": map[string]any{
							"name":    map[string]any{"type": "string"},
							"version": map[string]any{"type": "string"},
						},
						"required":             []string{"name"},
						"additionalProperties": false,
					},
				},
			},
		}
	}
	return doc
}

// Info returns the plugin's protocol v2 manifest.
func (p *ShellPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *ShellPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if err := p.validateCommand(req.Command); err != nil {
		return nil, err
	}
	if !req.Options.DryRun && (req.Command == "setup" || req.Command == "backup" || req.Command == ohMyZshCommand) {
		user, err := invokingUser()
		if err != nil {
			return nil, err
		}
		if user != nil {
			return runAsInvokingUser(ctx, user, req, emitter)
		}
	}
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

// DetectCurrentShell detects the current shell from environment variables.
func (p *ShellPlugin) DetectCurrentShell() string {
	shell := os.Getenv("SHELL")
	if shell == "" {
		return "unknown"
	}

	// Git Bash on Windows sets SHELL to a path such as C:\Program Files\Git\bin\bash.exe.
	return strings.TrimSuffix(filepath.Base(shell), ".exe")
}

var (
	dangerousChars = []string{";", "&", "|", "`", "$", "(", ")", "<", ">", "\\"}
	dangerousPaths = []string{
		"/etc/passwd",
		"/etc/shadow",
		"/root/",
		"~/../../../",
	}
	maliciousPatterns = []*regexp.Regexp{
		regexp.MustCompile(`;\s*rm\s+-rf`),
		regexp.MustCompile(`&&\s*curl.*\|.*sh`),
		regexp.MustCompile(`\|\|\s*\w+`),
		regexp.MustCompile(`\$\([^)]*\)`),
		regexp.MustCompile("`[^`]*`"),
		regexp.MustCompile(`\.\./`),
	}
)

func (p *ShellPlugin) validateCommand(command string) error {
	for _, char := range dangerousChars {
		if strings.Contains(command, char) {
			return fmt.Errorf("command contains potentially dangerous character: %s", char)
		}
	}
	return nil
}

// validatePayload checks user-supplied fields in items and settings for shell
// metacharacters, dangerous paths, and injection patterns.
func (p *ShellPlugin) validatePayload(items []ShellItem, settings ShellSettings) error {
	values := []string{
		settings.SelectedShell,
		settings.Shell,
		settings.Action,
		settings.BackupDir,
		settings.ConfigPath,
	}
	for _, item := range items {
		values = append(values, item.ID, item.Shell, item.Action, item.Path)
		values = append(values, item.Packages...)
	}
	for _, val := range values {
		if val == "" {
			continue
		}
		if err := p.validateArgument(val); err != nil {
			return err
		}
	}
	return nil
}

// validateArgument validates a single string for security without echoing raw input.
func (p *ShellPlugin) validateArgument(arg string) error {
	for _, char := range dangerousChars {
		if strings.Contains(arg, char) {
			return fmt.Errorf("argument contains potentially dangerous character: %s", char)
		}
	}

	for _, path := range dangerousPaths {
		if strings.Contains(arg, path) {
			return fmt.Errorf("argument contains potentially dangerous path")
		}
	}

	for _, pattern := range maliciousPatterns {
		if pattern.MatchString(arg) {
			return fmt.Errorf("argument contains potentially malicious pattern")
		}
	}

	return nil
}
