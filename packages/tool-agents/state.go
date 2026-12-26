package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
)

// OpenCodeRule mirrors one rule object in OpenCode V2's `permissions` array.
type OpenCodeRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// PermissionOwnership records the permission list entries DevEx added to one
// settings file.
type PermissionOwnership struct {
	Allow       []string       `json:"allow,omitempty"`
	Deny        []string       `json:"deny,omitempty"`
	Permissions []OpenCodeRule `json:"permissions,omitempty"`
	// PresetPermissions are the OpenCode preset defaults DevEx put first.
	PresetPermissions []OpenCodeRule `json:"preset_permissions,omitempty"`
}

func (p PermissionOwnership) clone() PermissionOwnership {
	return p.union(PermissionOwnership{})
}

func (p PermissionOwnership) equal(other PermissionOwnership) bool {
	return slices.Equal(p.Allow, other.Allow) &&
		slices.Equal(p.Deny, other.Deny) &&
		slices.Equal(p.Permissions, other.Permissions) &&
		slices.Equal(p.PresetPermissions, other.PresetPermissions)
}

func (p PermissionOwnership) isEmpty() bool {
	return len(p.Allow) == 0 &&
		len(p.Deny) == 0 &&
		len(p.Permissions) == 0 &&
		len(p.PresetPermissions) == 0
}

func (p PermissionOwnership) union(other PermissionOwnership) PermissionOwnership {
	return PermissionOwnership{
		Allow:             uniqueStrings(slices.Concat(p.Allow, other.Allow)),
		Deny:              uniqueStrings(slices.Concat(p.Deny, other.Deny)),
		Permissions:       uniqueOpenCodeRules(slices.Concat(p.Permissions, other.Permissions)),
		PresetPermissions: uniqueOpenCodeRules(slices.Concat(p.PresetPermissions, other.PresetPermissions)),
	}
}

// AgentManagedState records the list entries DevEx added for one agent so
// entries dropped from DevEx config can be removed without touching user entries.
type AgentManagedState struct {
	// PermissionsOwned maps each resolved absolute settings path to the
	// permission entries DevEx manages in that file.
	PermissionsOwned map[string]PermissionOwnership `json:"permissions_owned,omitempty"`
	// MCPOwned maps each resolved absolute MCP config destination path to the
	// MCP server names DevEx manages in that file.
	MCPOwned map[string][]string `json:"mcp_owned,omitempty"`
}

func (a AgentManagedState) clone() AgentManagedState {
	return AgentManagedState{
		PermissionsOwned: clonePermissionsOwned(a.PermissionsOwned),
		MCPOwned:         cloneMCPOwned(a.MCPOwned),
	}
}

// ManagedState is stored at <DEVEX_STATE_DIR>/agents/managed.json.
type ManagedState struct {
	Version int                          `json:"version"`
	Agents  map[string]AgentManagedState `json:"agents"`
}

func newManagedState() ManagedState {
	return ManagedState{
		Version: 1,
		Agents:  map[string]AgentManagedState{},
	}
}

func (s ManagedState) clone() ManagedState {
	out := newManagedState()
	out.Version = s.Version
	for k, v := range s.Agents {
		out.Agents[k] = v.clone()
	}
	return out
}

// LoadManagedState loads managed.json if it exists; absent files return an
// empty state without touching the filesystem.
func LoadManagedState(path string) (ManagedState, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return newManagedState(), nil
	}
	if err != nil {
		return ManagedState{}, fmt.Errorf("read managed state %q: %w", path, err)
	}
	var state ManagedState
	if err := json.Unmarshal(data, &state); err != nil {
		return ManagedState{}, fmt.Errorf("parse managed state %q: %w", path, err)
	}
	if state.Version == 0 {
		state.Version = 1
	}
	if state.Agents == nil {
		state.Agents = map[string]AgentManagedState{}
	}
	return state, nil
}

// SaveManagedState writes managed.json atomically with mode 0600.
func SaveManagedState(path string, state ManagedState) error {
	if state.Version == 0 {
		state.Version = 1
	}
	if state.Agents == nil {
		state.Agents = map[string]AgentManagedState{}
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode managed state: %w", err)
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create managed state directory: %w", err)
	}
	return writeFileAtomic(path, data, 0o600)
}

// MergeStringList preserves all user-owned entries (entries not in prevManaged),
// drops entries that were previously managed by DevEx but are no longer in
// desired, and appends newly desired entries without duplicates.
func MergeStringList(existing, prevManaged, desired []string) []string {
	prevSet := make(map[string]bool, len(prevManaged))
	for _, s := range prevManaged {
		prevSet[s] = true
	}
	desiredSet := make(map[string]bool, len(desired))
	for _, s := range desired {
		desiredSet[s] = true
	}

	out := make([]string, 0, len(existing)+len(desired))
	seen := make(map[string]bool, len(existing)+len(desired))

	for _, item := range existing {
		if prevSet[item] && !desiredSet[item] {
			continue
		}
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}

	for _, item := range desired {
		if seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// OwnedEntries returns the desired entries DevEx owns after a merge: entries it
// already managed, plus entries it adds now. A desired entry the user already
// had is left user-owned, so dropping it from DevEx config never removes it.
func OwnedEntries(existing, prevManaged, desired []string) []string {
	out := make([]string, 0, len(desired))
	for _, item := range uniqueStrings(desired) {
		if slices.Contains(prevManaged, item) || !slices.Contains(existing, item) {
			out = append(out, item)
		}
	}
	return out
}

// union returns a state owning every entry either state owns. applyPlan saves
// it before writing, so neither an entry being added nor one being removed
// loses its owner if a write fails part-way through.
func (s ManagedState) union(other ManagedState) ManagedState {
	out := s.clone()
	for name, b := range other.Agents {
		a := out.Agents[name]
		out.Agents[name] = AgentManagedState{
			PermissionsOwned: unionPermissionsOwned(a.PermissionsOwned, b.PermissionsOwned),
			MCPOwned:         unionMCPOwned(a.MCPOwned, b.MCPOwned),
		}
	}
	return out
}

func (a AgentManagedState) equal(b AgentManagedState) bool {
	return permissionsOwnedEqual(a.PermissionsOwned, b.PermissionsOwned) &&
		mcpOwnedEqual(a.MCPOwned, b.MCPOwned)
}

func (a AgentManagedState) isEmpty() bool {
	return len(a.PermissionsOwned) == 0 && len(a.MCPOwned) == 0
}

// clonePermissionsOwned copies m without empty records; it never returns nil.
func clonePermissionsOwned(m map[string]PermissionOwnership) map[string]PermissionOwnership {
	out := make(map[string]PermissionOwnership, len(m))
	for path, owned := range m {
		if !owned.isEmpty() {
			out[path] = owned.clone()
		}
	}
	return out
}

func unionPermissionsOwned(a, b map[string]PermissionOwnership) map[string]PermissionOwnership {
	out := clonePermissionsOwned(a)
	for path, owned := range b {
		out[path] = out[path].union(owned)
	}
	return out
}

func permissionsOwnedEqual(a, b map[string]PermissionOwnership) bool {
	return maps.EqualFunc(a, b, PermissionOwnership.equal)
}

// withPermissionsOwnedForPath returns a copy of base with only resolvedPath
// replaced by owned, so records for other settings files are kept.
func withPermissionsOwnedForPath(base map[string]PermissionOwnership, resolvedPath string, owned PermissionOwnership) map[string]PermissionOwnership {
	out := clonePermissionsOwned(base)
	out[resolvedPath] = owned
	return clonePermissionsOwned(out)
}

func cloneMCPOwned(m map[string][]string) map[string][]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string][]string, len(m))
	for k, v := range m {
		cleaned := uniqueStrings(v)
		if len(cleaned) == 0 {
			continue
		}
		out[filepath.Clean(k)] = cleaned
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func unionMCPOwned(a, b map[string][]string) map[string][]string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := cloneMCPOwned(a)
	if out == nil {
		out = make(map[string][]string, len(b))
	}
	for k, v := range b {
		cleaned := uniqueStrings(v)
		if len(cleaned) == 0 {
			continue
		}
		key := filepath.Clean(k)
		out[key] = uniqueStrings(append(slices.Clone(out[key]), cleaned...))
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func mcpOwnedEqual(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok || !slices.Equal(av, bv) {
			return false
		}
	}
	return true
}

// prevMCPServersForPath returns the MCP server names DevEx previously managed
// in the resolved absolute MCP config destination path.
func prevMCPServersForPath(prev AgentManagedState, resolvedPath string) []string {
	return uniqueStrings(slices.Clone(prev.MCPOwned[filepath.Clean(resolvedPath)]))
}

// withMCPOwnedForPath returns a copy of base with only resolvedPath updated to
// owned (deleting the key when owned is empty), preserving every other path.
func withMCPOwnedForPath(base map[string][]string, resolvedPath string, owned []string) map[string][]string {
	out := cloneMCPOwned(base)
	key := filepath.Clean(resolvedPath)
	cleaned := uniqueStrings(owned)
	if len(cleaned) == 0 {
		delete(out, key)
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if out == nil {
		out = make(map[string][]string, 1)
	}
	out[key] = cleaned
	return out
}
