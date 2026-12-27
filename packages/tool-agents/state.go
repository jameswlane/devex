package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const stampAbsent = "absent"

// saveManagedState is the persistence step applyPlan uses; specs replace it to
// inject state-save failures or crashes.
var saveManagedState = SaveManagedState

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
	// Layout holds a short hash per element of the OpenCode permissions array
	// as DevEx last wrote it.
	Layout []string `json:"layout,omitempty"`
	// LayoutIndex is where each of PresetPermissions, then each of Permissions,
	// sits in Layout.
	LayoutIndex []int `json:"layout_index,omitempty"`
}

func (p PermissionOwnership) clone() PermissionOwnership {
	out := PermissionOwnership{
		Allow:             uniqueStrings(p.Allow),
		Deny:              uniqueStrings(p.Deny),
		Permissions:       uniqueOpenCodeRules(p.Permissions),
		PresetPermissions: uniqueOpenCodeRules(p.PresetPermissions),
	}
	if len(out.Permissions) > 0 || len(out.PresetPermissions) > 0 {
		out.Layout = slices.Clone(p.Layout)
		out.LayoutIndex = slices.Clone(p.LayoutIndex)
	}
	return out
}

func (p PermissionOwnership) equal(other PermissionOwnership) bool {
	return slices.Equal(p.Allow, other.Allow) &&
		slices.Equal(p.Deny, other.Deny) &&
		slices.Equal(p.Permissions, other.Permissions) &&
		slices.Equal(p.PresetPermissions, other.PresetPermissions) &&
		slices.Equal(p.Layout, other.Layout) &&
		slices.Equal(p.LayoutIndex, other.LayoutIndex)
}

func (p PermissionOwnership) isEmpty() bool {
	return len(p.Allow) == 0 &&
		len(p.Deny) == 0 &&
		len(p.Permissions) == 0 &&
		len(p.PresetPermissions) == 0
}

// PathOwnership is the complete DevEx ownership for one resolved config file.
type PathOwnership struct {
	Permissions         PermissionOwnership `json:"permissions,omitzero"`
	MCP                 []string            `json:"mcp,omitempty"`
	MCPContainerCreated bool                `json:"mcp_container_created,omitempty"`
}

func (o PathOwnership) clone() PathOwnership {
	return PathOwnership{
		Permissions:         o.Permissions.clone(),
		MCP:                 uniqueStrings(o.MCP),
		MCPContainerCreated: o.MCPContainerCreated,
	}
}

func (o PathOwnership) isEmpty() bool {
	return o.Permissions.isEmpty() && len(o.MCP) == 0 && !o.MCPContainerCreated
}

// PendingFileOwnership records an in-flight write to one resolved file path so
// the next run can verify whether the write landed.
type PendingFileOwnership struct {
	Before string `json:"before"`
	After  string `json:"after"`
	PathOwnership
}

func (p PendingFileOwnership) clone() PendingFileOwnership {
	p.PathOwnership = p.PathOwnership.clone()
	return p
}

func (p PendingFileOwnership) equal(other PendingFileOwnership) bool {
	return p.Before == other.Before &&
		p.After == other.After &&
		p.Permissions.equal(other.Permissions) &&
		slices.Equal(p.MCP, other.MCP) &&
		p.MCPContainerCreated == other.MCPContainerCreated
}

// PendingClaudeServer records an in-flight `claude mcp` command for one server.
type PendingClaudeServer struct {
	BeforeHash string `json:"before_hash,omitempty"`
	AfterHash  string `json:"after_hash,omitempty"`
	AfterOwned bool   `json:"after_owned,omitempty"`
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
	// MCPContainerCreated maps each resolved config path where DevEx created
	// the top-level MCP container key ("mcp" or "mcpServers").
	MCPContainerCreated map[string]bool `json:"mcp_container_created,omitempty"`
	// Pending maps each resolved file path with an in-flight write to its
	// before/after stamps and target ownership.
	Pending map[string]PendingFileOwnership `json:"pending,omitempty"`
	// PendingClaudeMCP maps each resolved Claude MCP config path to per-server
	// pending command records.
	PendingClaudeMCP map[string]map[string]PendingClaudeServer `json:"pending_claude_mcp,omitempty"`
}

func (a AgentManagedState) clone() AgentManagedState {
	return AgentManagedState{
		PermissionsOwned:    clonePermissionsOwned(a.PermissionsOwned),
		MCPOwned:            cloneMCPOwned(a.MCPOwned),
		MCPContainerCreated: cloneBoolMap(a.MCPContainerCreated),
		Pending:             clonePendingFiles(a.Pending),
		PendingClaudeMCP:    clonePendingClaudeMCP(a.PendingClaudeMCP),
	}
}

func (a AgentManagedState) equal(b AgentManagedState) bool {
	return permissionsOwnedEqual(a.PermissionsOwned, b.PermissionsOwned) &&
		mcpOwnedEqual(a.MCPOwned, b.MCPOwned) &&
		maps.Equal(a.MCPContainerCreated, b.MCPContainerCreated) &&
		pendingFilesEqual(a.Pending, b.Pending) &&
		pendingClaudeMCPEqual(a.PendingClaudeMCP, b.PendingClaudeMCP)
}

func (a AgentManagedState) isEmpty() bool {
	return len(a.PermissionsOwned) == 0 &&
		len(a.MCPOwned) == 0 &&
		len(a.MCPContainerCreated) == 0 &&
		len(a.Pending) == 0 &&
		len(a.PendingClaudeMCP) == 0
}

func (a AgentManagedState) pathOwnership(resolvedPath string) PathOwnership {
	key := filepath.Clean(resolvedPath)
	return PathOwnership{
		Permissions:         a.PermissionsOwned[key].clone(),
		MCP:                 prevMCPServersForPath(a, key),
		MCPContainerCreated: a.MCPContainerCreated[key],
	}
}

func (a AgentManagedState) hasPendingForPath(resolvedPath string) bool {
	_, ok := a.Pending[filepath.Clean(resolvedPath)]
	return ok
}

func (a AgentManagedState) hasPathState(resolvedPath string) bool {
	return !a.pathOwnership(resolvedPath).isEmpty() || a.hasPendingForPath(resolvedPath)
}

// withPathOwnership returns a copy of a with committed ownership for
// resolvedPath replaced by own and any pending file record for resolvedPath
// cleared.
func (a AgentManagedState) withPathOwnership(resolvedPath string, own PathOwnership) AgentManagedState {
	key := filepath.Clean(resolvedPath)
	out := a.clone()
	out.PermissionsOwned = withPermissionsOwnedForPath(out.PermissionsOwned, key, own.Permissions)
	out.MCPOwned = withMCPOwnedForPath(out.MCPOwned, key, own.MCP)
	out.MCPContainerCreated = withBoolForPath(out.MCPContainerCreated, key, own.MCPContainerCreated)
	if len(out.Pending) > 0 {
		delete(out.Pending, key)
		if len(out.Pending) == 0 {
			out.Pending = nil
		}
	}
	return out
}

// withPending returns a copy of a with the pending file record for
// resolvedPath set to pend.
func (a AgentManagedState) withPending(resolvedPath string, pend PendingFileOwnership) AgentManagedState {
	key := filepath.Clean(resolvedPath)
	out := a.clone()
	if out.Pending == nil {
		out.Pending = make(map[string]PendingFileOwnership, 1)
	}
	out.Pending[key] = pend.clone()
	return out
}

// forgetPath removes all committed and pending file ownership for resolvedPath.
func (a AgentManagedState) forgetPath(resolvedPath string) AgentManagedState {
	return a.withPathOwnership(resolvedPath, PathOwnership{})
}

func (a AgentManagedState) withClaudeMCP(resolvedPath string, owned []string, pending map[string]PendingClaudeServer) AgentManagedState {
	key := filepath.Clean(resolvedPath)
	out := a.clone()
	out.MCPOwned = withMCPOwnedForPath(out.MCPOwned, key, owned)
	if len(pending) == 0 {
		if len(out.PendingClaudeMCP) > 0 {
			delete(out.PendingClaudeMCP, key)
			if len(out.PendingClaudeMCP) == 0 {
				out.PendingClaudeMCP = nil
			}
		}
		return out
	}
	if out.PendingClaudeMCP == nil {
		out.PendingClaudeMCP = make(map[string]map[string]PendingClaudeServer, 1)
	}
	cp := make(map[string]PendingClaudeServer, len(pending))
	maps.Copy(cp, pending)
	out.PendingClaudeMCP[key] = cp
	return out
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

func (s *ManagedState) setAgent(agent string, state AgentManagedState) {
	if s.Agents == nil {
		s.Agents = map[string]AgentManagedState{}
	}
	if state.isEmpty() {
		delete(s.Agents, agent)
	} else {
		s.Agents[agent] = state.clone()
	}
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

func fileStampForBytes(data []byte, modTime time.Time) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("%x:%d", sum, modTime.UnixNano())
}

// MergeStringList preserves all user-owned entries (never de-duplicating user
// entries), removes at most one copy of each entry previously managed by DevEx
// that is no longer desired, and appends newly desired entries not already
// present.
func MergeStringList(existing, prevManaged, desired []string) []string {
	desiredSet := make(map[string]bool, len(desired))
	for _, s := range desired {
		desiredSet[s] = true
	}

	removeCount := make(map[string]int, len(prevManaged))
	for _, s := range uniqueStrings(prevManaged) {
		if !desiredSet[s] {
			removeCount[s] = 1
		}
	}

	skip := make([]bool, len(existing))
	for i := len(existing) - 1; i >= 0; i-- {
		if removeCount[existing[i]] > 0 {
			skip[i] = true
			removeCount[existing[i]]--
		}
	}

	out := make([]string, 0, len(existing)+len(desired))
	present := make(map[string]bool, len(existing)+len(desired))
	for i, item := range existing {
		if skip[i] {
			continue
		}
		out = append(out, item)
		present[item] = true
	}
	for _, item := range desired {
		if present[item] {
			continue
		}
		present[item] = true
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

// reconcilePathStamp settles any pending record for resolvedPath against the
// file's current stamp. When currentStamp matches neither before nor after,
// unsure is true and both committed and pending ownership are returned.
func reconcilePathStamp(prev AgentManagedState, resolvedPath, currentStamp string) (committed, pending PathOwnership, unsure bool) {
	key := filepath.Clean(resolvedPath)
	committed = prev.pathOwnership(key)
	pend, ok := prev.Pending[key]
	if !ok {
		return committed, PathOwnership{}, false
	}
	if currentStamp == pend.After {
		return pend.PathOwnership.clone(), PathOwnership{}, false
	}
	if currentStamp == pend.Before {
		return committed, PathOwnership{}, false
	}
	return committed, pend.PathOwnership.clone(), true
}

func reconcileStringList(committed, pending, existing []string, unsure bool) (certain, unclear []string) {
	if !unsure {
		return uniqueStrings(committed), nil
	}
	for _, item := range uniqueStrings(slices.Concat(committed, pending)) {
		inA := slices.Contains(committed, item)
		inB := slices.Contains(pending, item)
		if inA && inB {
			certain = append(certain, item)
		} else if slices.Contains(existing, item) {
			unclear = append(unclear, item)
		}
	}
	return certain, unclear
}

func reconcileMCPNames(committed, pending []string, presentInFile func(string) bool, unsure bool) (certain, unclear []string) {
	if !unsure {
		return uniqueStrings(committed), nil
	}
	for _, name := range uniqueStrings(slices.Concat(committed, pending)) {
		inA := slices.Contains(committed, name)
		inB := slices.Contains(pending, name)
		if inA && inB {
			certain = append(certain, name)
		} else if presentInFile != nil && presentInFile(name) {
			unclear = append(unclear, name)
		}
	}
	return certain, unclear
}

type openCodeRuleStatus int

const (
	ruleGone openCodeRuleStatus = iota
	ruleLocated
	ruleUnclear
)

type locatedOpenCodeRule struct {
	Rule  OpenCodeRule
	Index int
}

func openCodeLayout(items []jsonValue) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = openCodeItemHash(item)
	}
	return out
}

// openCodeLayoutFit returns where layout[idx] lands when layout is matched in
// order, as far to the front of items as possible, or -1 if it does not fit.
func openCodeLayoutFit(items []jsonValue, layout []string, idx int) int {
	found, next := -1, 0
	for i, item := range items {
		if next < len(layout) && openCodeItemHash(item) == layout[next] {
			if next == idx {
				found = i
			}
			next++
		}
	}
	if next < len(layout) {
		return -1
	}
	return found
}

// openCodeLayoutFitLast is openCodeLayoutFit matched from the back.
func openCodeLayoutFitLast(items []jsonValue, layout []string, idx int) int {
	items, layout = slices.Clone(items), slices.Clone(layout)
	slices.Reverse(items)
	slices.Reverse(layout)
	i := openCodeLayoutFit(items, layout, len(layout)-1-idx)
	if i < 0 {
		return -1
	}
	return len(items) - 1 - i
}

func areAdjacent(indices []int) bool {
	for i := 1; i < len(indices); i++ {
		if indices[i] != indices[i-1]+1 {
			return false
		}
	}
	return len(indices) > 0
}

// locateOpenCodeRule finds the exact index in existing of one owned OpenCode
// rule using the recorded layout and JSONC comment markers:
//
//	a. no copy left -> gone.
//	b. same number of copies now as in the layout -> same ordinal, unless that
//	   one is commented and could be a different copy.
//	c. copies were added and exactly one carries no comment -> that one.
//	d. copies were added, but the layout fits in one place only -> that one.
//	e. copies were added, all adjacent and none commented -> the last.
//	f. otherwise unclear. In particular, when a copy is gone, the one left may
//	   be the user's.
//
// DevEx never writes comments, so a commented copy is taken as DevEx's only
// when the layout says it is the one copy there ever was. State from older
// versions has no layout and is read as one copy.
func locateOpenCodeRule(
	existing []jsonValue,
	commented []bool,
	prev PermissionOwnership,
	r OpenCodeRule,
	layoutIdx int,
) (int, openCodeRuleStatus) {
	var copies []int
	for j, item := range existing {
		if parsed, ok := exactOpenCodeRule(item); ok && parsed == r {
			copies = append(copies, j)
		}
	}
	if len(copies) == 0 {
		return -1, ruleGone
	}

	ruleHash := openCodeItemHash(openCodeRuleToJSON(r))
	hasLayout := layoutIdx >= 0 && layoutIdx < len(prev.Layout) && prev.Layout[layoutIdx] == ruleHash

	layoutCopies := 1
	ordinal := 0
	if hasLayout {
		layoutCopies = 0
		for k, h := range prev.Layout {
			if h == ruleHash {
				if k == layoutIdx {
					ordinal = layoutCopies
				}
				layoutCopies++
			}
		}
	}
	isCommented := func(idx int) bool {
		return idx < len(commented) && commented[idx]
	}
	if len(copies) == layoutCopies && (!isCommented(copies[ordinal]) || hasLayout && layoutCopies == 1) {
		return copies[ordinal], ruleLocated
	}
	if len(copies) <= layoutCopies {
		return -1, ruleUnclear
	}

	uncommentedIdx := -1
	uncommentedCount := 0
	for _, idx := range copies {
		if !isCommented(idx) {
			uncommentedIdx = idx
			uncommentedCount++
		}
	}
	if uncommentedCount == 1 {
		return uncommentedIdx, ruleLocated
	}
	if hasLayout {
		first := openCodeLayoutFit(existing, prev.Layout, layoutIdx)
		if first >= 0 && !isCommented(first) && first == openCodeLayoutFitLast(existing, prev.Layout, layoutIdx) {
			return first, ruleLocated
		}
	}
	if uncommentedCount == len(copies) && areAdjacent(copies) {
		return copies[len(copies)-1], ruleLocated
	}
	return -1, ruleUnclear
}

func reconcileOpenCodePermissions(
	existing []jsonValue,
	commented []bool,
	committed, pending PermissionOwnership,
	unsure bool,
) (certainPreset, certainExplicit []locatedOpenCodeRule, unclear []OpenCodeRule) {
	type locResult struct {
		idx      int
		status   openCodeRuleStatus
		isPreset bool
	}
	locateAll := func(p PermissionOwnership) ([]OpenCodeRule, map[OpenCodeRule]locResult) {
		layoutIdx := func(k int) int {
			if k < len(p.LayoutIndex) {
				return p.LayoutIndex[k]
			}
			return -1
		}
		var order []OpenCodeRule
		res := make(map[OpenCodeRule]locResult, len(p.PresetPermissions)+len(p.Permissions))
		for k, r := range p.PresetPermissions {
			idx, st := locateOpenCodeRule(existing, commented, p, r, layoutIdx(k))
			if _, seen := res[r]; !seen {
				order = append(order, r)
				res[r] = locResult{idx: idx, status: st, isPreset: true}
			}
		}
		for k, r := range p.Permissions {
			idx, st := locateOpenCodeRule(existing, commented, p, r, layoutIdx(len(p.PresetPermissions)+k))
			if _, seen := res[r]; !seen {
				order = append(order, r)
				res[r] = locResult{idx: idx, status: st, isPreset: false}
			}
		}
		return order, res
	}

	orderA, resA := locateAll(committed)
	if !unsure {
		used := make(map[int]bool, len(orderA))
		for _, r := range orderA {
			loc := resA[r]
			switch loc.status {
			case ruleGone:
				continue
			case ruleLocated:
				if used[loc.idx] {
					unclear = append(unclear, r)
					continue
				}
				used[loc.idx] = true
				entry := locatedOpenCodeRule{Rule: r, Index: loc.idx}
				if loc.isPreset {
					certainPreset = append(certainPreset, entry)
				} else {
					certainExplicit = append(certainExplicit, entry)
				}
			case ruleUnclear:
				unclear = append(unclear, r)
			}
		}
		return certainPreset, certainExplicit, unclear
	}

	orderB, resB := locateAll(pending)
	allRules := uniqueOpenCodeRules(slices.Concat(orderA, orderB))
	used := make(map[int]bool, len(allRules))
	for _, r := range allRules {
		a, inA := resA[r]
		b, inB := resB[r]
		// If no copy of r exists in the file, drop it.
		if (inA && a.status == ruleGone) || (inB && b.status == ruleGone) {
			continue
		}
		if inA && inB && a.status == ruleLocated && b.status == ruleLocated && a.idx == b.idx && !used[a.idx] {
			used[a.idx] = true
			entry := locatedOpenCodeRule{Rule: r, Index: a.idx}
			if a.isPreset {
				certainPreset = append(certainPreset, entry)
			} else {
				certainExplicit = append(certainExplicit, entry)
			}
			continue
		}
		unclear = append(unclear, r)
	}
	return certainPreset, certainExplicit, unclear
}

func formatUnclearMessage(agent, file string, entries []string) string {
	return fmt.Sprintf(
		"left %s unchanged for %s because DevEx could not tell whether DevEx or the user added %s; treated as the user's from now on — delete by hand if unwanted and run 'devex agent apply' again for remaining changes",
		file, agent, strings.Join(entries, ", "),
	)
}

func formatOpenCodeRuleEntry(r OpenCodeRule) string {
	return fmt.Sprintf("permission %s %q (%s)", r.Action, r.Resource, r.Effect)
}

// clonePermissionsOwned copies m without empty records; returns nil when empty.
func clonePermissionsOwned(m map[string]PermissionOwnership) map[string]PermissionOwnership {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]PermissionOwnership, len(m))
	for path, owned := range m {
		if !owned.isEmpty() {
			out[filepath.Clean(path)] = owned.clone()
		}
	}
	if len(out) == 0 {
		return nil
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
	key := filepath.Clean(resolvedPath)
	if owned.isEmpty() {
		delete(out, key)
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if out == nil {
		out = make(map[string]PermissionOwnership, 1)
	}
	out[key] = owned.clone()
	return out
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

func mcpOwnedEqual(a, b map[string][]string) bool {
	return maps.EqualFunc(a, b, slices.Equal[[]string])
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

func cloneBoolMap(m map[string]bool) map[string]bool {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]bool, len(m))
	for k, v := range m {
		if v {
			out[filepath.Clean(k)] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func withBoolForPath(base map[string]bool, resolvedPath string, val bool) map[string]bool {
	out := cloneBoolMap(base)
	key := filepath.Clean(resolvedPath)
	if !val {
		delete(out, key)
		if len(out) == 0 {
			return nil
		}
		return out
	}
	if out == nil {
		out = make(map[string]bool, 1)
	}
	out[key] = true
	return out
}

func clonePendingFiles(m map[string]PendingFileOwnership) map[string]PendingFileOwnership {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]PendingFileOwnership, len(m))
	for k, v := range m {
		out[filepath.Clean(k)] = v.clone()
	}
	return out
}

func pendingFilesEqual(a, b map[string]PendingFileOwnership) bool {
	return maps.EqualFunc(a, b, PendingFileOwnership.equal)
}

func clonePendingClaudeMCP(m map[string]map[string]PendingClaudeServer) map[string]map[string]PendingClaudeServer {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]map[string]PendingClaudeServer, len(m))
	for path, servers := range m {
		if len(servers) == 0 {
			continue
		}
		cp := make(map[string]PendingClaudeServer, len(servers))
		maps.Copy(cp, servers)
		out[filepath.Clean(path)] = cp
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func pendingClaudeMCPEqual(a, b map[string]map[string]PendingClaudeServer) bool {
	return maps.EqualFunc(a, b, maps.Equal[map[string]PendingClaudeServer, map[string]PendingClaudeServer])
}
