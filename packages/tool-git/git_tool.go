package main

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// GitItem is a typed per-item payload accepted by tool-git commands.
type GitItem struct {
	Unset     bool     `json:"unset,omitempty"`
	ID        string   `json:"id,omitempty"`
	Packages  []string `json:"packages,omitempty"`
	Name      string   `json:"name,omitempty"`
	Email     string   `json:"email,omitempty"`
	Alias     string   `json:"alias,omitempty"`
	Command   string   `json:"command,omitempty"`
	Key       string   `json:"key,omitempty"`
	Value     string   `json:"value,omitempty"`
	Installed string   `json:"installed,omitempty"`
}

// GitSettings holds provider-wide settings for tool-git commands.
type GitSettings struct {
	sdk.SettingsBase
	Settings map[string]json.RawMessage `json:"settings,omitempty" devex:"keys=^[A-Za-z0-9][A-Za-z0-9-]*(\\.[^\\x00-\\x1f\\x7f-\\x9f]+)?\\.[A-Za-z][A-Za-z0-9-]*$"`
	Name     string                     `json:"name,omitempty"`
	Email    string                     `json:"email,omitempty"`
	Defaults bool                       `json:"defaults,omitempty"`
	Mode     string                     `json:"mode,omitempty"`
	Path     string                     `json:"path,omitempty"`
	Apply    bool                       `json:"apply,omitempty"`
	Alias    string                     `json:"alias,omitempty"`
	Command  string                     `json:"command,omitempty"`
	Aliases  map[string]string          `json:"aliases,omitempty"`
}

// GitPlugin implements the Git configuration plugin over protocol v2.
type GitPlugin struct {
	*sdk.BasePlugin
	provider *sdk.Provider[GitItem, GitSettings]
}

func (p *GitPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[GitItem, GitSettings](info)
	prov.Handle("identity", p.handleIdentity)
	prov.Handle("excludes-file", p.handleExcludesFile)
	prov.Handle("ssh", p.handleSSH)
	prov.Handle("config", p.handleConfig)
	prov.Handle("aliases", p.handleAliases)
	prov.Handle("status", p.handleStatus)
	prov.Handle("setup", p.handleSetup)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *GitPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.BasePlugin.Info()
}

// Schema exposes the typed item and settings definitions over protocol v2.
func (p *GitPlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	return p.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *GitPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emitter *sdk.EventEmitter) ([]sdk.Result, error) {
	if err := p.validateCommand(req.Command); err != nil {
		return nil, err
	}
	if p.provider == nil {
		p.initProvider(p.BasePlugin.Info())
	}
	req.Options.StrictSettings = true
	if req.Command == "ssh" {
		// An SSH key always belongs to the invoking user, even with --scope=system.
		req.Options.Scope = ""
		if results, handled, err := sdk.RunAsInvokingUser(ctx, req, emitter); handled || err != nil {
			return results, err
		}
	}
	return p.provider.ExecuteRequest(ctx, req, emitter)
}

func (p *GitPlugin) ensureGitAvailable() error {
	if !sdk.CommandExists("git") {
		return fmt.Errorf("git is not installed on this system")
	}
	return nil
}

func validateIsInstalledItems(items []GitItem) error {
	if len(items) == 0 {
		return nil
	}
	if len(items) > 1 {
		return fmt.Errorf("is-installed only checks git")
	}
	item := items[0]
	if item.ID != "git" {
		return fmt.Errorf("is-installed only checks git")
	}
	if len(item.Packages) > 1 || (len(item.Packages) == 1 && item.Packages[0] != "git") {
		return fmt.Errorf("is-installed only checks git")
	}
	return nil
}

func (p *GitPlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []GitItem, _ GitSettings) ([]sdk.Result, error) {
	if err := validateIsInstalledItems(items); err != nil {
		return nil, err
	}
	if !sdk.CommandExists("git") {
		return []sdk.Result{{Item: "git", Status: sdk.StatusNotInstalled}}, nil
	}
	combined, err := sdk.NewCommandContext(ctx, "git", "--version").CombinedOutput()
	output := strings.TrimSpace(string(combined))
	if err != nil {
		// Neither installed nor missing: "installed" would let callers rely on
		// this Git, and "not_installed" would let them install over it.
		message := fmt.Sprintf("git is installed but can't run: %v", err)
		if output != "" {
			message += ": " + output
		}
		return []sdk.Result{{Item: "git", Status: sdk.StatusFailed, Error: message}}, nil
	}
	return []sdk.Result{{
		Item:    "git",
		Status:  sdk.StatusInstalled,
		Version: output,
	}}, nil
}

func (p *GitPlugin) handleDescribe(_ context.Context, _ *sdk.CommandContext, targetCommand string, items []GitItem, settings GitSettings) (sdk.Description, error) {
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "tool-git",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case "identity":
		plan, err := identityPlan(items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, change := range plan {
			action := "Set"
			if change.Unset {
				action = "Unset"
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionFile, Target: "git config --global " + change.Key, Scope: sdk.ScopeUser, Detail: action + " global Git " + change.Key})
		}
		desc.AlreadySatisfied = len(plan) == 0
		return desc, nil
	case "config", "setup":
		if err := validateIdentityItems(targetCommand, items, settings); err != nil {
			return sdk.Description{}, err
		}
		if targetCommand == "setup" {
			pairs, err := p.setupSettings(settings)
			if err != nil {
				return sdk.Description{}, err
			}
			for _, pair := range pairs {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionFile, Target: "git config --global " + pair.name, Scope: sdk.ScopeUser, Detail: "Set missing global Git " + pair.name})
			}
		}
		fullName, email := p.resolveSetupIdentity(items, settings)
		if fullName != "" {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: "git config --global user.name",
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Set global Git user.name to %s", fullName),
			})
		}
		if email != "" {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: "git config --global user.email",
				Scope:  sdk.ScopeUser,
				Detail: fmt.Sprintf("Set global Git user.email to %s", email),
			})
		}
		if settings.Defaults {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: "git config --global (defaults)",
				Scope:  sdk.ScopeUser,
				Detail: "Apply missing recommended global Git settings",
			})
		}
		if len(desc.Actions) == 0 {
			desc.AlreadySatisfied = true
		}
		return desc, nil
	case "aliases":
		for _, pair := range p.extractCustomAliases(items, settings) {
			detail := fmt.Sprintf("Set Git alias %s", pair.name)
			if settings.Defaults {
				detail = fmt.Sprintf("Set Git alias %s if missing", pair.name)
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: "alias." + pair.name,
				Scope:  sdk.ScopeUser,
				Detail: detail,
			})
		}
		if settings.Defaults {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: "git config --global alias.*",
				Scope:  sdk.ScopeUser,
				Detail: "Install missing recommended Git aliases",
			})
		}
		if len(desc.Actions) == 0 {
			desc.AlreadySatisfied = true
		}
		return desc, nil
	case "ssh":
		if len(items) > 0 {
			return sdk.Description{}, fmt.Errorf("ssh takes no arguments; use --mode and --path")
		}
		if settings.Mode == "generate" {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionFile,
				Target: settings.Path,
				Scope:  sdk.ScopeUser,
				Detail: "Generate unencrypted Ed25519 SSH key pair",
			})
		} else {
			desc.AlreadySatisfied = true
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

var dangerousChars = []string{";", "&", "|", "`", "$", "(", ")", "<", ">", "\\"}

var maliciousPatterns = []*regexp.Regexp{
	regexp.MustCompile(`;\s*rm\s+-rf`),
	regexp.MustCompile(`&&\s*curl.*\|.*sh`),
	regexp.MustCompile(`\|\|\s*\w+`),
	regexp.MustCompile(`\$\([^)]*\)`),
	regexp.MustCompile("`[^`]*`"),
}

func (p *GitPlugin) validateCommand(command string) error {
	for _, char := range dangerousChars {
		if strings.Contains(command, char) {
			return fmt.Errorf("command contains potentially dangerous character: %s", char)
		}
	}
	return nil
}

// validateValues checks user-supplied string values for shell metacharacters
// and injection patterns without echoing raw values in errors.
func (p *GitPlugin) validateValues(values ...string) error {
	for _, value := range values {
		for _, char := range dangerousChars {
			if strings.Contains(value, char) {
				return fmt.Errorf("argument contains potentially dangerous character: %s", char)
			}
		}
		if err := p.validateArgument(value); err != nil {
			return err
		}
	}
	return nil
}

// validateArgument validates an individual string for malicious patterns
// without leaking the raw input in the returned error.
func (p *GitPlugin) validateArgument(arg string) error {
	for _, pattern := range maliciousPatterns {
		if pattern.MatchString(arg) {
			return fmt.Errorf("argument contains potentially malicious pattern")
		}
	}
	return nil
}
