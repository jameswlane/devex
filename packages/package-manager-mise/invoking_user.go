package main

import (
	"context"
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// installRuntimeDepsAsRoot installs the runtime_deps of req before the plugin
// switches to the user who ran sudo, who may need a password to install system
// packages. It returns req without them. An invalid request is returned as it
// is, for its handler to refuse.
func (m *MisePlugin) installRuntimeDepsAsRoot(ctx context.Context, req sdk.Request) (sdk.Request, error) {
	if req.Options.DryRun || req.Options.Scope == string(sdk.ScopeSystem) ||
		(req.Command != sdk.CommandInstall && req.Command != sdk.CommandEnsureInstalled) {
		return req, nil
	}
	if user, err := sdk.InvokingUser(); user == nil || err != nil {
		return req, err
	}

	var settings MiseSettings
	if len(req.Settings) > 0 && json.Unmarshal(req.Settings, &settings) != nil {
		return req, nil
	}
	var deps []MiseRuntimeDep
	items := make([]MiseItem, len(req.Items))
	stripped := make([]json.RawMessage, len(req.Items))
	for i, raw := range req.Items {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &items[i]) != nil || json.Unmarshal(raw, &fields) != nil {
			return req, nil
		}
		deps = append(deps, items[i].RuntimeDeps...)
		delete(fields, "runtime_deps")
		var err error
		if stripped[i], err = json.Marshal(fields); err != nil {
			return req, err
		}
	}
	if len(deps) == 0 || validateMiseSettings(settings) != nil {
		return req, nil
	}
	if _, err := m.resolveItems(items, settings); err != nil {
		return req, nil
	}
	if err := m.ensureRuntimeDeps(ctx, deps, req.Options.Offline); err != nil {
		return req, err
	}
	req.Items = stripped
	return req, nil
}
