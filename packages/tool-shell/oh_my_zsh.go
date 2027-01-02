package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

// zshDefaults is the modular Zsh configuration deployed with Oh My Zsh.
//
//go:embed assets/zsh/rc assets/zsh/shell assets/zsh/aliases assets/zsh/init
var zshDefaults embed.FS

const (
	ohMyZshCommand      = "oh-my-zsh"
	ohMyZshRepository   = "https://github.com/ohmyzsh/ohmyzsh.git"
	ohMyZshRevision     = "6010fb6260f359e71d99ba25f05f9215809b3ed2"
	defaultOhMyZshTheme = "robbyrussell"
)

// zshDefaultNames are the bundled defaults, in the order rc sources them.
var zshDefaultNames = []string{"rc", "shell", "aliases", "init"}

// Undo record kinds, as `devex undo` reads them.
const (
	undoKindCreatedFile = "created-file"
	undoKindOhMyZsh     = "oh-my-zsh"
)

var (
	ohMyZshPluginName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	gitRepositoryVars = []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX"}
	// ohMyZshGit runs git; tests replace it. The SDK command stops git with
	// SIGTERM and bounds the wait for its output, so a cancelled clone is
	// removed well before setup's own grace period ends.
	ohMyZshGit = func(ctx context.Context, args ...string) error {
		cmd := sdk.NewCommandContext(ctx, "git", args...)
		env := cmd.Env
		if env == nil {
			env = os.Environ()
		}
		// Variables that point git at another repository would make the
		// clone change that repository instead of ~/.oh-my-zsh.
		cmd.Env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return slices.Contains(gitRepositoryVars, name)
		})
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
		}
		return nil
	}
)

// ohMyZshOptions are the choices `oh-my-zsh install` takes.
type ohMyZshOptions struct {
	theme   string
	plugins []string
}

// resolveOhMyZshOptions decodes `oh-my-zsh` options from v2 request settings and items.
func resolveOhMyZshOptions(rawSettings json.RawMessage, items []ShellItem) (ohMyZshOptions, error) {
	usage := errors.New("usage: oh-my-zsh install [--theme NAME] [--plugins name,name]")
	options := ohMyZshOptions{theme: defaultOhMyZshTheme, plugins: []string{"git"}}

	var fields map[string]json.RawMessage
	if len(rawSettings) > 0 && string(rawSettings) != "null" {
		if err := json.Unmarshal(rawSettings, &fields); err != nil {
			return ohMyZshOptions{}, fmt.Errorf("decode oh-my-zsh settings: %w", err)
		}
	}

	action := ""
	if rawAction, ok := fields["action"]; ok {
		if err := json.Unmarshal(rawAction, &action); err != nil {
			return ohMyZshOptions{}, fmt.Errorf("invalid action; %w", usage)
		}
		action = strings.TrimSpace(action)
	}
	if action == "" && len(items) > 0 {
		switch {
		case strings.TrimSpace(items[0].Action) != "":
			action = strings.TrimSpace(items[0].Action)
		case strings.TrimSpace(items[0].ID) != "":
			action = strings.TrimSpace(items[0].ID)
		case len(items[0].Packages) > 0:
			action = strings.TrimSpace(items[0].Packages[0])
		}
	}
	if action != "install" || len(items) > 1 {
		return ohMyZshOptions{}, usage
	}

	for key, rawVal := range fields {
		switch key {
		case "action", "shell", "selected_shell", "backup_dir", "config_path", "powershell_modules", "powershell_repository":
			continue
		case "theme":
			var theme string
			if err := json.Unmarshal(rawVal, &theme); err != nil {
				return ohMyZshOptions{}, fmt.Errorf("--theme needs a value; %w", usage)
			}
			options.theme = strings.TrimSpace(theme)
		case "plugins":
			var asString string
			if err := json.Unmarshal(rawVal, &asString); err == nil {
				options.plugins = strings.FieldsFunc(asString, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
				continue
			}
			var asSlice []string
			if err := json.Unmarshal(rawVal, &asSlice); err == nil {
				options.plugins = make([]string, 0, len(asSlice))
				for _, entry := range asSlice {
					if trimmed := strings.TrimSpace(entry); trimmed != "" {
						options.plugins = append(options.plugins, trimmed)
					}
				}
				continue
			}
			return ohMyZshOptions{}, fmt.Errorf("--plugins needs a value; %w", usage)
		default:
			return ohMyZshOptions{}, fmt.Errorf("unknown option %q; %w", key, usage)
		}
	}
	return options, nil
}

type ohMyZshAssetPlan struct {
	path   string
	data   []byte
	create bool
}

type ohMyZshPlan struct {
	home              string
	rcFile            string
	frameworkDir      string
	defaultsDir       string
	theme             string
	plugins           []string
	clone             bool
	alreadyLoads      bool
	existingRCEntries []string
	// rcOutside is the rc content outside the DevEx block.
	rcOutside string
	assets    []ohMyZshAssetPlan
}

// undoRecord is one change `devex undo` can reverse; its JSON matches the
// CLI's setup undo records.
type undoRecord struct {
	Kind        string `json:"kind"`
	Description string `json:"description"`
	Path        string `json:"path,omitempty"`
	Target      string `json:"target,omitempty"`
	Checksum    string `json:"checksum,omitempty"`
	Root        string `json:"root,omitempty"`
	Value       string `json:"value,omitempty"`
}

// ohMyZshResult is what an install changed.
type ohMyZshResult struct {
	changes []string
	undo    []undoRecord
}

func resolveZSHAssignment(raw, home string) (string, bool) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", false
	}
	// Reject traversal before Join or Clean can erase it: a symlink followed
	// by .. can resolve to a different installation than lexical cleanup.
	for _, segment := range strings.Split(strings.Trim(value, `"'`), "/") {
		if segment == ".." {
			return "", false
		}
	}
	doubleQuoted := false
	switch value[0] {
	case '\'':
		if len(value) < 2 || value[len(value)-1] != '\'' || strings.Contains(value[1:len(value)-1], "'") {
			return "", false
		}
		return value[1 : len(value)-1], true
	case '"':
		if len(value) < 2 || value[len(value)-1] != '"' || strings.ContainsAny(value[1:len(value)-1], `"\\`) {
			return "", false
		}
		value = value[1 : len(value)-1]
		doubleQuoted = true
	default:
		if strings.ContainsAny(value, `"'`) {
			return "", false
		}
	}
	value = strings.ReplaceAll(value, "${HOME}", "$HOME")
	if strings.HasPrefix(value, "$HOME/") {
		value = filepath.Join(home, strings.TrimPrefix(value, "$HOME/"))
	} else if !doubleQuoted && strings.HasPrefix(value, "~/") {
		value = filepath.Join(home, strings.TrimPrefix(value, "~/"))
	}
	return value, true
}

var zshAssignment = regexp.MustCompile(`^(?:export\s+)?ZSH\s*=\s*(.*)$`)

func hasConflictingZSHAssignment(content, home, frameworkDir string) bool {
	inBlock := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case managed.Start:
			inBlock = true
			continue
		case managed.End:
			inBlock = false
			continue
		}
		if inBlock || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		match := zshAssignment.FindStringSubmatch(trimmed)
		if len(match) != 2 {
			continue
		}
		raw, _, _ := strings.Cut(match[1], " #")
		value, ok := resolveZSHAssignment(raw, home)
		if !ok || filepath.Clean(value) != filepath.Clean(frameworkDir) {
			return true
		}
	}
	return false
}

// sourcesOhMyZshOutsideBlock reports whether the user's own rc lines load Oh
// My Zsh. Any uncommented mention of oh-my-zsh.sh counts, to stay on the safe
// side of loading it twice.
func sourcesOhMyZshOutsideBlock(content string) bool {
	inBlock := false
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		switch trimmed {
		case managed.Start:
			inBlock = true
			continue
		case managed.End:
			inBlock = false
			continue
		}
		if !inBlock && trimmed != "" && !strings.HasPrefix(trimmed, "#") && strings.Contains(trimmed, "oh-my-zsh.sh") {
			return true
		}
	}
	return false
}

// planOhMyZsh inspects home and works out what an install would change. It
// changes nothing.
func planOhMyZsh(home string, options ohMyZshOptions) (*ohMyZshPlan, error) {
	if home == "" {
		return nil, fmt.Errorf("resolve home directory for Oh My Zsh")
	}
	if strings.ContainsAny(options.theme, "\x00\r\n") {
		return nil, fmt.Errorf("setup.oh_my_zsh.theme must not contain newlines")
	}
	for _, plugin := range options.plugins {
		if !ohMyZshPluginName.MatchString(plugin) {
			return nil, fmt.Errorf("invalid Oh My Zsh plugin %q: use letters, digits, dots, underscores, or hyphens", plugin)
		}
	}

	plan := &ohMyZshPlan{
		home:         home,
		rcFile:       filepath.Join(home, ".zshrc"),
		frameworkDir: filepath.Join(home, ".oh-my-zsh"),
		defaultsDir:  filepath.Join(devexpaths.ForHome(home).Data, "defaults", "zsh"),
		theme:        options.theme,
		plugins:      append([]string(nil), options.plugins...),
	}
	exists, entries, err := managed.Read(plan.rcFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", plan.rcFile, err)
	}
	plan.existingRCEntries = entries
	if exists {
		content, err := os.ReadFile(plan.rcFile)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", plan.rcFile, err)
		}
		if hasConflictingZSHAssignment(string(content), home, plan.frameworkDir) {
			return nil, fmt.Errorf("conflicting ZSH assignment in %s: Oh My Zsh is managed at %s; remove the existing assignment or point it to that directory before opting in", plan.rcFile, plan.frameworkDir)
		}
		plan.alreadyLoads = sourcesOhMyZshOutsideBlock(string(content))
		plan.rcOutside = outsideBlock(string(content))
	}

	info, err := os.Lstat(plan.frameworkDir)
	switch {
	case os.IsNotExist(err):
		plan.clone = true
	case err != nil:
		return nil, fmt.Errorf("inspect %s: %w", plan.frameworkDir, err)
	case !info.IsDir():
		return nil, fmt.Errorf("%s exists but is not an Oh My Zsh directory; move it before opting in", plan.frameworkDir)
	default:
		if _, err := os.Stat(filepath.Join(plan.frameworkDir, "oh-my-zsh.sh")); err != nil {
			return nil, fmt.Errorf("%s exists but is not a complete Oh My Zsh installation: %w", plan.frameworkDir, err)
		}
	}
	if plan.alreadyLoads {
		return plan, nil
	}

	for _, name := range zshDefaultNames {
		data, err := zshDefaults.ReadFile("assets/zsh/" + name)
		if err != nil {
			return nil, fmt.Errorf("read bundled Zsh %s: %w", name, err)
		}
		path := filepath.Join(plan.defaultsDir, name)
		asset := ohMyZshAssetPlan{path: path, data: data}
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			asset.create = true
		} else if err != nil {
			return nil, fmt.Errorf("inspect %s: %w", path, err)
		}
		plan.assets = append(plan.assets, asset)
	}
	return plan, nil
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func zshSourceEntry(path, home string) string {
	relative, err := filepath.Rel(home, path)
	if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
		escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(filepath.ToSlash(relative))
		return `source "$HOME/` + escaped + `"`
	}
	return "source " + shellSingleQuote(path)
}

func (p *ohMyZshPlan) rcEntries() []string {
	if p.alreadyLoads {
		return nil
	}
	return []string{
		zshSourceEntry(filepath.Join(p.defaultsDir, "rc"), p.home),
		`export ZSH="$HOME/.oh-my-zsh"`,
		"ZSH_THEME=" + shellSingleQuote(p.theme),
		"plugins=(" + strings.Join(p.plugins, " ") + ")",
		`source "$ZSH/oh-my-zsh.sh"`,
	}
}

// outsideBlock returns content without the DevEx block.
func outsideBlock(content string) string {
	var outside []string
	inBlock := false
	for _, line := range strings.Split(content, "\n") {
		switch strings.TrimSpace(line) {
		case managed.Start:
			inBlock = true
			continue
		case managed.End:
			inBlock = false
			continue
		}
		if !inBlock {
			outside = append(outside, line)
		}
	}
	return strings.Join(outside, "\n")
}

// effectiveRCEntries drops the entries managed.Apply drops: duplicates and
// settings the user's own rc lines already define.
func effectiveRCEntries(outside string, entries []string) []string {
	kept := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !slices.Contains(kept, entry) && !managed.Conflicts(outside, entry) {
			kept = append(kept, entry)
		}
	}
	return kept
}

// desiredRCEntries is the managed block after the install: the entries other
// tools own, then this install's.
func (p *ohMyZshPlan) desiredRCEntries() []string {
	entries := make([]string, 0, len(p.existingRCEntries)+5)
	for _, entry := range p.existingRCEntries {
		if !ohMyZshOwnsRCEntry(entry) {
			entries = append(entries, entry)
		}
	}
	return append(entries, p.rcEntries()...)
}

func ohMyZshOwnsRCEntry(entry string) bool {
	entry = strings.TrimSpace(entry)
	if strings.HasPrefix(entry, "export ZSH=") || strings.HasPrefix(entry, "ZSH_THEME=") || strings.HasPrefix(entry, "plugins=(") || entry == `source "$ZSH/oh-my-zsh.sh"` {
		return true
	}
	if !strings.HasPrefix(entry, "source ") {
		return false
	}
	target := strings.Trim(strings.TrimSpace(strings.TrimPrefix(entry, "source ")), `"'`)
	return strings.HasSuffix(filepath.ToSlash(target), "/defaults/zsh/rc") && (strings.HasPrefix(target, "$HOME/") || filepath.IsAbs(target))
}

// zshDefaultEffects says what the bundled defaults do, for the preview.
var zshDefaultEffects = []string{
	"History: keep 5,000 entries in memory and in ~/.zsh_history.",
	"PATH: preserve existing entries; add ~/.local/bin and the DevEx bin directory only when missing.",
	"Aliases: add shortcuts only when their external tools are installed.",
	"Init: activate mise once; initialize zoxide and fzf only when installed.",
}

const loginShellNote = "Login shell remains unchanged."

// installOhMyZsh installs Oh My Zsh for home. Every change runs, or is only
// recorded when describing, through changes, so the preview and the install
// share one code path.
func installOhMyZsh(ctx context.Context, home string, options ohMyZshOptions, changes *sdk.Changes) (*ohMyZshResult, error) {
	plan, err := planOhMyZsh(home, options)
	if err != nil {
		return nil, err
	}
	result := &ohMyZshResult{}
	user := sdk.ScopeUser

	if plan.clone {
		changes.Download(sdk.PlannedDownload{URL: ohMyZshRepository, Detail: "pinned to commit " + ohMyZshRevision})
		err := changes.Do(sdk.PlannedAction{
			Kind: sdk.ActionDownload, Target: plan.frameworkDir, Scope: user,
			Detail: fmt.Sprintf("clone %s at pinned commit %s; git fetch --depth 1, then detached checkout (no install script)", ohMyZshRepository, ohMyZshRevision),
		}, func() error {
			if err := cloneOhMyZsh(ctx, plan.frameworkDir); err != nil {
				return err
			}
			result.undo = append(result.undo, undoRecord{
				Kind: undoKindOhMyZsh, Description: "Oh My Zsh clone " + plan.frameworkDir,
				Path: plan.frameworkDir, Value: ohMyZshRevision,
			})
			result.changes = append(result.changes, fmt.Sprintf("Oh My Zsh installed at %s (pinned commit %s)", plan.frameworkDir, ohMyZshRevision))
			return nil
		})
		if err != nil {
			return result, err
		}
	} else if !plan.alreadyLoads {
		changes.Note(fmt.Sprintf("Reuse Oh My Zsh at %s; do not modify it.", plan.frameworkDir))
		result.changes = append(result.changes, fmt.Sprintf("Existing Oh My Zsh reused unchanged at %s", plan.frameworkDir))
	}

	if plan.alreadyLoads {
		message := "your ~/.zshrc already loads Oh My Zsh; it is left unchanged"
		if plan.clone {
			message += "; the existing rc line will load it"
			changes.Note("Bundled Zsh defaults are not deployed.")
		}
		changes.Note(message + ".")
		changes.Note(loginShellNote)
		result.changes = append(result.changes, message)
		return result, nil
	}

	creates := false
	for _, asset := range plan.assets {
		if !asset.create {
			changes.Note("Bundled Zsh default kept unchanged: " + asset.path)
			continue
		}
		creates = true
		asset := asset
		err := changes.Do(sdk.PlannedAction{
			Kind: sdk.ActionFile, Target: asset.path, Scope: user,
			Detail: "bundled Zsh default, created only if absent",
		}, func() error {
			record, err := deployZshDefault(asset, plan.defaultsDir)
			if err != nil || record == nil {
				return err
			}
			result.undo = append(result.undo, *record)
			result.changes = append(result.changes, "Deployed bundled Zsh default: "+asset.path)
			return nil
		})
		if err != nil {
			return result, err
		}
	}
	if creates {
		for _, effect := range zshDefaultEffects {
			changes.Note("Bundled Zsh defaults: " + effect)
		}
	}

	desired := plan.desiredRCEntries()
	if slices.Equal(effectiveRCEntries(plan.rcOutside, desired), plan.existingRCEntries) {
		changes.Note("Bundled Zsh and Oh My Zsh rc configuration is already up to date.")
		result.changes = append(result.changes, "Bundled Zsh and Oh My Zsh rc configuration already up to date")
	} else {
		backup := plan.rcFile
		if target, err := filepath.EvalSymlinks(plan.rcFile); err == nil {
			backup = target // managed.Apply edits, and backs up, the link's target
		}
		entries := effectiveRCEntries(plan.rcOutside, plan.rcEntries())
		for i, entry := range entries {
			var run func() error
			if i == 0 {
				run = func() error {
					changed, err := managed.Apply(plan.rcFile, desired)
					if err != nil {
						return fmt.Errorf("configure Oh My Zsh in %s: %w", plan.rcFile, err)
					}
					if changed {
						result.changes = append(result.changes, fmt.Sprintf("Updated the DevEx block in %s with bundled Zsh and Oh My Zsh setup; first-write backup uses %s.devex-bak-*", plan.rcFile, backup))
					} else {
						result.changes = append(result.changes, "Bundled Zsh and Oh My Zsh rc configuration already up to date")
					}
					return nil
				}
			}
			if err := changes.Do(sdk.PlannedAction{
				Kind: sdk.ActionFile, Target: plan.rcFile, Scope: user,
				Detail: "set in the DevEx block: " + entry,
			}, run); err != nil {
				return result, err
			}
		}
		changes.Note(fmt.Sprintf("Before the first rc write, an existing %s is backed up as %s.devex-bak-*.", plan.rcFile, backup))
	}
	changes.Note(loginShellNote)
	return result, nil
}

func cloneOhMyZsh(ctx context.Context, frameworkDir string) (err error) {
	if err := os.Mkdir(frameworkDir, 0o700); err != nil {
		return fmt.Errorf("create Oh My Zsh destination: %w", err)
	}
	complete := false
	defer func() {
		if !complete {
			if cleanupErr := os.RemoveAll(frameworkDir); err == nil && cleanupErr != nil {
				err = fmt.Errorf("remove incomplete Oh My Zsh clone: %w", cleanupErr)
			}
		}
	}()
	commands := [][]string{
		{"-C", frameworkDir, "init"},
		{"-C", frameworkDir, "remote", "add", "origin", ohMyZshRepository},
		{"-C", frameworkDir, "fetch", "--depth", "1", "origin", ohMyZshRevision},
		{"-C", frameworkDir, "checkout", "--detach", "FETCH_HEAD"},
	}
	for _, args := range commands {
		if err := ohMyZshGit(ctx, args...); err != nil {
			return fmt.Errorf("install pinned Oh My Zsh: %w", err)
		}
	}
	marker := filepath.Join(frameworkDir, sdk.CreatedMarker)
	if err := os.WriteFile(marker, []byte(sdk.CreatedMarkerContent(ohMyZshRevision)), 0o600); err != nil {
		return fmt.Errorf("record DevEx Oh My Zsh ownership: %w", err)
	}
	complete = true
	return nil
}

// deployZshDefault creates asset if it is still absent and returns its undo
// record, or nil when another process created the file first.
func deployZshDefault(asset ohMyZshAssetPlan, root string) (record *undoRecord, err error) {
	if err := os.MkdirAll(filepath.Dir(asset.path), 0o700); err != nil {
		return nil, fmt.Errorf("create bundled Zsh directory: %w", err)
	}
	file, err := os.OpenFile(asset.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("create bundled Zsh default %s: %w", asset.path, err)
	}
	created := false
	defer func() {
		if !created {
			_ = os.Remove(asset.path)
		}
	}()
	if _, err = file.Write(asset.data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return nil, fmt.Errorf("write bundled Zsh default %s: %w", asset.path, err)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("close bundled Zsh default %s: %w", asset.path, closeErr)
	}
	target, err := filepath.EvalSymlinks(asset.path)
	if err != nil {
		return nil, fmt.Errorf("resolve created bundled Zsh default %s: %w", asset.path, err)
	}
	created = true
	return &undoRecord{
		Kind: undoKindCreatedFile, Description: "Created bundled Zsh default " + asset.path,
		Path: asset.path, Checksum: fmt.Sprintf("%x", sha256.Sum256(asset.data)), Root: root, Target: target,
	}, nil
}

// handleOhMyZsh runs `oh-my-zsh install` over protocol v2. It reports what
// changed, and the undo records for what it created, in Result.Data and
// Result.Changes; a failure still emits a result carrying what it created
// before failing so setup undo can remove it.
func (p *ShellPlugin) handleOhMyZsh(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, _ ShellSettings) ([]sdk.Result, error) {
	options, err := resolveOhMyZshOptions(cc.Request.Settings, items)
	if err != nil {
		return nil, err
	}
	home, err := ohMyZshHome()
	if err != nil {
		return nil, err
	}

	itemID := ohMyZshCommand
	if len(items) > 0 && strings.TrimSpace(items[0].ID) != "" {
		itemID = strings.TrimSpace(items[0].ID)
	}

	if cc.Options.DryRun {
		changes := sdk.NewChanges(true)
		if _, err := installOhMyZsh(ctx, home, options, changes); err != nil {
			return nil, err
		}
		desc := changes.Description(p.Info().Name, ohMyZshCommand, nil)
		data, _ := json.Marshal(desc)
		status := sdk.StatusPlanned
		if desc.AlreadySatisfied {
			status = sdk.StatusAlreadyInstalled
		}
		return []sdk.Result{{
			Item:   itemID,
			Status: status,
			Data:   data,
		}}, nil
	}

	result, err := installOhMyZsh(ctx, home, options, sdk.NewChanges(false))
	var sdkChanges []sdk.Change
	var dataRaw json.RawMessage
	if result != nil {
		for _, record := range result.undo {
			sdkChanges = append(sdkChanges, sdk.Change{
				Kind:   record.Kind,
				Action: "create",
				Name:   record.Path,
				Detail: map[string]any{
					"description": record.Description,
					"checksum":    record.Checksum,
					"root":        record.Root,
					"target":      record.Target,
					"value":       record.Value,
				},
			})
		}
		changesList := result.changes
		if changesList == nil {
			changesList = []string{}
		}
		undoList := result.undo
		if undoList == nil {
			undoList = []undoRecord{}
		}
		dataRaw, _ = json.Marshal(map[string]any{
			"changes": changesList,
			"undo":    undoList,
		})
	}

	if err != nil {
		if result == nil || (len(result.changes) == 0 && len(result.undo) == 0) {
			return nil, err
		}
		return []sdk.Result{{
			Item:    itemID,
			Status:  sdk.StatusFailed,
			Changes: sdkChanges,
			Data:    dataRaw,
			Error:   err.Error(),
		}}, err
	}

	return []sdk.Result{{
		Item:    itemID,
		Status:  sdk.StatusInstalled,
		Changes: sdkChanges,
		Data:    dataRaw,
	}}, nil
}

// ohMyZshHome resolves the invoking user's home, so describe and dry-run
// under sudo still inspect that user's ~/.zshrc.
func ohMyZshHome() (string, error) {
	dirs, err := devexpaths.Resolve()
	if err != nil {
		return "", fmt.Errorf("resolve home directory for Oh My Zsh: %w", err)
	}
	return dirs.Home, nil
}

// handleDescribe previews oh-my-zsh install, PowerShell profile setup, and
// powershell-modules without changing anything.
func (p *ShellPlugin) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []ShellItem, settings ShellSettings) (sdk.Description, error) {
	switch targetCommand {
	case ohMyZshCommand:
		options, err := resolveOhMyZshOptions(cc.Request.Settings, items)
		if err != nil {
			return sdk.Description{}, err
		}
		home, err := ohMyZshHome()
		if err != nil {
			return sdk.Description{}, err
		}
		changes := sdk.NewChanges(true)
		if _, err := installOhMyZsh(ctx, home, options, changes); err != nil {
			return sdk.Description{}, err
		}
		return changes.Description(p.Info().Name, targetCommand, nil), nil
	case "setup":
		if err := p.validatePayload(items, settings); err != nil {
			return sdk.Description{}, err
		}
		targetShell, err := resolveShellTarget(targetCommand, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		if targetShell != psShellName {
			return sdk.Description{}, sdk.ErrDescribeUnsupported
		}
		return p.describePowerShellSetup(ctx)
	case psModulesCommand:
		return p.describePowerShellModules(ctx, items, settings)
	case "switch":
		return p.describeSwitch(ctx, items, settings)
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}
