// Package systemduser installs, enables and starts systemd user units for the
// systemd_user action, and takes back what it did when the application goes.
//
// Everything runs as the user the units belong to. Under sudo that is the user
// who called sudo, so the CLI runs itself again as that user.
package systemduser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	recordKind  = "systemd-units"
	maxUnitSize = 1 << 20
)

// ErrUnavailable means that there is no user systemd to run a unit, as in a
// container, in WSL without systemd, on macOS and on Windows.
var ErrUnavailable = errors.New("no user systemd is running here")

// The operations of a Step.
const (
	OpInstall = "install"
	OpUpdate  = "update"
	OpReload  = "reload"
	OpEnable  = "enable"
	OpStart   = "start"
	OpRestart = "restart"
	OpStop    = "stop"
	OpDisable = "disable"
	OpRemove  = "remove"
	OpKeep    = "keep"
)

// Step is one thing that was done, or that a dry run would do.
type Step struct {
	Operation string `json:"operation"`
	Unit      string `json:"unit"`
	Source    string `json:"source,omitempty"`
	Path      string `json:"path,omitempty"`
}

func (s Step) String() string {
	switch s.Operation {
	case OpInstall, OpUpdate:
		return fmt.Sprintf("%s %s from %s", s.Operation, s.Path, s.Source)
	case OpReload:
		return "reload the unit files of the user's systemd"
	case OpRemove:
		return "remove " + s.Path
	case OpKeep:
		return fmt.Sprintf("keep %s: changed since DevEx installed it", s.Path)
	}
	return s.Operation + " " + s.Unit
}

// Line returns the step as an output line, in its dry-run form if dry is set.
func (s Step) Line(dry bool) string {
	text := s.String()
	if dry {
		return "  Would " + text
	}
	return "  " + strings.ToUpper(text[:1]) + text[1:]
}

// entry is what the installs of one application did with one unit.
type entry struct {
	Unit string `json:"unit"`
	// Path and SHA256 are the unit file that DevEx put there, if it did.
	Path   string `json:"path,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// EnableDone and StartDone are set once the unit was enabled and started. A
	// later run doesn't do it again, so that it respects a unit that the user
	// has stopped or disabled since.
	EnableDone bool `json:"enable_done,omitempty"`
	StartDone  bool `json:"start_done,omitempty"`
	// Enabled and Started are set if DevEx did it, and not if the unit was
	// enabled or running already.
	Enabled bool `json:"enabled,omitempty"`
	Started bool `json:"started,omitempty"`
	// Pending is set while systemd may still use the unit file's old content.
	Pending bool `json:"pending,omitempty"`
	// Left is set when the application is gone and only its unit file stayed.
	Left bool `json:"left,omitempty"`
}

type record struct {
	App   string  `json:"app"`
	Units []entry `json:"units"`
}

func (r *record) index(unit string) int {
	return slices.IndexFunc(r.Units, func(e entry) bool { return e.Unit == unit })
}

func (r *record) entry(unit string) entry {
	if i := r.index(unit); i >= 0 {
		return r.Units[i]
	}
	return entry{Unit: unit}
}

func (r *record) set(e entry) {
	if i := r.index(e.Unit); i >= 0 {
		r.Units[i] = e
		return
	}
	r.Units = append(r.Units, e)
}

func (r *record) drop(unit string) {
	r.Units = slices.DeleteFunc(r.Units, func(e entry) bool { return e.Unit == unit })
}

// Wanted is a declared unit with its source resolved.
type Wanted struct {
	Unit   string `json:"unit"`
	Source string `json:"source,omitempty"`
	Enable bool   `json:"enable"`
	Now    bool   `json:"now"`
	// Digest is what a confirmed plan approved for Source, if there is one.
	Digest string `json:"digest,omitempty"`
}

// session works on one application's units as the current user.
type session struct {
	app, home string
	dir       string // where the records are
	rec       record
	dry       bool
	// deactivated makes a dry run treat all units as stopped and disabled.
	deactivated    bool
	preserveRecord bool
	steps          []Step
	available      error
	checked        bool
}

func open(dir, app string, dry bool) (*session, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	s := &session{app: app, home: home, dir: dir, dry: dry}
	if _, err = records.Load(home, dir, app, &s.rec); err != nil {
		return nil, fmt.Errorf("read the recorded systemd units of %s: %w", app, err)
	}
	return s, nil
}

func (s *session) save() error {
	if s.dry || s.preserveRecord {
		return nil
	}
	var err error
	if len(s.rec.Units) == 0 {
		err = records.Remove(s.home, s.dir, s.app)
	} else {
		s.rec.App = s.app
		err = records.Save(s.home, s.dir, s.app, s.rec)
	}
	if err != nil {
		return fmt.Errorf("record the systemd units of %s: %w", s.app, err)
	}
	return nil
}

// do notes step, and runs it unless this is a dry run.
func (s *session) do(step Step, run func() error) error {
	s.steps = append(s.steps, step)
	if s.dry {
		return nil
	}
	return run()
}

func (s *session) systemctl(ctx context.Context, step Step) error {
	return s.do(step, func() error { return systemctlDo(ctx, nil, step.Operation, step.Unit) })
}

func unitDir(home string) string { return filepath.Join(home, ".config", "systemd", "user") }

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

var installSection = regexp.MustCompile(`(?m)^\s*\[Install\]\s*$`)

func noInstallSection(unit string) error {
	return fmt.Errorf("%s has no [Install] section, so it can't be enabled; add one, or set enable: false", unit)
}

// readSource reads a unit file that the configuration names.
func readSource(want Wanted) ([]byte, error) {
	info, err := os.Stat(want.Source)
	if err != nil {
		return nil, fmt.Errorf("read the source of %s: %w", want.Unit, err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxUnitSize {
		return nil, fmt.Errorf("the source of %s, %s, must be a regular file of at most 1 MiB", want.Unit, want.Source)
	}
	data, err := os.ReadFile(want.Source)
	if err != nil {
		return nil, fmt.Errorf("read the source of %s: %w", want.Unit, err)
	}
	if want.Digest != "" && want.Digest != execinputs.Digest(data) {
		return nil, fmt.Errorf("source %s %w; review the plan again", want.Source, execinputs.ErrChanged)
	}
	if want.Enable && !installSection.Match(data) {
		return nil, noInstallSection(want.Unit)
	}
	return data, nil
}

// ownFile returns whether the unit file that e names is still as DevEx wrote
// it, and whether it is there at all.
func ownFile(e entry) (own, exists bool, err error) {
	info, err := os.Lstat(e.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !info.Mode().IsRegular() {
		return false, true, nil
	}
	data, err := os.ReadFile(e.Path)
	return err == nil && digest(data) == e.SHA256, true, err
}

// filePlan says what to do with the file of a unit.
type filePlan struct {
	operation string // OpInstall, OpUpdate, OpKeep or nothing
	path      string
	data      []byte
	sum       string
}

// planFile compares the unit file with its source. It may correct e, but
// changes no file.
func (s *session) planFile(want Wanted, e *entry) (filePlan, error) {
	if want.Source == "" {
		return filePlan{}, nil
	}
	data, err := readSource(want)
	if err != nil {
		return filePlan{}, err
	}
	dir := unitDir(s.home)
	plan := filePlan{path: filepath.Join(dir, want.Unit), data: data, sum: digest(data)}
	current, err := fs.ReadFile(os.DirFS(dir), want.Unit)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return plan, err
	}
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(plan.path); err == nil {
			return plan, fmt.Errorf("%s is a symbolic link to a missing file; remove it, then run the command again", plan.path)
		}
		*e = entry{Unit: want.Unit}
		plan.operation = OpInstall
		return plan, nil
	}
	same := bytes.Equal(current, data)
	switch {
	case e.Path == "" && !same:
		return plan, fmt.Errorf("%s exists and DevEx didn't install it, so it is kept; move it away, or leave out source to use it as it is", plan.path)
	case e.Path == "":
	case same:
		e.SHA256 = plan.sum
	case e.SHA256 == plan.sum:
		// The user edited the file, and the source is the one DevEx installed.
	default:
		own, _, err := ownFile(*e)
		if err != nil {
			return plan, err
		}
		plan.operation = OpUpdate
		if !own {
			plan.operation = OpKeep
		}
	}
	return plan, nil
}

// apply brings one unit to the declared state.
func (s *session) apply(ctx context.Context, want Wanted) error {
	e := s.rec.entry(want.Unit)
	e.Left = false
	if s.deactivated {
		e = e.reset()
	}
	released := want.Source == "" && e.Path != ""
	if released {
		// The unit now comes from somewhere else, such as a package.
		if err := s.release(ctx, e, false); err != nil {
			return err
		}
		e = entry{Unit: want.Unit}
	}
	file, err := s.planFile(want, &e)
	if err != nil {
		return err
	}
	if file.operation == OpKeep {
		s.steps = append(s.steps, Step{Operation: OpKeep, Unit: want.Unit, Path: file.path})
	}
	writes := file.operation == OpInstall || file.operation == OpUpdate
	if !writes && !e.Pending && e.EnableDone == want.Enable && e.StartDone == want.Now {
		if s.rec.index(e.Unit) >= 0 && s.rec.entry(e.Unit) == e {
			return nil
		}
		return s.keep(e)
	}
	if err := s.manager(ctx); err != nil {
		return err
	}
	if writes {
		if err := s.writeUnit(want, file, &e); err != nil {
			return err
		}
	}
	if e.Pending {
		if err := s.reload(ctx); err != nil {
			return err
		}
	}
	state, err := s.query(ctx, want.Unit)
	if err != nil {
		return err
	}
	if released && s.dry {
		state = unitState{LoadState: "not-found"} // as it will be after the release
	}
	if file.operation == OpInstall {
		// A link that an earlier install left doesn't count: a dry run can't see it.
		state.UnitFileState = "disabled"
	}
	if s.deactivated {
		state.ActiveState, state.UnitFileState = "inactive", "disabled"
	}
	if err := s.checkLoaded(want, state); err != nil {
		return err
	}
	if err := s.refresh(ctx, want, state, &e); err != nil {
		return err
	}
	if err := s.setEnabled(ctx, want, state, &e); err != nil {
		return err
	}
	return s.setRunning(ctx, want, state, &e)
}

// refresh restarts a unit that runs with an earlier version of its file.
func (s *session) refresh(ctx context.Context, want Wanted, state unitState, e *entry) error {
	if !e.Pending {
		return nil
	}
	if state.active() || (e.StartDone && state.ActiveState == "failed") {
		if err := s.start(ctx, OpRestart, want.Unit); err != nil {
			return err
		}
	}
	e.Pending = false
	return s.keep(*e)
}

func (s *session) keep(e entry) error {
	s.rec.set(e)
	return s.save()
}

func (s *session) writeUnit(want Wanted, file filePlan, e *entry) error {
	e.Pending = true
	if file.operation == OpInstall {
		// The record comes first, so that an interrupted install leaves no file
		// that DevEx doesn't know.
		e.Path, e.SHA256 = file.path, file.sum
	}
	if err := s.keep(*e); err != nil {
		return err
	}
	step := Step{Operation: file.operation, Unit: want.Unit, Source: want.Source, Path: file.path}
	if err := s.do(step, func() error { return replaceFile(file.path, file.data) }); err != nil {
		return err
	}
	e.SHA256 = file.sum
	return s.keep(*e)
}

func (s *session) reload(ctx context.Context) error {
	return s.do(Step{Operation: OpReload}, func() error { return systemctlDo(ctx, nil, "daemon-reload", "") })
}

func (s *session) checkLoaded(want Wanted, state unitState) error {
	switch {
	case s.dry && state.LoadState == "not-found":
		return nil // the package or this action brings it
	case state.LoadState == "not-found":
		return fmt.Errorf("there is no user unit %s; give its file as source, or install the package that brings it", want.Unit)
	case state.LoadState == "masked":
		return fmt.Errorf("%s is masked; run systemctl --user unmask %s to allow it", want.Unit, want.Unit)
	case state.LoadState == "error" || state.LoadState == "bad-setting":
		return fmt.Errorf("systemd can't load %s; run systemctl --user status %s to see why", want.Unit, want.Unit)
	}
	return nil
}

func (s *session) setEnabled(ctx context.Context, want Wanted, state unitState, e *entry) error {
	switch {
	case want.Enable == e.EnableDone:
		return nil
	case !want.Enable:
		if e.Enabled && state.enabled() {
			if err := s.systemctl(ctx, Step{Operation: OpDisable, Unit: want.Unit}); err != nil {
				return err
			}
		}
		e.Enabled = false
	case state.UnitFileState == "static":
		return noInstallSection(want.Unit)
	case !state.enabled():
		// Recorded first, so that an interrupted run leaves no unit enabled that
		// DevEx doesn't know.
		e.Enabled = true
		if err := s.keep(*e); err != nil {
			return err
		}
		if err := s.systemctl(ctx, Step{Operation: OpEnable, Unit: want.Unit}); err != nil {
			if ctx.Err() == nil {
				e.Enabled = false
				err = errors.Join(err, s.keep(*e))
			}
			return err
		}
	}
	e.EnableDone = want.Enable
	return s.keep(*e)
}

func (s *session) setRunning(ctx context.Context, want Wanted, state unitState, e *entry) error {
	switch {
	case want.Now == e.StartDone:
		return nil
	case !want.Now:
		if e.Started && state.active() {
			if err := s.systemctl(ctx, Step{Operation: OpStop, Unit: want.Unit}); err != nil {
				return err
			}
		}
		e.Started = false
	case !state.active():
		// Recorded first: a unit that fails to start can still be running.
		e.Started = true
		if err := s.keep(*e); err != nil {
			return err
		}
		if err := s.start(ctx, OpStart, want.Unit); err != nil {
			return err
		}
	}
	e.StartDone = want.Now
	return s.keep(*e)
}

// startGrace is how long a unit gets to fail after systemd has started it. For
// a simple service, systemctl start succeeds even if the program is missing.
var startGrace = 300 * time.Millisecond

// start starts or restarts a unit and checks that it stays up.
func (s *session) start(ctx context.Context, operation, unit string) error {
	return s.do(Step{Operation: operation, Unit: unit}, func() error {
		if err := systemctlDo(ctx, nil, operation, unit); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(startGrace):
		}
		state, err := queryUnit(ctx, unit)
		if err == nil && state.failing() {
			err = fmt.Errorf("%s was started and failed; run systemctl --user status %s to see why", unit, unit)
		}
		return err
	})
}

// release takes back everything DevEx did with a unit.
func (s *session) release(ctx context.Context, e entry, keepFile bool) error {
	if _, err := s.deactivate(ctx, e); err != nil {
		return err
	}
	return s.removeFile(ctx, e, keepFile)
}

// Stopped is a unit that Deactivate stopped or disabled.
type Stopped struct {
	Unit     string `json:"unit"`
	Disabled bool   `json:"disabled"`
	Stopped  bool   `json:"stopped"`
	Before   entry  `json:"before"`
}

// deactivate stops and disables a unit that DevEx started, enabled or
// installed. One that only the user started or enabled stays as it is.
func (s *session) deactivate(ctx context.Context, e entry) (Stopped, error) {
	done := Stopped{Unit: e.Unit, Before: e}
	own := false
	var err error
	if e.Path != "" {
		if own, _, err = ownFile(e); err != nil {
			return done, err
		}
	}
	if s.deactivated || (!own && !e.Started && !e.Enabled) {
		return done, nil
	}
	if s.manager(ctx) != nil {
		done.Disabled, err = s.disableOffline(ctx, e, own)
		return done, err
	}
	state, err := s.query(ctx, e.Unit)
	if err != nil {
		return done, err
	}
	if (own || e.Started) && state.active() {
		if err := s.systemctl(ctx, Step{Operation: OpStop, Unit: e.Unit}); err != nil {
			return done, err
		}
		done.Stopped = true
	}
	if (own || e.Enabled) && state.enabled() {
		if err := s.systemctl(ctx, Step{Operation: OpDisable, Unit: e.Unit}); err != nil {
			return done, err
		}
		done.Disabled = true
	}
	return done, s.keep(e.reset())
}

// reset forgets what was done with the unit, but not whose file it is.
func (e entry) reset() entry {
	return entry{Unit: e.Unit, Path: e.Path, SHA256: e.SHA256}
}

// reactivate undoes deactivate, for when the application wasn't removed or is
// back from a backup.
func (s *session) reactivate(ctx context.Context, stopped []Stopped) error {
	if err := s.manager(ctx); err != nil {
		return s.enableOffline(ctx, stopped, err)
	}
	if err := s.reload(ctx); err != nil {
		return err
	}
	var failures []error
	for _, unit := range stopped {
		var err error
		if unit.Disabled {
			err = s.systemctl(ctx, Step{Operation: OpEnable, Unit: unit.Unit})
		}
		if err == nil && unit.Stopped {
			err = s.systemctl(ctx, Step{Operation: OpStart, Unit: unit.Unit})
		}
		if err == nil {
			err = s.keep(unit.Before)
		}
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// disableOffline disables a unit while no user systemd runs, so that the next
// one doesn't start it, and reports whether it was enabled. There is nothing to
// stop then.
func (s *session) disableOffline(ctx context.Context, e entry, own bool) (bool, error) {
	if runtime.GOOS != "linux" || (!own && !e.Enabled) {
		return false, nil
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false, nil //nolint:nilerr // without systemctl nothing starts the unit either
	}
	// is-enabled fails for a unit that isn't enabled, or that is gone.
	output, err := systemctl(ctx, offline, "is-enabled", "--", e.Unit).Output()
	if state := (unitState{UnitFileState: strings.TrimSpace(string(output))}); err != nil || !state.enabled() {
		return false, s.keep(e.reset())
	}
	err = s.do(Step{Operation: OpDisable, Unit: e.Unit}, func() error {
		return systemctlDo(ctx, offline, OpDisable, e.Unit)
	})
	if err != nil {
		return false, err
	}
	return true, s.keep(e.reset())
}

// enableOffline enables what disableOffline disabled. It returns unavailable
// after all units if one of them still has to start, or to be enabled, because
// that one needs a user systemd.
func (s *session) enableOffline(ctx context.Context, stopped []Stopped, unavailable error) error {
	_, missing := exec.LookPath("systemctl")
	possible := missing == nil && runtime.GOOS == "linux"
	blocked := false
	var failures []error
	for _, unit := range stopped {
		if unit.Disabled && !possible {
			blocked = true
			continue
		}
		var err error
		if unit.Disabled {
			err = systemctlDo(ctx, offline, OpEnable, unit.Unit)
		}
		if err == nil {
			err = s.keep(unit.Before)
		}
		blocked = blocked || unit.Stopped
		failures = append(failures, err)
	}
	if blocked {
		failures = append(failures, unavailable)
	}
	return errors.Join(failures...)
}

// offline lets systemctl change the links of units without a user systemd.
var offline = []string{"SYSTEMD_OFFLINE=1"}

// removeFile deletes the unit file that DevEx installed, and the unit's record.
func (s *session) removeFile(ctx context.Context, e entry, keepFile bool) error {
	if e.Path != "" && !keepFile {
		own, exists, err := ownFile(e)
		if err != nil {
			return err
		}
		switch {
		case own:
			if err := s.do(Step{Operation: OpRemove, Unit: e.Unit, Path: e.Path}, func() error { return os.Remove(e.Path) }); err != nil {
				return err
			}
			if s.manager(ctx) == nil {
				if err := s.reload(ctx); err != nil {
					return err
				}
				if !s.dry {
					// A unit that failed stays listed without its file.
					_ = systemctlDo(ctx, nil, "reset-failed", e.Unit)
				}
			}
		case exists:
			s.steps = append(s.steps, Step{Operation: OpKeep, Unit: e.Unit, Path: e.Path})
		}
	}
	if keepFile && e.Path != "" {
		// The record still says whose file it is.
		e = e.reset()
		e.Left = true
		return s.keep(e)
	}
	s.rec.drop(e.Unit)
	return s.save()
}

// manager reports why there is no user systemd to talk to, if there isn't.
func (s *session) manager(ctx context.Context) error {
	if !s.checked {
		s.checked, s.available = true, Available(ctx)
	}
	return s.available
}

// Available returns an ErrUnavailable when the current user has no systemd.
func Available(ctx context.Context) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%w: systemd_user works on Linux only", ErrUnavailable)
	}
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fmt.Errorf("%w: systemctl isn't installed", ErrUnavailable)
	}
	output, err := systemctl(ctx, nil, "show", "--property=Version").CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("%w, as in a container, in WSL without systemd or without a login session (%s)", ErrUnavailable, oneLine(output, err))
	}
	return nil
}

// unitState is what systemd reports for a unit.
type unitState struct {
	LoadState, ActiveState, SubState, UnitFileState, Type, Result string
}

// failing reports a unit that failed, or that systemd is about to start again
// because it did.
func (u unitState) failing() bool {
	return u.ActiveState == "failed" || (u.SubState == "auto-restart" && u.Result != "success")
}

func (u unitState) active() bool {
	return slices.Contains([]string{"active", "activating", "reloading", "refreshing"}, u.ActiveState)
}

// enabled is true for an alias too: systemd has its link only while the unit is
// enabled.
func (u unitState) enabled() bool {
	return strings.HasPrefix(u.UnitFileState, "enabled") || u.UnitFileState == "alias"
}

// query returns the state of a unit. A unit that systemd doesn't know yet can
// come from a package installed a moment ago, so a real run reloads once.
func (s *session) query(ctx context.Context, unit string) (unitState, error) {
	state, err := queryUnit(ctx, unit)
	if err == nil && state.LoadState == "not-found" && !s.dry {
		if err := systemctlDo(ctx, nil, "daemon-reload", ""); err != nil {
			return state, err
		}
		state, err = queryUnit(ctx, unit)
	}
	return state, err
}

func queryUnit(ctx context.Context, unit string) (unitState, error) {
	var state unitState
	output, err := systemctl(ctx, nil, "show", "--property=LoadState,ActiveState,SubState,UnitFileState,Type,Result", "--", unit).CombinedOutput()
	if err != nil {
		return state, fmt.Errorf("check %s: %s", unit, oneLine(output, err))
	}
	for line := range strings.Lines(string(output)) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch key {
		case "LoadState":
			state.LoadState = value
		case "ActiveState":
			state.ActiveState = value
		case "SubState":
			state.SubState = value
		case "Result":
			state.Result = value
		case "UnitFileState":
			state.UnitFileState = value
		case "Type":
			state.Type = value
		}
	}
	return state, nil
}

func systemctlDo(ctx context.Context, env []string, verb, unit string) error {
	args := []string{verb}
	if unit != "" {
		args = append(args, "--", unit)
	}
	output, err := systemctl(ctx, env, args...).CombinedOutput()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("systemctl --user %s: %s", strings.TrimSpace(verb+" "+unit), oneLine(output, err))
	}
	return nil
}

func systemctl(ctx context.Context, env []string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user", "--no-pager", "--no-ask-password"}, args...)...) //nolint:gosec // unit names are validated, and follow --
	cmd.Env = append(os.Environ(), "LC_ALL=C", "SYSTEMD_COLORS=0")
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		// A shell from su or cron lacks it, though the user's systemd runs.
		dir := filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			cmd.Env = append(cmd.Env, "XDG_RUNTIME_DIR="+dir)
		}
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.WaitDelay = time.Second
	return cmd
}

func oneLine(output []byte, err error) string {
	if text := strings.Join(strings.Fields(string(output)), " "); text != "" {
		return text
	}
	return err.Error()
}

// replaceFile writes data to path through a temporary file, so that systemd
// never reads half a unit.
func replaceFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil { // the mode that the XDG specification names
		return err
	}
	tmp, err := os.CreateTemp(dir, ".devex-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, writeErr := tmp.Write(data)
	if err := errors.Join(writeErr, tmp.Chmod(0o644), tmp.Close()); err != nil { //nolint:gosec // unit files aren't secret
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Units returns the names of the units that hooks declare.
func Units(hooks []types.InstallCommand) []string {
	var units []string
	for _, hook := range hooks {
		if hook.SystemdUser != nil {
			units = append(units, hook.SystemdUser.Unit)
		}
	}
	return units
}
