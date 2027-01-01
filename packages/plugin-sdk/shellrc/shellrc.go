// Package shellrc owns the single DevEx-managed block in shell startup files.
package shellrc

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	Start   = "# >>> devex >>>"
	End     = "# <<< devex <<<"
	Comment = "# Managed by DevEx. Changes inside this block are overwritten."
)

var editMu sync.Mutex
var assignment = regexp.MustCompile(`^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=`)

// alias matches an alias in any shell, and a fish abbreviation, which is what
// the CLI writes for an alias in fish.
var alias = regexp.MustCompile(`^(?:alias|abbr(?:\s+-(?:[agU]+|-add|-global|-universal))*)(?:\s+--)?\s+([^=\s]+)\s*(?:=|\s)`)

// Apply replaces the managed block, omitting entries already defined by the user.
func Apply(path string, entries []string) (bool, error) { return edit(path, entries, nil, false) }

// Merge adds entries without losing entries owned by other DevEx components.
func Merge(path string, entries []string) (bool, error) { return edit(path, entries, nil, true) }

// MergeLegacy migrates the old tool-shell marker and its contiguous known lines.
// Unknown lines after the marker are always retained as user content.
func MergeLegacy(path string, entries, known []string) (bool, error) {
	return edit(path, entries, known, true)
}

// PlanMergeLegacy reports the entries that MergeLegacy would add to path
// without modifying the file.
func PlanMergeLegacy(path string, entries, known []string) ([]string, error) {
	editMu.Lock()
	defer editMu.Unlock()
	f, err := load(path)
	if err != nil {
		return nil, err
	}
	updated, unique, managed, err := f.plan(entries, known, true)
	if err != nil {
		return nil, err
	}
	if updated != f.text {
		if _, err := f.replaceMode(); err != nil {
			return nil, err
		}
	}
	existing := make(map[string]bool, len(managed))
	for _, entry := range managed {
		existing[f.Key(entry)] = true
	}
	return slices.DeleteFunc(unique, func(entry string) bool { return existing[f.Key(entry)] }), nil
}

// RemoveEntries drops the entries equivalent to one in remove, but to none in
// keep, from the managed block, and the block itself once it is empty. It
// returns the dropped entries. Everything else stays as it is and where it is,
// including identical lines the user keeps outside the block. A dry run only
// reports.
func RemoveEntries(path string, remove, keep []string, dryRun bool) ([]string, error) {
	key := ForPath(path).Key
	drop := make(map[string]bool, len(remove))
	for _, entry := range remove {
		drop[key(entry)] = true
	}
	for _, entry := range keep {
		delete(drop, key(entry))
	}
	delete(drop, "")
	if len(drop) == 0 {
		return nil, nil
	}
	editMu.Lock()
	defer editMu.Unlock()
	f, err := load(path)
	if err != nil || !f.exists {
		return nil, err
	}
	lines := strings.SplitAfter(f.text, "\n")
	// A damaged block matters only when it may hold one of the entries.
	if !slices.ContainsFunc(lines, func(line string) bool { return drop[key(line)] }) {
		return nil, nil
	}
	if _, _, err := split(f.text, nil); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	updated, removed := f.withoutEntries(lines, drop)
	if len(removed) == 0 {
		return nil, nil
	}
	if dryRun {
		if _, err := f.replaceMode(); err != nil {
			return nil, err
		}
		return removed, nil
	}
	if err := f.save(updated); err != nil {
		return nil, err
	}
	return removed, nil
}

func (f rcFile) withoutEntries(lines []string, drop map[string]bool) (string, []string) {
	var updated, block strings.Builder
	var removed []string
	inBlock, dropped, kept := false, false, false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == Start:
			inBlock, dropped, kept = true, false, false
			block.Reset()
			block.WriteString(line)
		case trimmed == End:
			inBlock = false
			block.WriteString(line)
			if kept || !dropped {
				updated.WriteString(block.String())
			}
		case !inBlock:
			updated.WriteString(line)
		case drop[f.Key(line)]:
			dropped = true
			removed = append(removed, trimmed)
		default:
			kept = kept || (trimmed != "" && trimmed != Comment)
			block.WriteString(line)
		}
	}
	return updated.String(), removed
}

// OnlyBlock reports whether path holds nothing outside a well-formed managed
// block. Malformed markers are an error, so callers never treat user content
// after a damaged block as DevEx's.
func OnlyBlock(path string) (bool, error) {
	editMu.Lock()
	defer editMu.Unlock()
	f, err := load(path)
	if err == nil && !f.exists {
		return false, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	if err != nil {
		return false, err
	}
	outside, _, err := split(f.text, nil)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", path, err)
	}
	return strings.TrimSpace(outside) == "", nil
}

// Read reports whether path exists and the entries inside its managed block,
// so callers can snapshot the block and later restore it with Apply.
func Read(path string) (exists bool, entries []string, err error) {
	editMu.Lock()
	defer editMu.Unlock()
	f, err := load(path)
	if err != nil || !f.exists {
		return f.exists, nil, err
	}
	_, entries, err = split(f.text, nil)
	if err != nil {
		return true, nil, fmt.Errorf("read %s: %w", path, err)
	}
	for i, entry := range entries {
		entries[i] = strings.TrimSpace(entry)
	}
	return true, entries, nil
}

// Key is equal for lines that the block treats as the same entry. Spacing and
// the spelling of HOME don't matter, except in an alias: there they can be part
// of its value.
func Key(line string) string {
	if line = strings.TrimSpace(line); aliasName(line) != "" {
		return line
	}
	return normalize(line)
}

// aliasName returns the name that line defines as an alias, or "".
func aliasName(line string) string {
	if match := alias.FindStringSubmatch(line); match != nil {
		return strings.Trim(match[1], `'"`)
	}
	return ""
}

func normalize(line string) string {
	line = strings.ReplaceAll(line, "${HOME}", "$HOME")
	line = strings.ReplaceAll(line, "~/", "$HOME/")
	return strings.Join(strings.Fields(line), " ")
}

func split(content string, known []string) (string, []string, error) {
	var outside strings.Builder
	var managed []string
	inBlock, legacy := false, false
	for _, line := range strings.SplitAfter(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == Start {
			if inBlock {
				return "", nil, fmt.Errorf("nested DevEx block")
			}
			inBlock = true
			legacy = false
			continue
		}
		if trimmed == End {
			if !inBlock {
				return "", nil, fmt.Errorf("unmatched DevEx end marker")
			}
			inBlock = false
			continue
		}
		if inBlock {
			if trimmed != "" && trimmed != Comment {
				managed = append(managed, strings.TrimSuffix(line, "\n"))
			}
			continue
		}
		if known != nil && trimmed == "# DevEx Shell Configuration" {
			legacy = true
			continue
		}
		if legacy {
			if slices.Contains(known, trimmed) {
				continue
			}
			legacy = false
		}
		outside.WriteString(line)
	}
	if inBlock {
		return "", nil, fmt.Errorf("unterminated DevEx block")
	}
	return outside.String(), managed, nil
}

// Conflicts reports an equivalent line or a user definition of the same setting.
func Conflicts(outside, entry string) bool {
	entry = normalize(entry)
	if after, ok := strings.CutPrefix(entry, `case ":$PATH:" in *":`); ok {
		if dir, _, found := strings.Cut(after, `:"*)`); found && HasPath(outside, dir) {
			return true
		}
	}
	if after, ok := strings.CutPrefix(entry, `if not contains -- "`); ok {
		if dir, _, found := strings.Cut(after, `" $PATH;`); found && HasPath(outside, dir) {
			return true
		}
	}
	setting, name := assignment.FindStringSubmatch(entry), aliasName(entry)
	for _, line := range strings.Split(outside, "\n") {
		line = normalize(line)
		if line == entry {
			return true
		}
		if len(setting) > 1 {
			other := assignment.FindStringSubmatch(line)
			if len(other) > 1 && other[1] == setting[1] {
				return true
			}
		}
		if name != "" && aliasName(line) == name {
			return true
		}
	}
	return false
}

// blockPosition is where a PowerShell profile's block starts in the text outside
// it, or -1. Lines after the block may use what it defines, so it stays there.
// The other shells get their block at the end, as always.
func (f rcFile) blockPosition(known []string) int {
	if !f.ps {
		return -1
	}
	offset := 0
	for _, line := range strings.SplitAfter(f.text, "\n") {
		if strings.TrimSpace(line) == Start {
			before, _, err := split(f.text[:offset], known)
			if err != nil {
				return -1
			}
			return len(before)
		}
		offset += len(line)
	}
	return -1
}

func edit(path string, entries, known []string, merge bool) (bool, error) {
	editMu.Lock()
	defer editMu.Unlock()
	f, err := load(path)
	if err != nil {
		return false, err
	}
	updated, _, _, err := f.plan(entries, known, merge)
	if err != nil || updated == f.text {
		return false, err
	}
	if err := f.save(updated); err != nil {
		return false, err
	}
	return true, nil
}

// plan returns the file's text with entries in its block, the entries in that
// block, and those that are in it now.
func (f rcFile) plan(entries, known []string, merge bool) (updated string, unique, managed []string, err error) {
	outside, managed, err := split(f.text, known)
	if err != nil {
		return "", nil, nil, fmt.Errorf("read %s: %w", f.path, err)
	}
	if merge {
		entries = append(slices.Clone(managed), entries...)
	}
	if unique, err = f.selectEntries(outside, entries); err != nil {
		return "", nil, nil, err
	}
	updated = outside
	if len(unique) > 0 {
		block := strings.Join([]string{Start, Comment, strings.Join(unique, f.newline), End, ""}, f.newline)
		if at := f.blockPosition(known); at >= 0 {
			updated = outside[:at] + block + outside[at:]
		} else {
			if updated != "" && !strings.HasSuffix(updated, "\n") {
				updated += f.newline
			}
			updated += block
		}
	}
	return updated, unique, managed, nil
}

func (f rcFile) selectEntries(outside string, entries []string) ([]string, error) {
	unique := make([]string, 0, len(entries))
	seen := make(map[string]bool)
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		key := f.Key(entry)
		if key == "" || seen[key] || f.Conflicts(outside, entry) {
			continue
		}
		if strings.Contains(entry, "\n") || (f.ps && strings.Contains(entry, "\r")) || entry == Start || entry == End {
			return nil, fmt.Errorf("shell rc entries must be single lines without block markers")
		}
		if f.ps && f.bom == "" && strings.IndexFunc(entry, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
			return nil, fmt.Errorf("cannot write non-ASCII entries because Windows PowerShell 5.1 may misread them. Save the profile as UTF-8 with BOM")
		}
		if f.ps && !utf8.ValidString(entry) {
			return nil, fmt.Errorf("invalid UTF-8 in PowerShell profile entry")
		}
		seen[key] = true
		unique = append(unique, entry)
	}
	return unique, nil
}

const backupMark = ".devex-bak-"

// write atomically replaces path with updated, backing up an existing file once.
func write(path string, original []byte, exists bool, mode os.FileMode, updated string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	var backup string // the one this call makes
	if exists {
		// The directory's name can hold a bracket, so this can't be a glob.
		siblings, err := os.ReadDir(filepath.Dir(path))
		if err != nil {
			return err
		}
		prefix := filepath.Base(path) + backupMark
		if !slices.ContainsFunc(siblings, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), prefix) }) {
			if backup, err = backupOriginal(path, original, mode); err != nil {
				return err
			}
		}
	}
	if err := replace(path, mode, updated); err != nil {
		if backup != "" {
			// The file is unchanged. A leftover would stop a later, newer backup.
			_ = os.Remove(backup)
		}
		return err
	}
	return nil
}

func replace(path string, mode os.FileMode, updated string) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".devex-rc-*")
	if err != nil {
		return err
	}
	// After a successful rename the temp name no longer exists; ignoring the
	// error here only skips cleanup of a file that is already gone.
	defer func() { _ = os.Remove(temp.Name()) }()
	if err = temp.Chmod(mode); err == nil {
		_, err = temp.WriteString(updated)
	}
	if err == nil {
		err = temp.Sync()
	}
	closeErr := temp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp.Name(), path)
}

func backupOriginal(path string, original []byte, mode os.FileMode) (string, error) {
	prefix := filepath.Base(path) + backupMark + time.Now().UTC().Format("20060102T150405.000000000Z") + "-"
	backup, err := os.CreateTemp(filepath.Dir(path), prefix)
	if err != nil {
		return "", fmt.Errorf("create rc backup: %w", err)
	}
	if err = backup.Chmod(mode); err == nil {
		_, err = backup.Write(original)
	}
	if err == nil {
		err = backup.Sync()
	}
	closeErr := backup.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(backup.Name())
		if err != nil {
			return "", fmt.Errorf("write rc backup: %w", err)
		}
		return "", closeErr
	}
	return backup.Name(), nil
}

// PathEntry returns a shell-native guard that also works in nested shells.
func PathEntry(shell, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" || strings.ContainsAny(dir, "\r\n") {
		return "", fmt.Errorf("invalid PATH directory")
	}
	if shell == "powershell" {
		return pathGuard(dir)
	}
	if len(dir) > 1 {
		dir = strings.TrimSuffix(dir, "/")
	}
	if strings.HasPrefix(dir, "~/") {
		dir = "$HOME/" + strings.TrimPrefix(dir, "~/")
	}
	dir = strings.ReplaceAll(dir, "${HOME}", "$HOME")
	home := strings.HasPrefix(dir, "$HOME/")
	if home {
		dir = strings.TrimPrefix(dir, "$HOME")
	}
	dir = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(dir)
	if home {
		dir = "$HOME" + dir
	}
	if shell == "fish" {
		return fmt.Sprintf(`if not contains -- "%s" $PATH; set -gx PATH "%s" $PATH; end`, dir, dir), nil
	}
	return fmt.Sprintf(`case ":$PATH:" in *":%s:"*) ;; *) export PATH="%s:$PATH" ;; esac`, dir, dir), nil
}

// HasPath checks literal PATH additions outside the managed block.
func HasPath(content, dir string) bool {
	outside, _, err := split(content, nil)
	if err != nil {
		return false
	}
	dir = strings.TrimSuffix(normalize(dir), "/")
	for _, line := range strings.Split(outside, "\n") {
		line = normalize(line)
		if strings.HasPrefix(line, "#") || !strings.Contains(line, "PATH") {
			continue
		}
		pattern := regexp.MustCompile(`(?:^|[:"'\s=])` + regexp.QuoteMeta(dir) + `/?(?:$|[:"'\s;])`)
		if pattern.MatchString(line) {
			return true
		}
	}
	return false
}
