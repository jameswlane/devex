package tryrun

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	"gopkg.in/ini.v1"
)

func (j *Journal) Configure(ctx context.Context, plugins *bootstrap.PluginBootstrap, settings config.CrossPlatformSettings) error {
	l := j.Spec.Setup
	for _, step := range j.Spec.Steps {
		if step.Skip != "" || appStep(step.Kind) {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var err error
		var proof string
		switch step.Kind {
		case Shell:
			err = l.ApplyShell(ctx, plugins)
			if shellPresent(settings.HomeDir, l.Shell) {
				proof = l.Shell + " startup file configured"
			}
		case Zsh:
			err = l.ApplyOhMyZsh(ctx, plugins)
			if zshPresent(settings.HomeDir) {
				proof = "installed and loaded in .zshrc"
			}
		case Git:
			err = l.ApplyGit(ctx, plugins)
			if err == nil {
				proof = gitProof(ctx, settings.HomeDir, l)
			}
		case Agents:
			if !slices.ContainsFunc(l.Agents, func(name string) bool { return j.Installed[name] }) {
				j.record(step, NotTried, "none of the agents was installed")
				continue
			}
			err = l.ApplyAgents(ctx, plugins, settings, j.Installed)
			if l.AgentsConfigured(settings, j.Installed) {
				proof = "agents.yaml written and applied"
			}
		default:
			continue
		}
		switch {
		case err != nil:
			j.record(step, Failed, err.Error())
		case proof == "":
			j.record(step, NotTried, unchecked)
		default:
			j.record(step, Worked, proof)
		}
	}
	return j.err
}

func shellPresent(home, shell string) bool {
	path := map[string]string{"bash": ".bashrc", "zsh": ".zshrc", "fish": ".config/fish/config.fish"}[shell]
	if path == "" {
		return false
	}
	ok, entries, err := managed.Read(filepath.Join(home, path))
	return ok && err == nil && slices.Contains(entries, "# DevEx Shell Configuration")
}

func zshPresent(home string) bool {
	_, err := os.Stat(filepath.Join(home, ".oh-my-zsh", "oh-my-zsh.sh"))
	data, readErr := fs.ReadFile(os.DirFS(home), ".zshrc")
	return err == nil && readErr == nil && strings.Contains(string(data), "oh-my-zsh.sh")
}

func gitProof(ctx context.Context, home string, l setup.LocalSetup) string {
	count := 0
	if l.Name != "" || l.Email != "" {
		identity, err := gitplugin.ReadIdentity(ctx)
		if err != nil || l.Name != "" && (!identity.NameSet || identity.Name != l.Name) || l.Email != "" && (!identity.EmailSet || identity.Email != l.Email) {
			return ""
		}
		if l.Name != "" {
			count++
		}
		if l.Email != "" {
			count++
		}
	}
	want := map[string]string{}
	for _, cfg := range l.Git {
		maps.Copy(want, cfg.Settings)
		for name, value := range cfg.Aliases {
			want["alias."+name] = value
		}
	}
	if len(want) > 0 {
		// tool-git exposes identity reads only. Verify other values in the
		// global file written in this fresh home, declining ambiguous values.
		file, err := ini.LoadSources(ini.LoadOptions{InsensitiveKeys: true, AllowShadows: true, IgnoreInlineComment: false}, filepath.Join(home, ".gitconfig"))
		if err != nil {
			return ""
		}
		for key, value := range want {
			section, name, ok := strings.Cut(key, ".")
			if !ok {
				return ""
			}
			if i := strings.LastIndexByte(name, '.'); i >= 0 {
				section += ` "` + name[:i] + `"`
				name = name[i+1:]
			}
			group, err := file.GetSection(section)
			if err != nil {
				return ""
			}
			field, err := group.GetKey(name)
			if err != nil || !slices.Equal(field.ValueWithShadows(), []string{value}) {
				return ""
			}
			count++
		}
	}
	if count == 0 {
		return ""
	}
	return fmt.Sprintf("%d settings applied", count)
}
