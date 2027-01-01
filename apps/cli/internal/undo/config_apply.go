package undo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/dotfiles"

	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

const (
	configApply = "config-apply"
	snapshotKey = "snapshot"
	copyRecord  = "config-files"
	shellRecord = "shell-lines"
	unitRecord  = "systemd-units"
)

type configRepository struct {
	base string
	repo types.Repository
}

var activeRepository atomic.Pointer[configRepository]

// RegisterConfigRepository supplies the CLI's open datastore to every undo
// entry point, including recovery. Never use it for another configuration.
func RegisterConfigRepository(base string, repo types.Repository) {
	activeRepository.Store(&configRepository{base, repo})
}

type ApplyTarget struct {
	Name         string
	Paths, Units []string
	Shell        bool
}

type applySnapshot struct {
	Files map[string]*appliedFile
	// Shell holds only the DevEx block of each startup file, so the rest of the
	// file never reaches the snapshot and may be edited before undo.
	Shell       []appliedShell
	startup     setupundo.RCSnapshot
	Records     []appliedRecord
	Definitions map[string]*appliedValue
	Receipts    map[string]string
	Units       map[string]appliedUnits
	Restoring   bool
}

type appliedValue struct {
	Before []byte
	After  string
}
type appliedFile struct {
	appliedValue
	Mode os.FileMode
	// Backup holds the file as it was before, so that undo can move it back.
	Backup string
	// Copies holds the other backups of the apply, by path and checksum: copies
	// that one application made and another one replaced.
	Copies  map[string]string
	backups []string
	copies  []string
}
type appliedShell struct {
	Change setupundo.Change
	After  string
}
type appliedRecord struct {
	Name, Kind string
	appliedValue
}
type appliedUnits struct {
	Names  []string
	Before []systemduser.Stopped
	After  string
}

func checksum(data []byte) string {
	if data == nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
func digestJSON(value any) string {
	data, _ := json.Marshal(value)
	return checksum(data)
}

func applyReceipt(repo types.Repository, name string) (string, error) {
	value, err := repo.Get("installed-app-receipt:" + strings.ToLower(strings.TrimSpace(name)))
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return "", err
	}
	return checksum([]byte(value)), nil
}

func definitionKey(name string) string {
	return "installed-app-definition:" + strings.ToLower(strings.TrimSpace(name))
}

func (r appliedRecord) read(home string) ([]byte, error) {
	if r.Kind != copyRecord && r.Kind != shellRecord && r.Kind != unitRecord {
		return nil, errors.New("unknown application record")
	}
	var data json.RawMessage
	_, err := records.Load(home, records.Dir(home, r.Kind), r.Name, &data)
	return data, err
}

func (s *applySnapshot) captureRecords(home string, repo types.Repository) error {
	apps, err := repo.ListApps()
	if err != nil {
		return err
	}
	// Removing a shared line or unit can transfer it to any tracked application.
	for _, app := range apps {
		for _, kind := range []string{copyRecord, shellRecord, unitRecord} {
			if kind == copyRecord && s.Definitions[app.Name] == nil {
				continue
			}
			r := appliedRecord{Name: app.Name, Kind: kind}
			r.Before, err = r.read(home)
			if err != nil {
				return err
			}
			s.Records = append(s.Records, r)
		}
	}
	return nil
}

func (s *applySnapshot) captureShell(ctx context.Context, home string) error {
	// A declared whole-file copy of a startup file is guarded as a copy, also
	// when the startup file is a link to it.
	copied := map[string]bool{}
	for path := range s.Files {
		copied[path] = true
		if target, err := filepath.EvalSymlinks(path); err == nil {
			copied[target] = true
		}
	}
	// A changed application can also leave a profile written from another shell.
	profiles := shellrc.SelectedShell(ctx) == shellrc.PowerShell || shellrc.HasProfileHistory(home)
	paths, err := setupundo.ShellRCPaths(ctx, home, profiles)
	if err != nil {
		return fmt.Errorf("snapshot PowerShell profiles: %w", err)
	}
	paths = slices.DeleteFunc(paths, func(path string) bool {
		target, err := filepath.EvalSymlinks(path)
		return copied[path] || (err == nil && copied[target])
	})
	s.startup = setupundo.SnapshotShellRC(paths)
	return nil
}

func (u appliedUnits) deactivate(ctx context.Context, name string, dry bool) ([]systemduser.Stopped, error) {
	units, err := systemduser.Recorded(name)
	if err != nil {
		return nil, err
	}
	keep := slices.DeleteFunc(units, func(unit string) bool { return slices.Contains(u.Names, unit) })
	_, stopped, err := systemduser.Deactivate(ctx, name, systemduser.RetireOptions{Keep: keep}, systemduser.Options{Dry: dry, PreserveRecord: true})
	return stopped, err
}

func (s *applySnapshot) capture(ctx context.Context, home string, repo types.Repository, targets []ApplyTarget) error {
	s.Files = map[string]*appliedFile{}
	s.Definitions = map[string]*appliedValue{}
	s.Receipts = map[string]string{}
	s.Units = map[string]appliedUnits{}
	for _, target := range targets {
		if err := s.captureApp(ctx, repo, target); err != nil {
			return err
		}
	}
	return s.captureFiles(ctx, home, repo, targets)
}

func (s *applySnapshot) captureApp(ctx context.Context, repo types.Repository, target ApplyTarget) error {
	data, err := repo.Get(definitionKey(target.Name))
	if err != nil {
		return err
	}
	s.Definitions[target.Name] = &appliedValue{Before: []byte(data)}
	s.Receipts[target.Name], err = applyReceipt(repo, target.Name)
	if err != nil {
		return err
	}
	for _, path := range target.Paths {
		s.Files[path] = &appliedFile{}
	}
	if len(target.Units) > 0 {
		u := appliedUnits{Names: target.Units}
		u.Before, err = u.deactivate(ctx, target.Name, true)
		if err != nil {
			return err
		}
		s.Units[target.Name] = u
	}
	return nil
}

func (s *applySnapshot) captureFiles(ctx context.Context, home string, repo types.Repository, targets []ApplyTarget) error {
	if slices.ContainsFunc(targets, func(t ApplyTarget) bool { return t.Shell }) {
		if err := s.captureShell(ctx, home); err != nil {
			return err
		}
	}
	if err := s.captureRecords(home, repo); err != nil {
		return err
	}
	return configfiles.WithDestinations(dotfiles.ProtectedDirs(home), func(d configfiles.Destinations) error {
		for path, f := range s.Files {
			data, err := d.Read(path)
			if err != nil {
				return fmt.Errorf("snapshot %s: %w", path, err)
			}
			f.Before = data
			if f.Mode, err = d.Mode(path); err != nil {
				return fmt.Errorf("snapshot %s: %w", path, err)
			}
		}
		return nil
	})
}

// FinishInterruptedCopies completes what a killed run left half done, and names
// the applications it did that for. That is a change of its own: undo goes back
// to the state after it.
func FinishInterruptedCopies(targets []ApplyTarget) ([]string, error) {
	home, err := utils.GetHomeDir()
	if err != nil {
		return nil, err
	}
	var finished []string
	err = configfiles.WithDestinations(dotfiles.ProtectedDirs(home), func(d configfiles.Destinations) error {
		for _, target := range targets {
			done, err := d.FinishInterrupted(target.Name)
			if err != nil {
				return fmt.Errorf("finish interrupted copy of %s: %w", target.Name, err)
			}
			if done {
				finished = append(finished, target.Name)
			}
		}
		return nil
	})
	return finished, err
}

// BeginConfigApply records an unfinished operation before any file changes. Call
// FinishInterruptedCopies first. The caller holds the configuration lock through
// the returned finish call.
func (um *UndoManager) BeginConfigApply(ctx context.Context, repo types.Repository, targets []ApplyTarget) (func() error, error) {
	home, err := utils.GetHomeDir()
	if err != nil {
		return nil, err
	}
	var s applySnapshot
	if err := s.capture(ctx, home, repo, targets); err != nil {
		return nil, err
	}
	id := uuid.NewString()
	dir := records.Dir(home, configApply)
	if err := records.Save(home, dir, id, s); err != nil {
		return nil, err
	}
	ts := now()
	op := &UndoOperation{ID: configApply + "-" + ts.Format("20060102-150405") + "-" + id[:8], Operation: configApply, Description: "Apply application configuration", Timestamp: ts, CanUndo: true, CannotUndo: "config apply did not finish; its changes cannot be verified", Metadata: map[string]any{snapshotKey: id}}
	if err := um.saveToHistory(op); err != nil {
		return nil, errors.Join(fmt.Errorf("save undo history: %w", err), records.Remove(home, dir, id))
	}
	return func() error {
		changed, err := s.complete(context.WithoutCancel(ctx), home, repo)
		if err != nil {
			return err
		}
		if changed {
			if err := records.Save(home, dir, id, s); err != nil {
				return err
			}
		} else if err := records.Remove(home, dir, id); err != nil {
			return err
		}
		return um.finishApply(home, op.ID, changed)
	}, nil
}

func (um *UndoManager) finishApply(home, id string, changed bool) error {
	release, err := um.lockHistory()
	if err != nil {
		return err
	}
	defer release()
	history, err := um.getHistory()
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	found := false
	operations := history.Operations
	history.Operations = operations[:0]
	for _, op := range operations {
		if op.ID == id {
			found = true
			if !changed {
				continue
			}
			op.CannotUndo = ""
		}
		history.Operations = append(history.Operations, op)
		if key, ok := op.Metadata[snapshotKey].(string); ok && op.Operation == configApply && op.CanUndo {
			keep[fmt.Sprintf("%x.json", sha256.Sum256([]byte(key)))] = true
		}
	}
	if !found {
		return errors.New("config apply is missing from undo history")
	}
	if err := um.saveHistory(history); err != nil {
		return err
	}
	return pruneSnapshots(home, keep)
}

func pruneSnapshots(home string, keep map[string]bool) error {
	dir := records.Dir(home, configApply)
	base, rel := filepath.Dir(dir), filepath.Base(dir)
	if child, err := filepath.Rel(home, dir); err == nil && filepath.IsLocal(child) {
		base, rel = home, child
	}
	parent, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer parent.Close()
	root, err := parent.OpenRoot(rel)
	if err != nil {
		return err
	}
	defer root.Close()
	files, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, file := range files {
		if len(file.Name()) == sha256.Size*2+len(".json") && strings.HasSuffix(file.Name(), ".json") && !keep[file.Name()] {
			if err := root.Remove(file.Name()); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *applySnapshot) complete(ctx context.Context, home string, repo types.Repository) (bool, error) {
	changed := false
	for name, v := range s.Definitions {
		data, err := repo.Get(definitionKey(name))
		if err != nil {
			return false, err
		}
		v.After = checksum([]byte(data))
		changed = changed || v.After != checksum(v.Before)
	}
	for name, u := range s.Units {
		state, err := u.deactivate(ctx, name, true)
		if err != nil {
			return false, err
		}
		u.After = digestJSON(state)
		changed = changed || u.After != digestJSON(u.Before)
		s.Units[name] = u
	}
	if err := s.finishRecords(home); err != nil {
		return false, err
	}
	err := configfiles.WithDestinations(dotfiles.ProtectedDirs(home), s.finishFiles)
	for _, change := range s.startup.Changes() {
		shell := appliedShell{Change: change}
		block, shellErr := shell.digest([]string{change.Path})
		if shellErr != nil {
			return false, errors.Join(err, shellErr)
		}
		shell.After = block
		s.Shell = append(s.Shell, shell)
	}
	return changed || len(s.Files) > 0 || len(s.Shell) > 0 || slices.ContainsFunc(s.Records, func(r appliedRecord) bool { return checksum(r.Before) != r.After }), err
}

func (s *applySnapshot) finishFiles(d configfiles.Destinations) error {
	for path, f := range s.Files {
		data, err := d.Read(path)
		if err != nil {
			return err
		}
		f.After = checksum(data)
		if f.After == checksum(f.Before) {
			delete(s.Files, path)
			continue
		}
		// When two applications wrote the file, one backup holds the copy of the other.
		for _, backup := range f.backups {
			data, err := d.Read(backup)
			if err != nil {
				return err
			}
			switch hash := checksum(data); {
			case data == nil:
			case f.Before != nil && hash == checksum(f.Before):
				f.Backup = backup
			case slices.Contains(f.copies, hash):
				// Anything else in a backup is an edit, and stays.
				if f.Copies == nil {
					f.Copies = map[string]string{}
				}
				f.Copies[backup] = hash
			}
		}
	}
	return nil
}

func (s *applySnapshot) finishRecords(home string) error {
	kept := s.Records[:0]
	for _, r := range s.Records {
		data, err := r.read(home)
		if err != nil {
			return err
		}
		r.After = checksum(data)
		if r.After == checksum(r.Before) && s.Definitions[r.Name] == nil {
			continue
		}
		kept = append(kept, r)
		if r.Kind == copyRecord && r.After != "" {
			if err := s.findBackups(data, r.Before); err != nil {
				return err
			}
		}
	}
	s.Records = kept
	return nil
}

func (s *applySnapshot) findBackups(data, before []byte) error {
	var current, old configfiles.Result
	if err := json.Unmarshal(data, &current); err != nil {
		return err
	}
	if before != nil {
		if err := json.Unmarshal(before, &old); err != nil {
			return err
		}
	}
	if current.Pending != nil {
		current.Files = append(current.Files, *current.Pending)
	}
	for _, file := range current.Files {
		f := s.Files[file.Destination]
		if f != nil {
			f.copies = append(f.copies, file.SHA256)
		}
		if f != nil && file.Backup != "" && !slices.ContainsFunc(old.Files, func(prev configfiles.File) bool { return prev.Backup == file.Backup }) {
			f.backups = append(f.backups, file.Backup)
		}
	}
	return nil
}

// digest identifies the current DevEx block. A missing file and a file without
// a block are the same, because undo leaves the user's own lines in place.
func (a appliedShell) digest(allowed []string) (string, error) {
	if a.Change.Kind != setupundo.KindShellRC || !slices.Contains(allowed, a.Change.Path) {
		return "", errors.New("invalid startup file in config apply snapshot")
	}
	target, err := filepath.EvalSymlinks(a.Change.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if target != a.Change.Target {
		return "", changedSince(a.Change.Path)
	}
	_, entries, err := managed.Read(a.Change.Path)
	return blockDigest(entries), err
}

func blockDigest(entries []string) string {
	if len(entries) == 0 {
		return ""
	}
	return digestJSON(entries)
}

func (a appliedShell) check(allowed []string, retry bool) error {
	block, err := a.digest(allowed)
	if err != nil {
		return err
	}
	if block == a.After || retry && block == blockDigest(a.Change.Entries) {
		return nil
	}
	return changedSince(a.Change.Path)
}

// startupFiles returns the files that the snapshot's blocks may be in. It asks
// PowerShell only when one of them is in a profile.
func (s *applySnapshot) startupFiles(ctx context.Context, home string) ([]string, error) {
	paths, err := setupundo.ShellRCPaths(ctx, home, slices.ContainsFunc(s.Shell, func(a appliedShell) bool {
		return strings.EqualFold(filepath.Ext(a.Change.Path), ".ps1")
	}))
	if err != nil {
		return nil, fmt.Errorf("find PowerShell profiles: %w", err)
	}
	return paths, nil
}

func (s *applySnapshot) checkShell(ctx context.Context, home string, retry bool) error {
	allowed, err := s.startupFiles(ctx, home)
	if err != nil {
		return err
	}
	for _, shell := range s.Shell {
		if err := shell.check(allowed, retry); err != nil {
			return err
		}
	}
	return nil
}

func (a appliedShell) restore(ctx context.Context, allowed []string) error {
	if err := a.check(allowed, true); err != nil {
		return err
	}
	_, err := restoreSetupChanges(ctx, []setupundo.Change{a.Change})
	return err
}

func changedSince(path string) error {
	return fmt.Errorf("%s changed since config apply; nothing was undone", path)
}

func (v appliedValue) accepts(current []byte, retry bool) bool {
	hash := checksum(current)
	return hash == v.After || (retry && hash == checksum(v.Before))
}

func (s *applySnapshot) checkFiles(d configfiles.Destinations) error {
	for path, f := range s.Files {
		data, err := d.Read(path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if !f.accepts(data, s.Restoring) {
			return changedSince(path)
		}
		if f.Backup != "" && checksum(data) != checksum(f.Before) {
			backup, err := d.Read(f.Backup)
			if err != nil || backup == nil || checksum(backup) != checksum(f.Before) {
				return changedSince(f.Backup)
			}
		}
	}
	return nil
}

func (s *applySnapshot) check(home string, repo types.Repository) error {
	for name, v := range s.Definitions {
		app, err := repo.GetApp(name)
		receipt, receiptErr := applyReceipt(repo, name)
		if err != nil || app == nil || receiptErr != nil || receipt != s.Receipts[name] {
			return changedSince(name + " installation")
		}
		data, err := repo.Get(definitionKey(name))
		if err != nil || !v.accepts([]byte(data), s.Restoring) {
			return changedSince(name + " saved definition")
		}
		lifecycle, err := repo.Get("installed-app-lifecycle:" + strings.ToLower(strings.TrimSpace(name)))
		if err != nil || lifecycle != "complete" {
			return changedSince(name + " install state")
		}
	}
	for _, r := range s.Records {
		data, err := r.read(home)
		if err != nil || !r.accepts(data, s.Restoring) {
			return changedSince(r.Name + " " + r.Kind + " record")
		}
	}
	if err := s.checkShell(context.Background(), home, s.Restoring); err != nil {
		return err
	}
	if s.Restoring {
		return nil
	}
	return s.checkUnits()
}

func (s *applySnapshot) checkUnits() error {
	for name, u := range s.Units {
		current, err := u.deactivate(context.Background(), name, true)
		if err != nil {
			return err
		}
		if digestJSON(current) != u.After {
			if err := systemduser.Available(context.Background()); err != nil {
				return fmt.Errorf("can't compare the systemd user units of %s, so nothing was undone: %w", name, err)
			}
			return changedSince(name + " systemd user units")
		}
	}
	return nil
}

// withSnapshot calls run with the snapshot of op once nothing it would put back
// has changed since.
func (um *UndoManager) withSnapshot(op *UndoOperation, run func(home string, repo types.Repository, s *applySnapshot, d configfiles.Destinations) error) error {
	active := activeRepository.Load()
	if active == nil || active.base != um.baseDir {
		return errors.New("config apply undo requires the installation datastore")
	}
	home, err := utils.GetHomeDir()
	if err != nil {
		return err
	}
	id, _ := op.Metadata[snapshotKey].(string)
	var s applySnapshot
	found, err := records.Load(home, records.Dir(home, configApply), id, &s)
	if err != nil {
		return err
	}
	if !found || id == "" || len(s.Definitions) == 0 {
		return errors.New("missing config apply snapshot")
	}
	if err := s.check(home, active.repo); err != nil {
		return err
	}
	return configfiles.WithDestinations(dotfiles.ProtectedDirs(home), func(d configfiles.Destinations) error {
		if err := s.checkFiles(d); err != nil {
			return err
		}
		return run(home, active.repo, &s, d)
	})
}

func (um *UndoManager) restoreConfigApply(op *UndoOperation) error {
	return um.withSnapshot(op, func(home string, repo types.Repository, s *applySnapshot, d configfiles.Destinations) error {
		s.Restoring = true
		id, _ := op.Metadata[snapshotKey].(string)
		if err := records.Save(home, records.Dir(home, configApply), id, s); err != nil {
			return err
		}
		return s.restore(home, repo, d)
	})
}

// previewConfigApply lists what restoreConfigApply would put back, and fails
// where that would refuse.
func (um *UndoManager) previewConfigApply(op *UndoOperation) ([]string, error) {
	var changes []string
	err := um.withSnapshot(op, func(_ string, _ types.Repository, s *applySnapshot, _ configfiles.Destinations) error {
		for path, f := range s.Files {
			verb := "Put back "
			if f.Before == nil {
				verb = "Remove "
			}
			changes = append(changes, verb+path)
		}
		for _, shell := range s.Shell {
			changes = append(changes, "Put back the DevEx block in "+shell.Change.Path)
		}
		for name, u := range s.Units {
			if digestJSON(u.Before) != u.After {
				changes = append(changes, "Put back the state of the systemd user units of "+name)
			}
		}
		for name := range s.Definitions {
			changes = append(changes, "Put back the saved configuration of "+name)
		}
		slices.Sort(changes)
		return nil
	})
	return changes, err
}

func (s *applySnapshot) restore(home string, repo types.Repository, d configfiles.Destinations) error {
	ctx := context.Background()
	startup, err := s.startupFiles(ctx, home)
	if err != nil {
		return err
	}
	// The datastore comes first: when it can't be written, no file has changed.
	for name, v := range s.Definitions {
		if checksum(v.Before) != v.After {
			if err := repo.Set(definitionKey(name), string(v.Before)); err != nil {
				return err
			}
		}
	}
	for name, u := range s.Units {
		if _, err := u.deactivate(ctx, name, false); err != nil {
			return err
		}
	}
	for path, f := range s.Files {
		if err := f.restore(path, d); err != nil {
			return err
		}
	}
	for _, shell := range s.Shell {
		if err := shell.restore(ctx, startup); err != nil {
			return err
		}
	}
	for _, r := range s.Records {
		if err := r.restore(home); err != nil {
			return err
		}
	}
	for name, u := range s.Units {
		if err := systemduser.Restore(ctx, name, u.Before); err != nil {
			return err
		}
	}
	return nil
}

func (r appliedRecord) restore(home string) error {
	dir := records.Dir(home, r.Kind)
	if checksum(r.Before) == r.After {
		return nil
	}
	if r.Before == nil {
		return records.Remove(home, dir, r.Name)
	}
	return records.Save(home, dir, r.Name, json.RawMessage(r.Before))
}

func (f appliedFile) restore(path string, d configfiles.Destinations) error {
	current, err := d.Read(path)
	if err != nil {
		return err
	}
	switch checksum(current) {
	case checksum(f.Before):
		// An undo that was interrupted may not have got to the permissions.
		if f.Before != nil {
			err = d.SetMode(path, f.Mode)
		}
	case f.After:
		err = d.Restore(path, f.Backup, f.Before, f.Mode, current)
	default:
		err = changedSince(path)
	}
	if err != nil {
		return err
	}
	for backup, hash := range f.Copies {
		data, err := d.Read(backup)
		if err != nil {
			return err
		}
		if data == nil || checksum(data) != hash {
			continue
		}
		if err := d.Restore(backup, "", nil, 0, data); err != nil {
			return err
		}
	}
	return nil
}
