package systemduser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
)

const helperArg = "__devex-systemd-user"

const (
	actApply      = "apply"
	actRetire     = "retire"
	actDeactivate = "deactivate"
	actReactivate = "reactivate"
	actStates     = "states"
)

type request struct {
	Action string `json:"action"`
	App    string `json:"app"`
	// Dir is the folder with the records of all applications.
	Dir string `json:"dir"`
	Options
	Want    Wanted        `json:"want,omitzero"`
	Retire  RetireOptions `json:"retire,omitzero"`
	Stopped []Stopped     `json:"stopped,omitempty"`
}

type response struct {
	Steps       []Step    `json:"steps,omitempty"`
	Stopped     []Stopped `json:"stopped,omitempty"`
	States      []State   `json:"states,omitempty"`
	Error       string    `json:"error,omitempty"`
	Unavailable bool      `json:"unavailable,omitempty"`
}

func (r response) err() error {
	switch {
	case r.Unavailable:
		return unavailableError(r.Error)
	case r.Error != "":
		return errors.New(r.Error)
	}
	return nil
}

// unavailableError is an ErrUnavailable with the text from the helper process.
type unavailableError string

func (e unavailableError) Error() string { return string(e) }
func (unavailableError) Unwrap() error   { return ErrUnavailable }

// Options are for a dry run.
type Options struct {
	// Dry only returns the steps and changes nothing.
	Dry bool `json:"dry,omitempty"`
	// PreserveRecord leaves record restoration to a configuration snapshot.
	PreserveRecord bool `json:"preserve_record,omitempty"`
	// Deactivated is for steps after a Deactivate that was a dry run too.
	Deactivated bool `json:"deactivated,omitempty"`
}

// RetireOptions says which units stay when an application leaves some.
type RetireOptions struct {
	// Keep holds the units that the application still declares.
	Keep []string `json:"keep,omitempty"`
	// Skip holds applications that are being removed too, so that they don't
	// get the units this one leaves.
	Skip []string `json:"skip,omitempty"`
	// KeepFiles leaves the unit files in place, stopped and disabled.
	KeepFiles bool `json:"keep_files,omitempty"`
}

// State is how a unit of an application is doing.
type State struct {
	Unit string `json:"unit"`
	// Active is systemd's word for it, such as active, inactive or failed.
	Active string `json:"active"`
	// Problem is what differs from the configuration, or empty.
	Problem string `json:"problem,omitempty"`
}

// Apply installs, enables and starts a unit for app as far as that is still to
// do, and returns what it did. A dry run returns what it would do.
func Apply(ctx context.Context, app string, want Wanted, options Options) ([]Step, error) {
	result, err := run(ctx, request{Action: actApply, App: app, Want: want, Options: options})
	return result.Steps, err
}

// Retire stops, disables and removes what app's installs did, except for the
// units in retire.Keep. A unit that another application uses too stays and
// belongs to that one from then on.
func Retire(ctx context.Context, app string, retire RetireOptions, options Options) ([]Step, error) {
	return ifRecorded(app, func() ([]Step, error) {
		result, err := run(ctx, request{Action: actRetire, App: app, Retire: retire, Options: options})
		return result.Steps, err
	})
}

// Deactivate is the part of Retire that must happen while the application is
// still installed: systemd can't disable a unit whose file is gone.
//
// A dry run returns what a backup needs for Reactivate.
func Deactivate(ctx context.Context, app string, retire RetireOptions, options Options) ([]Step, []Stopped, error) {
	var stopped []Stopped
	steps, err := ifRecorded(app, func() ([]Step, error) {
		result, err := run(ctx, request{Action: actDeactivate, App: app, Retire: retire, Options: options})
		stopped = result.Stopped
		return result.Steps, err
	})
	return steps, stopped, err
}

// reactivateTimeout is how long one unit gets to start again. systemd itself
// gives up on most units after 90 seconds.
var reactivateTimeout = 2 * time.Minute

// Reactivate undoes Deactivate when the application wasn't removed after all, or
// when a rollback brought it back. It does so also when ctx was cancelled.
func Reactivate(ctx context.Context, app string, stopped []Stopped) error {
	if !slices.ContainsFunc(stopped, func(unit Stopped) bool { return unit.Stopped || unit.Disabled || unit.Before.Path != "" }) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(len(stopped))*reactivateTimeout)
	defer cancel()
	_, err := run(ctx, request{Action: actReactivate, App: app, Stopped: stopped})
	return err
}

// Restore is Reactivate after a configuration snapshot put the unit files and
// records back. systemd rereads the files even if no unit has to run again.
func Restore(ctx context.Context, app string, stopped []Stopped) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Duration(len(stopped)+1)*reactivateTimeout)
	defer cancel()
	_, err := run(ctx, request{Action: actReactivate, App: app, Stopped: stopped, Options: Options{PreserveRecord: true}})
	return err
}

// States returns the units of app.
func States(ctx context.Context, app string) ([]State, error) {
	var states []State
	_, err := ifRecorded(app, func() ([]Step, error) {
		result, err := run(ctx, request{Action: actStates, App: app})
		states = result.States
		return nil, err
	})
	return states, err
}

// Recorded returns the units that app's installs took care of.
func Recorded(app string) ([]string, error) {
	rec, err := load(app)
	if err != nil {
		return nil, err
	}
	units := make([]string, len(rec.Units))
	for i, e := range rec.Units {
		units[i] = e.Unit
	}
	return units, nil
}

// Differs returns the unit files of app that the user edited, and those that are
// gone.
func Differs(app string) (edited, missing []string, err error) {
	rec, err := load(app)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range rec.Units {
		if e.Path == "" || e.Left {
			continue
		}
		own, exists, err := ownFile(e)
		switch {
		case err != nil:
			return edited, missing, err
		case !exists:
			missing = append(missing, e.Path)
		case !own:
			edited = append(edited, e.Path)
		}
	}
	return edited, missing, nil
}

// Files returns the unit files that app's installs put in place.
func Files(app string) ([]string, error) {
	rec, err := load(app)
	var files []string
	for _, e := range rec.Units {
		if e.Path != "" {
			files = append(files, e.Path)
		}
	}
	return files, err
}

func load(app string) (record, error) {
	var rec record
	home, err := userHome()
	if err != nil {
		return rec, err
	}
	if _, err := records.Load(home, records.Dir(home, recordKind), app, &rec); err != nil {
		return rec, fmt.Errorf("read the recorded systemd units of %s: %w", app, err)
	}
	return rec, nil
}

// Forget removes app's record, but no units.
func Forget(app string) error {
	home, err := userHome()
	if err != nil {
		return err
	}
	return records.Remove(home, records.Dir(home, recordKind), app)
}

// userHome returns the home of the user the units belong to.
func userHome() (string, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return "", err
	}
	if user != nil {
		return user.HomeDir, nil
	}
	return os.UserHomeDir()
}

func ifRecorded(app string, do func() ([]Step, error)) ([]Step, error) {
	units, err := Recorded(app)
	if err != nil || len(units) == 0 {
		return nil, err
	}
	return do()
}

// run carries out req as the user the units belong to.
func run(ctx context.Context, req request) (response, error) {
	if err := ctx.Err(); err != nil {
		return response{}, err
	}
	home, err := userHome()
	if err != nil {
		return response{}, err
	}
	req.Dir = records.Dir(home, recordKind)
	user, err := homeowner.InvokingUser()
	if err != nil {
		return response{}, err
	}
	if user == nil {
		return perform(ctx, req)
	}
	stdout, err := homeowner.RunSelf(ctx, helperArg, req)
	if err != nil {
		return response{}, fmt.Errorf("manage systemd units as %s: %w", user.Username, err)
	}
	var result response
	if err := json.Unmarshal(stdout, &result); err != nil {
		return result, fmt.Errorf("parse the result for the systemd units of %s: %w", req.App, err)
	}
	return result, result.err()
}

// RunHelper handles the private subprocess entry point for run, before the
// normal start of the CLI.
func RunHelper(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (bool, error) {
	if len(args) == 0 || args[0] != helperArg {
		return false, nil
	}
	var req request
	err := json.NewDecoder(stdin).Decode(&req)
	if err == nil {
		result, failure := perform(ctx, req)
		if failure != nil {
			result.Error, result.Unavailable = failure.Error(), errors.Is(failure, ErrUnavailable)
		}
		err = json.NewEncoder(stdout).Encode(result)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
	}
	return true, err
}

func perform(ctx context.Context, req request) (response, error) {
	s, err := open(req.Dir, req.App, req.Dry)
	if err != nil {
		return response{}, err
	}
	s.deactivated = req.Deactivated
	s.preserveRecord = req.PreserveRecord
	var result response
	switch req.Action {
	case actApply:
		err = s.apply(ctx, req.Want)
	case actRetire:
		err = s.each(req.Retire, func(e entry) error { return s.release(ctx, e, req.Retire.KeepFiles) }, s.handOver)
	case actDeactivate:
		err = s.each(req.Retire, func(e entry) error {
			stopped, err := s.deactivate(ctx, e)
			result.Stopped = append(result.Stopped, stopped)
			return err
		}, func(entry, *record) error { return nil }) // it is handed over once the application is gone
	case actReactivate:
		err = s.reactivate(ctx, req.Stopped)
	case actStates:
		result.States, err = s.states(ctx)
	default:
		err = fmt.Errorf("unknown systemd unit action %q", req.Action)
	}
	result.Steps = s.steps
	return result, err
}

// each calls leave for the units that options doesn't keep, or share for those
// that another application uses.
func (s *session) each(options RetireOptions, leave func(entry) error, share func(entry, *record) error) error {
	var failures []error
	for _, e := range slices.Clone(s.rec.Units) {
		if slices.Contains(options.Keep, e.Unit) {
			continue
		}
		other, err := s.otherUser(e.Unit, options.Skip)
		switch {
		case err != nil:
		case other != nil:
			err = share(e, other)
		default:
			err = leave(e)
		}
		failures = append(failures, err)
	}
	return errors.Join(failures...)
}

// otherUser returns the record of another application with the same unit.
func (s *session) otherUser(unit string, skip []string) (*record, error) {
	dir := os.DirFS(s.dir)
	files, err := fs.ReadDir(dir, ".")
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if filepath.Ext(file.Name()) != ".json" {
			continue
		}
		data, err := fs.ReadFile(dir, file.Name())
		if err != nil {
			return nil, err
		}
		var rec record
		if err := json.Unmarshal(data, &rec); err != nil {
			return nil, fmt.Errorf("read the recorded systemd units in %s: %w", file.Name(), err)
		}
		same := func(name string) bool { return strings.EqualFold(name, rec.App) }
		if !same(s.app) && !slices.ContainsFunc(skip, same) && rec.index(unit) >= 0 && !rec.entry(unit).Left {
			return &rec, nil
		}
	}
	return nil, nil
}

// handOver gives a unit, with what DevEx did to it, to another application.
func (s *session) handOver(e entry, other *record) error {
	theirs := other.entry(e.Unit)
	if theirs.Path == "" {
		theirs.Path, theirs.SHA256, theirs.Pending = e.Path, e.SHA256, e.Pending
	}
	theirs.Enabled = theirs.Enabled || e.Enabled
	theirs.Started = theirs.Started || e.Started
	other.set(theirs)
	if !s.dry {
		if err := records.Save(s.home, s.dir, other.App, other); err != nil {
			return fmt.Errorf("record the systemd units of %s: %w", other.App, err)
		}
	}
	s.rec.drop(e.Unit)
	return s.save()
}

func (s *session) states(ctx context.Context) ([]State, error) {
	var states []State
	for _, e := range s.rec.Units {
		if err := s.manager(ctx); err != nil {
			states = append(states, State{Unit: e.Unit, Active: "unknown", Problem: err.Error()})
			continue
		}
		unit, err := queryUnit(ctx, e.Unit)
		if err != nil {
			return states, err
		}
		states = append(states, State{Unit: e.Unit, Active: unit.ActiveState, Problem: unit.problem(e)})
	}
	return states, nil
}

// problem compares a unit with what the install of its application did.
func (u unitState) problem(e entry) string {
	switch {
	case u.LoadState == "not-found":
		return "its unit file is missing"
	case u.LoadState != "loaded":
		return "systemd can't load it: " + u.LoadState
	case u.failing():
		return "it failed"
	case e.EnableDone && !u.enabled():
		return "it isn't enabled"
	case e.StartDone && !u.active() && u.Type != "oneshot":
		return "it isn't running"
	}
	return ""
}

// Uninstall runs remove, which removes app, and takes back what app's installs
// did with units. If remove fails, the units run again.
func Uninstall(ctx context.Context, app string, remove func() error) error {
	_, stopped, err := Deactivate(ctx, app, RetireOptions{}, Options{})
	if err == nil {
		err = remove()
	}
	if err != nil {
		return errors.Join(err, Reactivate(ctx, app, stopped))
	}
	_, err = Retire(ctx, app, RetireOptions{}, Options{})
	return err
}
