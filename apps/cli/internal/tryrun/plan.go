package tryrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type Plan struct {
	Spec   Spec
	Files  []trybox.File
	Labels []string
	Env    map[string]string
	Redact func(string) string
}

func Build(ctx context.Context, image trybox.Image, selection agentapi.SelectionResult, local setup.LocalSetup, schemas *pluginschema.Store, allow []string) (Plan, error) {
	policy, err := agentapi.CheckOrgPolicy(ctx, selection)
	if err != nil {
		return Plan{}, err
	}
	settings := selection.Settings
	sec, err := settings.LoadSecurityConfigForSettings()
	if err != nil {
		return Plan{}, err
	}
	in, err := newInputs(settings, allow)
	if err != nil {
		return Plan{}, err
	}
	p := planner{Spec: Spec{RunID: uuid.NewString(), Image: image, Security: sec, Plugins: map[string]map[string]any{}}, inputs: in, settings: settings, schemas: schemas, used: map[string]bool{}, keys: map[string]bool{}}
	// The plugin settings get other key files below. The caller's stay as they are.
	p.settings.Plugins = map[string]map[string]any{}
	for name, block := range settings.Plugins {
		p.settings.Plugins[name] = types.InstallOption{Config: block}.Clone().Config
	}
	p.apps(ctx, selection.Apps)
	if local.Shell != "" {
		p.local(ctx, local)
	}
	for i, line := range selection.Warnings {
		if name, ok := strings.CutPrefix(line, "Skipped "); ok {
			group, why, _ := strings.Cut(name, ": ")
			p.add(group, "unsupported", i, why)
		}
	}
	p.add("Services", Services, 1, "")
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	if policy != nil {
		path, err := sourcePath(policy.Source)
		if err != nil {
			return Plan{}, err
		}
		data, err := readInput(path)
		if err != nil {
			return Plan{}, err
		}
		in.addFile(path, trybox.File{Path: security.SystemOrgPolicyPath, Data: data, Mode: 0444})
	}
	if err := p.programs(); err != nil {
		return Plan{}, err
	}
	// Skipped steps (including host paths) are only for the local report.
	wire := p.Spec
	wire.Steps = slices.DeleteFunc(slices.Clone(p.Steps), func(s Step) bool { return s.Skip != "" })
	data, err := json.Marshal(wire)
	if err != nil {
		return Plan{}, err
	}
	if credentialsURL.Match(data) || privateKey.Match(data) {
		return Plan{}, errors.New("the plan contains credentials that can't be copied")
	}
	in.addFile("plan", trybox.File{Path: Input, Data: data, Mode: 0444})
	env, err := environment(bootstrap.GetRegistryURL())
	if err != nil {
		return Plan{}, err
	}
	return Plan{Spec: p.Spec, Files: in.files, Labels: in.labels, Env: env, Redact: state.AuditRedactor([]any{selection.Apps, settings.Plugins, local, p.secrets})}, nil
}

func (p *planner) programs() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	p.addFile(exe, trybox.File{Path: Program, Source: exe, Mode: 0755})
	src := sdk.PathsForHome(p.settings.HomeDir).Plugins()
	dest := sdk.ResolvePathsFor("linux", trybox.Home, func(string) string { return "" }).Plugins()
	for _, name := range slices.Sorted(maps.Keys(p.used)) {
		if filepath.Base(name) != name || strings.ContainsAny(name, "/\\") {
			return fmt.Errorf("invalid plugin name %q", name)
		}
		filename := "devex-plugin-" + name
		path := filepath.Join(src, filename)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("%s must be a regular executable", path)
		}
		// The executable supplies its own metadata via --plugin-info. The SDK
		// checks the adjacent installation record before replacing a binary.
		p.addFile(path, trybox.File{Path: filepath.Join(dest, filename), Source: path, Owned: true, Mode: 0755})
		record := "." + filename + ".install.json"
		path = filepath.Join(src, record)
		data, err := readInput(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		p.addFile(path, trybox.File{Path: filepath.Join(dest, record), Data: data, Owned: true, Mode: 0600})
	}
	return nil
}

func environment(registry string) (map[string]string, error) {
	env := map[string]string{"CI": "true", "DEVEX_NONINTERACTIVE": "1"}
	for _, key := range []string{"LANG", "XDG_CURRENT_DESKTOP"} {
		if value := os.Getenv(key); value != "" && !sensitive(value) {
			env[key] = value
		}
	}
	if registry != "" {
		u, err := url.Parse(registry)
		if err != nil || u.User != nil || u.Hostname() == "" || sensitive(registry) {
			return nil, errors.New("the plugin registry must have an address without credentials")
		}
		env["DEVEX_PLUGIN_REGISTRY_URL"] = registry
	}
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		value := os.Getenv(key)
		if safeProxy(value) {
			env[key] = value
		}
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if value := os.Getenv(key); value != "" && !strings.Contains(value, "@") && !sensitive(value) {
			env[key] = value
		}
	}
	return env, nil
}

func safeProxy(value string) bool {
	if value == "" || strings.Contains(value, "@") || sensitive(value) {
		return false
	}
	if !strings.Contains(value, "://") {
		value = "http://" + value
	}
	u, err := url.Parse(value)
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasPrefix(host, "127.") || strings.Contains(host, "%") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !ip.IsUnspecified()
	}
	return strings.Trim(host, "0123456789.") != ""
}
