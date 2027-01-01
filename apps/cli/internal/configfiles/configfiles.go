// Package configfiles implements the shared install stage between package installation
// and post-install hooks. Mapping failures are warnings unless an approved readable
// source changed; those changes fail the install before post-install hooks. Result
// (including warnings) is persisted for inspection and cleanup.
package configfiles

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/hookscope"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type File struct {
	Destination string `json:"destination"`
	SHA256      string `json:"sha256"`
	Backup      string `json:"backup,omitempty"`
}

type Result struct {
	// Pending is written before a replacement, while Files still describes
	// the last completed copy. Older records have no pending change.
	Pending  *File    `json:"pending,omitempty"`
	Files    []File   `json:"files"`
	Warnings []string `json:"warnings,omitempty"`
	// Changed is set when a source or marker differs from a confirmed plan;
	// unlike other warnings it must fail the install.
	Changed error `json:"-"`
}

var windowsEnv = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)

// Expand supports ~/, $VAR, ${VAR}, and %VAR%. Unknown variables are errors.
// Relative sources are relative to the working directory; destinations must be
// absolute and inside HOME. No schema option currently permits external writes.
func Expand(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("empty path")
	}
	var missing string
	var homeErr error
	resolver := sdk.NewPrivilegeResolver()
	lookup := func(key string) string {
		home, err := utils.GetHomeDir()
		if key == "HOME" && runtime.GOOS != "windows" && resolver.Elevated {
			// As root, ~ is the account's home, whatever $HOME says.
			homeErr = err
			return home
		}
		value := sdk.EnvForHome(home)(key)
		if value == "" {
			missing = key
		}
		return value
	}
	path = os.Expand(path, lookup)
	path = windowsEnv.ReplaceAllStringFunc(path, func(match string) string { return lookup(match[1 : len(match)-1]) })
	if homeErr != nil {
		return "", homeErr
	}
	if missing != "" {
		return "", fmt.Errorf("unset environment variable %s", missing)
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := utils.GetHomeDir()
		if err != nil {
			return "", err
		}
		path = home + path[1:]
	}
	if strings.HasPrefix(path, "~") {
		return "", errors.New("named-user home expansion is unsupported")
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." {
			return "", errors.New("path traversal is forbidden")
		}
	}
	return filepath.Clean(path), nil
}

// recordDirs lists the folders that can hold managed-file records: the one in
// the state folder, which new records go to, and the one that earlier versions
// used whatever the state folder was.
func recordDirs(home string) []string {
	current, earlier := records.Dir(home, "config-files"), filepath.Join(home, ".local", "state", "devex", "config-files")
	if current == earlier {
		return []string{current}
	}
	return []string{current, earlier}
}

func relativeDestination(home, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("destination must be absolute and inside HOME")
	}
	rel, err := filepath.Rel(home, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return "", errors.New("destination outside HOME is denied")
	}
	for _, dir := range recordDirs(home) {
		if records, err := filepath.Rel(home, dir); err == nil && within(records, rel) {
			return "", errors.New("destination overlaps DevEx managed-file records")
		}
	}
	return rel, nil
}

// within reports whether rel is dir or inside it; both are relative to HOME.
func within(dir, rel string) bool {
	return rel == dir || strings.HasPrefix(rel, dir+string(filepath.Separator))
}

// maxSymlinks bounds symlink resolution, as the kernel does.
const maxSymlinks = 40

// resolve returns rel with every existing symlink along it followed, relative
// to HOME. Components that do not exist yet are kept as written.
func resolve(root *os.Root, home, rel string) (string, error) {
	pending := strings.Split(filepath.Clean(rel), string(filepath.Separator))
	resolved, hops := "", 0
	for len(pending) > 0 {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if resolved == "" {
				return "", fmt.Errorf("%s resolves outside HOME", filepath.Join(home, rel))
			}
			if resolved = filepath.Dir(resolved); resolved == "." {
				resolved = ""
			}
			continue
		}
		next := filepath.Join(resolved, part)
		info, err := root.Lstat(next)
		if errors.Is(err, os.ErrNotExist) {
			return filepath.Join(append([]string{next}, pending...)...), nil
		}
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", filepath.Join(home, next), err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		if hops++; hops > maxSymlinks {
			return "", fmt.Errorf("resolve %s: too many symlinks", filepath.Join(home, rel))
		}
		target, err := root.Readlink(next)
		if err != nil {
			return "", fmt.Errorf("resolve %s: %w", filepath.Join(home, next), err)
		}
		if filepath.IsAbs(target) {
			inHome, err := filepath.Rel(home, target)
			if err != nil || (inHome != "." && !filepath.IsLocal(inHome)) {
				return "", fmt.Errorf("%s links outside HOME (%s)", filepath.Join(home, next), target)
			}
			resolved, target = "", inHome
		}
		pending = append(strings.Split(target, string(filepath.Separator)), pending...)
	}
	return resolved, nil
}

// guarded is a directory no destination may resolve into.
type guarded struct {
	rels         []string    // relative to HOME, as written and with symlinks followed
	existing     fs.FileInfo // the directory, or its closest parent that exists
	missing      string      // the path from existing to the directory, or "."
	foldsCase    bool        // whether the filesystem ignores case
	name, reason string
}

// realPath follows the symlinks in the part of path that exists.
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(realPath(parent), filepath.Base(path))
}

// closestExisting returns path or its closest parent that exists, and the rest
// of path.
func closestExisting(path string) (info fs.FileInfo, parent, missing string) {
	parent, missing = path, "."
	for {
		if info, err := os.Stat(parent); err == nil {
			return info, parent, missing
		}
		up := filepath.Dir(parent)
		if up == parent {
			return nil, parent, missing
		}
		parent, missing = up, filepath.Join(filepath.Base(parent), missing)
	}
}

// ignoresCase reports whether dir can also be opened with other capitals.
func ignoresCase(dir string) bool {
	for parent := filepath.Dir(dir); parent != dir; dir, parent = parent, filepath.Dir(parent) {
		name := filepath.Base(dir)
		other := strings.ToUpper(name)
		if other == name {
			other = strings.ToLower(name)
		}
		if other == name {
			continue
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return false
		}
		same, err := os.Lstat(filepath.Join(parent, other))
		return err == nil && os.SameFile(info, same)
	}
	return false
}

// guards lists the managed-file records and the protected directories.
func guards(home string, protected []string) []guarded {
	var out []guarded
	add := func(dir, reason string) {
		g := guarded{name: dir, reason: reason}
		var parent string
		g.existing, parent, g.missing = closestExisting(dir)
		g.foldsCase = g.missing != "." && ignoresCase(parent)
		for _, paths := range [][2]string{{home, dir}, {realPath(home), realPath(dir)}} {
			if rel, err := filepath.Rel(paths[0], paths[1]); err == nil && filepath.IsLocal(rel) {
				g.rels = append(g.rels, rel)
			}
		}
		out = append(out, g)
	}
	for _, dir := range recordDirs(home) {
		add(dir, "DevEx managed-file records")
	}
	for _, dir := range protected {
		add(filepath.Clean(dir), "DevEx's own directory")
	}
	return out
}

// contains reports whether rel, or resolved with its symlinks followed, is in g.
// Comparing the directories themselves also finds another spelling of the path
// on a filesystem that ignores case.
func (g guarded) contains(root *os.Root, rel, resolved string) bool {
	for _, dir := range g.rels {
		if within(dir, rel) || within(dir, resolved) {
			return true
		}
	}
	if g.existing == nil || (g.missing != "." && !g.foldsCase) {
		return false
	}
	for dir, rest := resolved, "."; ; dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest) {
		if info, err := root.Stat(dir); err == nil && os.SameFile(info, g.existing) {
			return g.missing == "." || within(strings.ToLower(g.missing), strings.ToLower(rest))
		}
		if dir == "." {
			return false
		}
	}
}

// checkResolved refuses rel when, with symlinks in its path followed, it lands
// inside a guarded directory.
func checkResolved(root *os.Root, home, rel string, guarded []guarded) error {
	real, err := resolve(root, home, rel)
	if err != nil {
		return err
	}
	for _, g := range guarded {
		if g.contains(root, rel, real) {
			return fmt.Errorf("destination resolves to %s, inside %s %s; choose a destination outside it", filepath.Join(home, real), g.reason, g.name)
		}
	}
	return nil
}

// load returns app's record. A copy that is only in an earlier record counts
// too; the current record wins when both have it.
func load(home, app string) (Result, error) {
	result, err := loadRecords(home, app)
	if err == nil && result.Pending != nil {
		err = result.recoverCopy(home)
	}
	return result, err
}

// loadForApply also completes an interrupted copy. An original that only got as
// far as its backup goes back first, so that the pass finds it in its place.
func (p copyPass) loadForApply(app string) (Result, error) {
	result, err := loadRecords(p.home, app)
	if err != nil || result.Pending == nil {
		return result, err
	}
	displaced, err := p.restoreOriginal(result)
	if err != nil {
		return result, err
	}
	if displaced {
		result.Pending = nil
	} else if err := result.recoverCopy(p.home); err != nil {
		return result, err
	}
	if p.update != nil {
		p.update.Recovered = true
	}
	if !p.dryRun {
		err = save(p.home, app, result)
	}
	return result, err
}

// restoreOriginal reports whether the interrupted copy had moved the original
// to a new backup without putting the copy in its place, and moves it back.
func (p copyPass) restoreOriginal(result Result) (bool, error) {
	file := *result.Pending
	if file.Backup == "" || slices.ContainsFunc(result.Files, func(old File) bool { return old.Destination == file.Destination && old.Backup == file.Backup }) {
		return false, nil
	}
	rel, err := relativeDestination(p.home, file.Destination)
	if err != nil {
		return false, err
	}
	backup, err := relativeDestination(p.home, file.Backup)
	if err != nil {
		return false, err
	}
	if _, err := p.root.Lstat(rel); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	original, err := p.root.ReadFile(backup)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if p.dryRun {
		p.preview[rel] = original
		return true, nil
	}
	return true, p.root.Rename(backup, rel)
}

func loadRecords(home, app string) (Result, error) {
	var result Result
	loaded := false
	for _, dir := range recordDirs(home) {
		var record Result
		found, err := records.Load(home, dir, app, &record)
		if err != nil {
			return result, err
		}
		if !loaded {
			result, loaded = record, found
			continue
		}
		for _, file := range record.Files {
			if !slices.ContainsFunc(result.Files, func(f File) bool { return f.Destination == file.Destination }) {
				result.Files = append(result.Files, file)
			}
		}
	}
	return result, nil
}

func (r *Result) recordCopy(file File) {
	for i := range r.Files {
		if r.Files[i].Destination == file.Destination {
			r.Files[i] = file
			return
		}
	}
	r.Files = append(r.Files, file)
}

// A rename can succeed even if the process never gets to save the final
// record. Keep an intervening edit protected, including on a new destination.
func (r *Result) recoverCopy(home string) error {
	file := *r.Pending
	r.Pending = nil
	state, err := CopyState(file)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(r.Files, func(old File) bool { return old.Destination == file.Destination }) {
		if state == "unchanged" {
			r.recordCopy(file)
		}
		return nil
	}
	if file.Backup != "" {
		rel, err := relativeDestination(home, file.Backup)
		if err != nil {
			return err
		}
		root, err := os.OpenRoot(home)
		if err != nil {
			return err
		}
		defer root.Close()
		if _, err = root.Lstat(rel); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	} else if state == "missing" {
		return nil
	}
	r.recordCopy(file)
	return nil
}

// save writes app's current record. An earlier one stays: it can belong to an
// installation that uses another state folder.
func save(home, app string, result Result) error {
	return records.Save(home, recordDirs(home)[0], app, result)
}

// keep leaves only files in app's records after the other copies were undone,
// and removes the records when there are none.
func keep(home, app string, files []File) error {
	var failures []error
	for i, dir := range recordDirs(home) {
		if len(files) == 0 {
			failures = append(failures, records.Remove(home, dir, app))
			continue
		}
		found, err := records.Load(home, dir, app, &Result{})
		if err == nil && (found || i == 0) {
			err = records.Save(home, dir, app, Result{Files: files})
		}
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// Options adjusts ApplyWithOptions.
type Options struct {
	// Protected lists directories no destination may be inside, also when a
	// symlink in the destination's path leads there.
	Protected []string
	// Update protects the files of an already installed application.
	Update *Update
}

// Apply copies regular files only when their marker conditions match, backs up
// conflicts, leaves identical destinations unchanged, and records copies by
// content hash. A destination that already matched before DevEx wrote it is
// not recorded, so cleanup and revert never remove it. Dry runs validate and
// describe the same plan without creating directories, backups, files, or
// manifests. emit receives plan/warnings.
func Apply(ctx context.Context, app string, mappings []types.ConfigFile, dryRun bool, emit func(string)) Result {
	return ApplyWithOptions(ctx, app, mappings, dryRun, emit, Options{})
}

// ApplyWithOptions is Apply with options.
func ApplyWithOptions(ctx context.Context, app string, mappings []types.ConfigFile, dryRun bool, emit func(string), opts Options) Result {
	if !dryRun {
		defer hookscope.Write()()
	}
	result := Result{}
	if len(mappings) == 0 {
		return result
	}
	warn := func(mapping types.ConfigFile, err error) {
		if result.Changed == nil && errors.Is(err, execinputs.ErrChanged) {
			result.Changed = err
		}
		message := fmt.Sprintf("%s: config_files %q -> %q: %v", app, mapping.Source, mapping.Destination, err)
		result.Warnings = append(result.Warnings, message)
		if opts.Update != nil {
			opts.Update.Problems = append(opts.Update.Problems, Problem{Destination: destinationKey(mapping.Destination), Detail: message})
		}
		if emit != nil {
			emit("Warning: " + message)
		}
	}
	eligible := make([]int, 0, len(mappings))
	for i, m := range mappings {
		if len(m.RequiresAny) == 0 {
			eligible = append(eligible, i)
			continue
		}
		matched, invalid := false, false
		for _, marker := range m.RequiresAny {
			path, err := Expand(marker)
			if err != nil {
				warn(m, fmt.Errorf("evaluate required marker %q: %w", marker, err))
				invalid = true
				break
			}
			info, err := os.Stat(path)
			present := err == nil && info.Mode().IsRegular()
			if verifyErr := execinputs.VerifyMarker(ctx, path, present); verifyErr != nil {
				warn(m, verifyErr)
				invalid = true
				break
			}
			if present {
				matched = true
				break
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				warn(m, fmt.Errorf("access required marker %q: %w", marker, err))
				invalid = true
				break
			}
		}
		if matched {
			eligible = append(eligible, i)
		} else if !invalid && emit != nil && opts.Update == nil {
			emit(fmt.Sprintf("Skip %s: none of the required files exist (%s)", m.Destination, strings.Join(m.RequiresAny, ", ")))
		}
	}
	if len(eligible) == 0 {
		return result
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		for _, i := range eligible {
			warn(mappings[i], err)
		}
		return result
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		for _, i := range eligible {
			warn(mappings[i], err)
		}
		return result
	}
	defer root.Close()
	pass := copyPass{root: root, home: home, guarded: guards(home, opts.Protected), dryRun: dryRun, emit: emit, update: opts.Update, preview: map[string][]byte{}}
	previous, err := pass.loadForApply(app)
	if err != nil {
		if opts.Update != nil {
			opts.Update.Err = err
		}
		for _, i := range eligible {
			warn(mappings[i], fmt.Errorf("read managed-file record: %w", err))
		}
		return result
	}
	result.Files = previous.Files
	update := opts.Update
	if !dryRun {
		pass.prepare = func(file File) error {
			pending := result
			pending.Pending = &file
			return save(home, app, pending)
		}
	}
	for _, i := range eligible {
		m := mappings[i]
		pass.index = i
		if err := ctx.Err(); err != nil {
			warn(m, err)
			break
		}
		file, err := pass.applyOne(ctx, m, previousCopy(result, m))
		if err != nil {
			if update != nil && file.Destination != "" {
				update.Err = errors.Join(update.Err, err)
			}
			if errors.Is(err, errOriginalMoved) {
				// Keep the backup on record, so that uninstall puts it back.
				result.recordCopy(file)
				err = errors.Join(err, save(home, app, result))
			}
			warn(m, err)
			continue
		}
		if file.Destination == "" {
			if update != nil && update.unsaved(result, i, m) {
				update.Recovered = true
			}
			continue // already matched and not DevEx's copy: not taken over
		}
		if update != nil {
			update.Changed = true
			update.Copies = append(update.Copies, file)
			update.appliedCopy(i)
		}
		result.recordCopy(file)
		if !dryRun {
			// Persist each completed mapping, even if a later mapping fails.
			if err := save(home, app, result); err != nil {
				warn(m, fmt.Errorf("record managed copy: %w", err))
				if update != nil {
					update.Err = err
					return result
				}
			}
		}
	}
	if !dryRun && update == nil {
		if err := save(home, app, result); err != nil {
			warn(types.ConfigFile{}, fmt.Errorf("record install result: %w", err))
		}
	}
	return result
}

// previousCopy returns the recorded copy for m's destination, if any.
func previousCopy(previous Result, m types.ConfigFile) *File {
	destination, err := Expand(m.Destination)
	if err != nil {
		return nil
	}
	for i := range previous.Files {
		if previous.Files[i].Destination == destination {
			return &previous.Files[i]
		}
	}
	return nil
}

// sourceAccessError keeps optional-source failures as warnings, but a source
// approved as readable must remain readable and regular during execution.
// Preserve the underlying I/O error alongside ErrChanged for diagnostics.
func sourceAccessError(ctx context.Context, source string, cause error) error {
	if inputs, pinned := execinputs.Pinned(ctx); pinned {
		if approved, known := inputs.Files[source]; known && approved != execinputs.Missing {
			return fmt.Errorf("source %s %w; cannot read the approved file: %w", source, execinputs.ErrChanged, cause)
		}
	}
	return cause
}

type copyPass struct {
	root    *os.Root
	home    string
	guarded []guarded
	dryRun  bool
	emit    func(string)
	update  *Update
	index   int
	preview map[string][]byte
	prepare func(File) error
}

// applyOne copies one mapping. A destination that still holds the previously
// recorded copy is DevEx's own file: it is replaced without a new backup and
// keeps the backup of the user's original file. A destination that already
// matches but is not DevEx's copy returns an empty File: it is left alone and
// not recorded.
func (p copyPass) applyOne(ctx context.Context, m types.ConfigFile, recorded *File) (File, error) {
	source, err := Expand(m.Source)
	if err != nil {
		return File{}, err
	}
	destination, rel, err := p.checkedDestination(m.Destination)
	if err != nil {
		return File{}, err
	}
	data, err := readSource(ctx, source)
	if err != nil {
		return File{}, err
	}
	return p.applyContents(source, destination, rel, data, recorded)
}

func (p copyPass) checkedDestination(path string) (string, string, error) {
	destination, err := Expand(path)
	if err != nil {
		return "", "", err
	}
	rel, err := relativeDestination(p.home, destination)
	if err != nil {
		return "", "", err
	}
	return destination, rel, checkResolved(p.root, p.home, rel, p.guarded)
}

func (p copyPass) applyContents(source, destination, rel string, data []byte, recorded *File) (File, error) {
	file := File{Destination: destination, SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	existing, err := p.existing(rel)
	if err != nil {
		return File{}, err
	}
	own := existing != nil && recorded != nil && fmt.Sprintf("%x", sha256.Sum256(existing)) == recorded.SHA256
	if own || (existing == nil && recorded != nil) {
		file.Backup = recorded.Backup
	}
	if existing != nil && bytes.Equal(existing, data) {
		return p.unchangedCopy(file, own), nil
	}
	if !own && p.update.keep(file, recorded, existing == nil, p.emit) {
		return File{}, nil
	}
	backup := ""
	if !own && existing != nil {
		backup = p.newBackup(destination)
		file.Backup = backup
	}
	if p.emit != nil {
		describeCopy(source, destination, backup, own, p.dryRun && p.update != nil, p.emit)
	}
	if p.dryRun {
		p.preview[rel] = data
		return file, nil
	}
	if err := p.prepare(file); err != nil {
		return file, fmt.Errorf("prepare managed-file record: %w", err)
	}
	return file, writeCopy(p.root, p.home, rel, backup, data, func() error {
		current, err := p.existing(rel)
		if err == nil && ((current == nil) != (existing == nil) || !bytes.Equal(current, existing)) {
			err = errDestinationChanged
		}
		return err
	})
}

var backupTime = time.Now

// newBackup returns a name that is still free. The clock of Windows is coarse
// enough for two applications that replace one file to get the same time, and
// the second backup would overwrite the user's original.
func (p copyPass) newBackup(destination string) string {
	for at := backupTime().UTC(); ; at = at.Add(1) {
		backup := destination + "." + at.Format("20060102T150405.000000000") + ".devex-bak"
		rel, err := relativeDestination(p.home, backup)
		if err != nil {
			return backup
		}
		if _, err := p.root.Lstat(rel); err != nil {
			return backup
		}
	}
}

func readSource(ctx context.Context, source string) ([]byte, error) {
	info, err := os.Stat(source)
	if err != nil {
		return nil, sourceAccessError(ctx, source, fmt.Errorf("read source: %w", err))
	}
	if !info.Mode().IsRegular() {
		return nil, sourceAccessError(ctx, source, errors.New("source must be a regular file"))
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return nil, sourceAccessError(ctx, source, fmt.Errorf("read source: %w", err))
	}
	// A confirmed install copies only the content that was confirmed.
	if err := execinputs.VerifyFile(ctx, source, data); err != nil {
		return nil, err
	}
	return data, nil
}

func (p copyPass) existing(rel string) ([]byte, error) {
	if data, ok := p.preview[rel]; ok {
		return data, nil
	}
	root := p.root
	info, err := root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("access destination: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("destination must be a regular file (symlinks are denied)")
	}
	data, err := root.ReadFile(rel)
	if err != nil {
		return nil, fmt.Errorf("read destination: %w", err)
	}
	return data, nil
}

func (p copyPass) unchangedCopy(file File, own bool) File {
	if p.update != nil {
		p.update.appliedCopy(p.index)
		p.update.Matches = append(p.update.Matches, file.Destination)
		return File{}
	}
	if p.emit != nil {
		p.emit(fmt.Sprintf("Unchanged %s", file.Destination))
	}
	if !own {
		return File{}
	}
	return file
}

func describeCopy(source, destination, backup string, own, previewUpdate bool, emit func(string)) {
	if own {
		emit(fmt.Sprintf("Update %s (replacing DevEx's earlier copy)", destination))
		return
	}
	if backup != "" {
		// The execution timestamp isn't known when confirming an update.
		if previewUpdate {
			emit("Back up " + destination)
		} else {
			emit(fmt.Sprintf("Back up %s -> %s", destination, backup))
		}
	}
	emit(fmt.Sprintf("Copy %s -> %s (create parent directories)", source, destination))
}

var renameCopy = (*os.Root).Rename

// errOriginalMoved means that the user's file is only in its backup.
var errOriginalMoved = errors.New("the original is only in its backup")

// errDestinationChanged protects an edit saved while DevEx was working.
var errDestinationChanged = errors.New("the file changed while DevEx was replacing it; run the command again")

// writeCopy calls recheck right before it replaces a file without a backup.
func writeCopy(root *os.Root, home, rel, backup string, data []byte, recheck func() error) error {
	if err := homeowner.MkdirAllIn(root, filepath.Dir(rel), 0700); err != nil {
		return fmt.Errorf("create destination parent: %w", err)
	}
	// Write a sibling first; a failed write never displaces the user's file.
	tmp := rel + fmt.Sprintf(".%d.devex-tmp", time.Now().UnixNano())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return fmt.Errorf("write destination: %w", err)
	}
	defer func() { _ = root.Remove(tmp) }()
	_, writeErr := f.Write(data)
	var ownErr error
	if writeErr == nil {
		ownErr = homeowner.Own(f)
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, ownErr, closeErr); err != nil {
		return err
	}
	if backup != "" {
		backupRel, err := relativeDestination(home, backup)
		if err != nil {
			return err
		}
		if err := root.Rename(rel, backupRel); err != nil {
			return fmt.Errorf("backup destination: %w", err)
		}
		if err := renameCopy(root, tmp, rel); err != nil {
			if restoreErr := root.Rename(backupRel, rel); restoreErr != nil {
				return fmt.Errorf("replace destination: %w: %w", errOriginalMoved, errors.Join(err, restoreErr))
			}
			return fmt.Errorf("replace destination: %w", err)
		}
		return nil
	}
	if err := recheck(); err != nil {
		return fmt.Errorf("replace destination: %w", err)
	}
	if err := renameCopy(root, tmp, rel); err != nil {
		return fmt.Errorf("replace destination: %w", err)
	}
	return nil
}

// ReadResult returns persisted copies and warnings for an application's last stage.
func ReadResult(app string) (Result, error) {
	home, err := utils.GetHomeDir()
	if err != nil {
		return Result{}, err
	}
	return load(home, app)
}

// Cleanup undoes an application's recorded copies when it is uninstalled: an
// unchanged copy is replaced by the backup of the original file, or removed when
// there is none. A copy the user has changed is kept, and so is its backup; emit
// receives each action and where a kept original is. A dry run changes nothing.
// The record stays, so an uninstall that fails later can be run again without
// mistaking the user's files for DevEx's; call Forget once it is complete. All
// access stays beneath HOME.
func Cleanup(app string, dryRun bool, emit func(string)) error {
	return undoCopies(app, nil, true, dryRun, emit)
}

// Forget removes an application's managed-file record, but no files.
func Forget(app string) error {
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	return keep(home, app, nil)
}

// UserFiles returns the paths in an application's record that hold the user's
// own content once it is cleaned up: originals and the backups they come from,
// and copies the user has changed.
func UserFiles(app string) ([]string, error) {
	home, err := utils.GetHomeDir()
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	result, err := load(home, app)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, file := range result.Files {
		rel, err := relativeDestination(home, file.Destination)
		if err != nil {
			return nil, err
		}
		state, err := copyState(root, rel, file)
		if err != nil {
			return nil, err
		}
		var backup []string
		if file.Backup != "" {
			backupRel, err := relativeDestination(home, file.Backup)
			if err != nil {
				return nil, err
			}
			if _, err := root.Lstat(backupRel); err == nil {
				backup = []string{file.Backup}
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		if len(backup) > 0 || state == "modified" {
			paths = append(append(paths, file.Destination), backup...)
		}
	}
	return paths, nil
}

// ErrRecordChanged reports that an application's managed-file record differs
// from the one a caller approved.
var ErrRecordChanged = errors.New("the managed configuration-file record changed since it was approved")

// CleanupRecorded is Cleanup bound to an approved record: it changes nothing
// and returns ErrRecordChanged unless the current record lists exactly the
// approved files.
func CleanupRecorded(app string, approved []File, emit func(string)) error {
	return undoCopies(app, &approved, true, false, emit)
}

func sameFiles(a, b []File) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Revert undoes recorded copies: an unchanged copy is replaced by the backup of
// the original file, or removed when there was none. A copy the user has
// changed since is kept, and so is its backup; each is reported. A copy whose
// recorded backup is missing, inaccessible or not a regular file is kept, as
// is any copy that could not be reverted, and an error says what to do. With
// dryRun nothing changes. Only reverted copies leave the record, which is
// removed once none remain.
func Revert(app string, dryRun bool, emit func(string)) error {
	return undoCopies(app, nil, false, dryRun, emit)
}

// undoCopies implements Revert and, with uninstall set, Cleanup, which removes
// a copy whose backup is gone and leaves the record alone.
func undoCopies(app string, approved *[]File, uninstall, dryRun bool, emit func(string)) error {
	command := "rollback"
	if uninstall {
		command = "uninstall"
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	result, err := load(home, app)
	if err != nil {
		return err
	}
	if approved != nil && !sameFiles(result.Files, *approved) {
		return fmt.Errorf("%s: %w; prepare the uninstall again", app, ErrRecordChanged)
	}
	say := func(format string, args ...any) {
		if emit != nil {
			emit(fmt.Sprintf(format, args...))
		}
	}
	var failures []error
	var kept []File
	for _, file := range result.Files {
		rel, err := relativeDestination(home, file.Destination)
		if err != nil {
			failures = append(failures, err)
			kept = append(kept, file)
			continue
		}
		state, err := copyState(root, rel, file)
		if err != nil {
			failures = append(failures, err)
			kept = append(kept, file)
			continue
		}
		if state == "modified" {
			kept = append(kept, file)
			say(keepChanged, file.Destination)
			if file.Backup != "" {
				say("  %s", originalLocation(root, home, file.Backup))
			}
			continue
		}
		backupRel := ""
		if file.Backup != "" {
			if backupRel, err = relativeDestination(home, file.Backup); err != nil {
				failures = append(failures, fmt.Errorf("restore %s from %s: %w", file.Destination, file.Backup, err))
				kept = append(kept, file)
				continue
			}
			info, err := root.Lstat(backupRel)
			switch {
			case errors.Is(err, os.ErrNotExist) && state == "missing":
				// Nothing is left to restore or remove.
				say("Forget %s: neither it nor its backup %s exists", file.Destination, file.Backup)
				continue
			case errors.Is(err, os.ErrNotExist) && uninstall:
				say("The original of %s can't be put back: its backup %s no longer exists", file.Destination, file.Backup)
				backupRel = ""
			case errors.Is(err, os.ErrNotExist):
				failures = append(failures, fmt.Errorf("cannot restore %s: its backup %s is missing; %s and its record were kept; put the original back at %s, or delete %s if you no longer need it, then run the %s again", file.Destination, file.Backup, file.Destination, file.Backup, file.Destination, command))
				kept = append(kept, file)
				continue
			case err != nil:
				failures = append(failures, fmt.Errorf("cannot restore %s: its backup %s is not accessible (%w); %s and its record were kept; fix access to the backup, then run the %s again", file.Destination, file.Backup, err, file.Destination, command))
				kept = append(kept, file)
				continue
			case !info.Mode().IsRegular():
				failures = append(failures, fmt.Errorf("cannot restore %s: its backup %s is not a regular file; %s and its record were kept; put the original back at %s, then run the %s again", file.Destination, file.Backup, file.Destination, file.Backup, command))
				kept = append(kept, file)
				continue
			}
		}
		switch {
		case backupRel != "":
			say("Restore %s from %s", file.Destination, file.Backup)
		case state == "unchanged":
			say("Remove %s", file.Destination)
		default:
			continue // missing and nothing to restore
		}
		if dryRun {
			continue
		}
		if backupRel != "" {
			// Rename over the deployed copy: if it fails, that copy stays.
			if err := root.Rename(backupRel, rel); err != nil {
				failures = append(failures, fmt.Errorf("restore %s from %s: %w", file.Destination, file.Backup, err))
				kept = append(kept, file)
			}
			continue
		}
		if err := root.Remove(rel); err != nil {
			failures = append(failures, fmt.Errorf("remove %s: %w", file.Destination, err))
			kept = append(kept, file)
		}
	}
	if !dryRun && !uninstall {
		// Keep records only for copies that were not reverted.
		if err := keep(home, app, kept); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// originalLocation says where the user's original is after a kept copy.
func originalLocation(root *os.Root, home, backup string) string {
	if rel, err := relativeDestination(home, backup); err == nil {
		if _, err := root.Lstat(rel); errors.Is(err, os.ErrNotExist) {
			return fmt.Sprintf("Its backup %s was already restored or removed", backup)
		}
	}
	return "The original is still at " + backup
}

// CopyState reports whether a recorded copy is "unchanged", "modified" or "missing".
func CopyState(file File) (string, error) {
	home, err := utils.GetHomeDir()
	if err != nil {
		return "", err
	}
	rel, err := relativeDestination(home, file.Destination)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return copyState(root, rel, file)
}

func copyState(root *os.Root, rel string, file File) (string, error) {
	info, err := root.Lstat(rel)
	if errors.Is(err, os.ErrNotExist) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "modified", nil
	}
	data, err := root.ReadFile(rel)
	if err != nil {
		return "", err
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != file.SHA256 {
		return "modified", nil
	}
	return "unchanged", nil
}

// RestoreRecord reinstates managed copies unless another install already recorded its own.
func RestoreRecord(app string, files []File) error {
	if len(files) == 0 {
		return nil
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	for _, dir := range recordDirs(home) {
		if found, err := records.Load(home, dir, app, &Result{}); found || err != nil {
			return err
		}
	}
	return save(home, app, Result{Files: files})
}
