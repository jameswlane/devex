package tryrun

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	serviceReason       = "service: no systemd in a container"
	desktopReason       = "no desktop in a container"
	settingsUnavailable = "needs credentials or settings that couldn't be checked"
	unchecked           = "ran without an error, result not checked"
)

var commands = []struct {
	match  *regexp.Regexp
	reason string
}{
	{regexp.MustCompile(`\b(systemctl|systemd-run|service|loginctl|rc-service|rc-update|update-rc\.d|chkconfig|invoke-rc\.d)\b`), serviceReason},
	{regexp.MustCompile(`\b(chsh|usermod|gpasswd|newgrp|groupadd|groupmod|addgroup|useradd|adduser)\b`), "login shell or groups: no login session in a container"},
	{regexp.MustCompile(`\b(gsettings|dconf|kwriteconfig\w*|xdg-settings|gnome-extensions|plasmashell|xrandr)\b`), desktopReason},
	{regexp.MustCompile(`\b(xdg-open|gnome-open|kde-open\w*|gtk-launch)\b`), "no display in a container"},
	{regexp.MustCompile(`\b(modprobe|insmod|rmmod|sysctl|reboot|shutdown|poweroff|dkms|update-initramfs|nvidia-smi)\b`), "the container shares this computer's kernel"},
	{regexp.MustCompile(`\b(docker|dockerd)\b`), "no Docker socket in a container"},
}

func unsupported(text string) string {
	for _, c := range commands {
		if c.match.MatchString(text) {
			return c.reason
		}
	}
	return ""
}

type planner struct {
	Spec
	*inputs
	settings config.CrossPlatformSettings
	schemas  *pluginschema.Store
	used     map[string]bool
	secrets  []map[string]string
}

func plugin(opt types.InstallOption) string {
	if types.InstallsWithoutPlugin(opt.Provider) {
		return ""
	}
	return types.InstallPluginName(opt.Provider, opt.InstallCommand())
}

func sensitive(value any) bool {
	data, err := json.Marshal(value)
	return err != nil || credentialsURL.Match(data) || privateKey.Match(data) || secretField.Match(data)
}

var secretField = regexp.MustCompile(`(?i)("(password|passwd|token|secret|api[_-]?key|access[_-]?token|authorization|private[_-]?key)"\s*:\s*"[^"]+|--[\w-]*(password|token|secret|api-key)[= ]|[?&](token|password|api_key)=)`)

func (p *planner) marked(schema map[string]any, value map[string]any) bool {
	data, err := json.Marshal(value)
	var normalized any
	if err != nil || json.Unmarshal(data, &normalized) != nil {
		return true
	}
	return p.remember(normalized, pluginschema.Redact(schema, normalized))
}

// AuditRedactor also needs the values whose names only the plugin knows.
func (p *planner) remember(raw, masked any) bool {
	hide := masked == pluginschema.RedactedValue
	switch v := raw.(type) {
	case string:
		if hide && v != "" {
			p.secrets = append(p.secrets, map[string]string{"secret": v})
			return true
		}
	case map[string]any:
		fields, _ := masked.(map[string]any)
		found := false
		for key, item := range v {
			child := fields[key]
			if hide {
				child = pluginschema.RedactedValue
			}
			found = p.remember(item, child) || found
		}
		return found
	case []any:
		values, _ := masked.([]any)
		found := false
		for i, item := range v {
			var child any
			if hide {
				child = pluginschema.RedactedValue
			} else if i < len(values) {
				child = values[i]
			}
			found = p.remember(item, child) || found
		}
		return found
	default:
		return hide && raw != nil
	}
	return false
}

func (p *planner) settingsReason(ctx context.Context, name string) string {
	block := p.settings.Plugins[name]
	if len(block) == 0 {
		return ""
	}
	doc, err := p.schemas.Load(ctx, name)
	if err != nil || doc.Settings == nil {
		p.remember(block, pluginschema.RedactedValue)
		return settingsUnavailable
	}
	if p.remember(block, pluginschema.NewChecker(p.schemas).SecretsOf(ctx, name, block)) || sensitive(block) {
		return settingsUnavailable
	}
	return ""
}

func (p *planner) reason(ctx context.Context, opt types.InstallOption) string {
	switch opt.Provider {
	case "docker":
		return "runs in Docker, which the container can't use"
	case "snap", "flatpak":
		return opt.Provider + " needs system services or extra rights"
	case "script":
		if reason := unsupported(opt.InstallCommand()); reason != "" {
			return reason
		}
	}
	if installers.IsLinuxDockerOption(opt) {
		return "Docker needs a running daemon"
	}
	if sensitive(opt.Config) {
		return settingsUnavailable
	}
	name := plugin(opt)
	if name != "" {
		if why := p.settingsReason(ctx, name); why != "" {
			return why
		}
		doc, err := p.schemas.Load(ctx, name)
		if err == nil && doc.Item != nil {
			if p.marked(doc.Item, opt.Config) {
				return settingsUnavailable
			}
		} else if !publicSection(opt) {
			return settingsUnavailable
		}
		if opt.Provider == types.InstallMethodPlugin && pluginschema.NewChecker(p.schemas).RedactCommand(ctx, opt.InstallCommand()) != opt.InstallCommand() {
			return settingsUnavailable
		}
	}
	for _, h := range opt.Hooks.PreInstall {
		if h.Shell != "" {
			if reason := hookReason(h); reason != "" {
				return "pre-install step: " + reason
			}
		}
	}
	return ""
}

// Without a schema only the conventional package and download fields are
// understood. A missing plugin can still be fetched in the container.
func publicSection(opt types.InstallOption) bool {
	for key, value := range opt.Config {
		switch key {
		case "packages", "url", "installed_binary", "installed_ids", "checksum", "sha256":
		case "options":
			options, ok := value.(map[string]any)
			if !ok {
				return false
			}
			for k := range options {
				switch k {
				case "uninstall_command", "version", "cleanup_files", "upgrade_command":
				case "command":
					if opt.Provider != types.InstallMethodPlugin {
						return false
					}
				default:
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}

func hookReason(h types.InstallCommand) string {
	if h.SystemdUser != nil {
		return h.SystemdUser.Unit + " " + serviceReason
	}
	if sensitive(h) {
		return settingsUnavailable
	}
	return unsupported(h.Shell)
}

func (p *planner) hooks(name, stage string, hooks []types.InstallCommand) []types.InstallCommand {
	var kept []types.InstallCommand
	blocked := false
	for i, h := range hooks {
		why := hookReason(h)
		if h.Shell != "" {
			if blocked {
				why = "comes after a step that can't be tried"
			}
			blocked = why != ""
		}
		if why == "" && h.Copy != nil {
			copyHook := *h.Copy
			copyHook.Source, why = p.copy(copyHook.Source)
			h.Copy = &copyHook
		}
		p.add(name, stage, i, why)
		if why == "" {
			step := &p.Steps[len(p.Steps)-1]
			step.Index = len(kept)
			step.Unchecked = h.Shell != "" || h.Sleep > 0
			kept = append(kept, h)
		}
	}
	return kept
}

func (p *planner) apps(ctx context.Context, apps []types.CrossPlatformApp) {
	omitted := map[string]string{}
	for _, a := range apps {
		omitted[a.Name] = p.reason(ctx, a.SelectedOption())
	}
	blockDependents(apps, omitted)
	for _, a := range apps {
		name := a.Name
		opt := a.SelectedOption().Clone()
		if reason := omitted[name]; reason != "" {
			p.add(name, Install, 0, reason)
			continue
		}
		start := len(p.Steps)
		p.add(name, Install, 0, "")
		if len(opt.Themes) > 0 {
			p.add(name, "theme", 0, "theme: "+desktopReason)
			opt.Themes = nil
		}
		opt.Hooks.PreInstall = p.hooks(name, Pre, opt.Hooks.PreInstall)
		opt.Hooks.PostInstall = p.hooks(name, Post, opt.Hooks.PostInstall)
		files := opt.ConfigFiles
		opt.ConfigFiles = nil
		for i, f := range files {
			src, why := p.copy(f.Source)
			p.add(name, File, i, why)
			if why == "" {
				p.Steps[len(p.Steps)-1].Index = len(opt.ConfigFiles)
				f.Source = src
				opt.ConfigFiles = append(opt.ConfigFiles, f)
			}
		}
		if opt.CheckConfigMethod() != nil || opt.Provider == "curlpipe" && opt.DownloadURL() == "" && len(opt.Packages()) == 0 && opt.Hooks.IsEmpty() {
			p.Steps[start].Skip = "no installation steps left to try"
			continue
		}
		if scriptURL(opt) != "" {
			p.add(name, Script, 0, "")
		}
		p.add(name, Services, 0, "")
		p.Apps = append(p.Apps, application(a, opt))
	}
	p.pruneDependents(apps)
}

// Even a partial skip (for example, a daemon's service hook) can
// leave a prerequisite unusable. Keep its own remaining work.
func (p *planner) pruneDependents(apps []types.CrossPlatformApp) {
	incomplete := map[string]string{}
	for _, s := range p.Steps {
		if s.Skip != "" {
			incomplete[s.Group] = s.Skip
		}
	}
	blockDependents(apps, incomplete)
	blocked := map[string]string{}
	for name, deps := range types.InRunDependencies(apps) {
		for _, dep := range deps {
			if incomplete[dep] != "" {
				blocked[name] = "requires " + dep + ", which can't be tried"
				break
			}
		}
	}
	for i, s := range p.Steps {
		if why := blocked[s.Group]; why != "" && s.Skip == "" {
			p.Steps[i].Skip = why
		}
	}
	p.Apps = slices.DeleteFunc(p.Apps, func(a Application) bool { return blocked[a.App.Name] != "" })
	needed := map[string]bool{}
	for _, a := range p.Apps {
		opt := a.App.SelectedOption()
		p.use(plugin(opt))
		for _, f := range opt.ConfigFiles {
			needed[f.Source] = true
		}
		for _, hooks := range [][]types.InstallCommand{opt.Hooks.PreInstall, opt.Hooks.PostInstall} {
			for _, h := range hooks {
				if h.Copy != nil {
					needed[h.Copy.Source] = true
				}
			}
		}
	}
	for i := len(p.files) - 1; i >= 0; i-- {
		if !needed[p.files[i].Path] {
			p.files = slices.Delete(p.files, i, i+1)
			p.labels = slices.Delete(p.labels, i, i+1)
		}
	}
}

func (p *planner) use(name string) {
	if name == "" {
		return
	}
	p.used[name] = true
	if block := p.settings.Plugins[name]; len(block) > 0 {
		p.Plugins[name] = block
	}
}

func (p *planner) local(ctx context.Context, l setup.LocalSetup) {
	step := func(group, kind, name string, value any) bool {
		reason := p.settingsReason(ctx, name)
		if sensitive(value) {
			reason = settingsUnavailable
		}
		p.add(group, kind, 0, reason)
		if reason != "" {
			return false
		}
		p.use(name)
		return true
	}
	if l.ConfigureShell {
		l.ConfigureShell = step("Shell", Shell, "tool-shell", l.Shell)
	}
	if l.OhMyZsh && !step("Oh My Zsh", Zsh, "tool-shell", append([]string{l.Theme}, l.Plugins...)) {
		l.OhMyZsh = false
		l.Theme = ""
		l.Plugins = nil
	}
	if len(l.Git) > 0 || l.Name != "" || l.Email != "" {
		if !step("Git", Git, "tool-git", l.Git) {
			l.Git = nil
			l.Name = ""
			l.Email = ""
		}
	}
	if len(l.Agents) > 0 {
		if p.settings.Agents.IsConfigured() {
			p.add("AI agents", Agents, 0, "setup leaves existing agent settings unchanged")
			l.Agents = nil
		} else if !step("AI agents", Agents, "tool-agents", l.Agents) {
			l.Agents = nil
		}
	}
	if l.Host != "" {
		p.add(l.Host, "sign-in", 0, "sign-in and SSH key upload: no tokens or keys")
	}
	if len(p.settings.Dotfiles.SSH) > 0 {
		p.add("SSH", "keys", 0, "SSH keys can't be copied or uploaded")
	}
	if theme := p.settings.Dotfiles.GlobalTheme; theme != "" {
		p.add("Theme", "theme", 0, theme+": "+desktopReason)
	}
	p.desktop("GNOME", p.settings.DesktopEnvironments.GNOME)
	p.desktop("KDE", p.settings.DesktopEnvironments.KDE)
	p.Setup = l
}

func (p *planner) desktop(name string, d config.DesktopEnvConfig) {
	n := len(d.Dock)
	for _, group := range d.Settings {
		n += max(1, len(group.Settings))
	}
	if n > 0 {
		p.add(name, "desktop", 0, fmt.Sprintf("%d desktop settings: %s", n, desktopReason))
	}
	for i, e := range d.Extensions {
		p.add(name, "extension", i, "extension "+e.ID+": "+desktopReason)
	}
	for i, t := range d.Themes {
		p.add(name, "theme", i, "theme "+t.Name+": "+desktopReason)
	}
}
