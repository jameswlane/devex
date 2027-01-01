package shellrc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// TakeOptions configures Take.
type TakeOptions struct {
	// Name is the application whose lines are being removed.
	Name string
	// Remove holds the candidate startup lines to take out.
	Remove Actions
	// Keep holds lines that must stay regardless of other applications
	// (such as the application's own new definition on reinstall).
	Keep Actions
	// Skip holds lowercase names of tracked applications not to consult.
	Skip map[string]bool
	// DryRun previews without changing startup files or records.
	DryRun bool
	// Resolve returns the declared startup lines of another tracked application,
	// or an error when its definition is unavailable.
	Resolve func(name string) (Actions, error)
	// Redact, when non-nil, scrubs sensitive values from emitted lines.
	Redact func(string) string
	// Emit receives each user-visible status line.
	Emit func(string)
}

// Take removes the lines in opts.Remove (except those in opts.Keep or declared
// by another tracked application) from every supported shell's startup file.
// Lines kept for another tracked application are handed over to it; when
// another tracked application's definition is unavailable, all candidate lines
// are kept and assigned to it.
func Take(ctx context.Context, repo types.Repository, opts TakeOptions) ([]Removed, error) {
	if opts.Remove.Empty() {
		return nil, nil
	}
	home, err := userHome()
	if err != nil {
		return nil, err
	}
	drop := opts.Remove.without(opts.Keep, home)
	if drop.Empty() {
		return nil, nil
	}
	keep, others, unknown, err := collectKeepActions(repo, opts)
	if err != nil {
		return nil, err
	}
	// Without a definition, an application may need any of the lines.
	removed, err := RemoveActions(ctx, drop, keep, opts.DryRun || len(unknown) > 0)
	emitTakeResults(removed, unknown, opts)
	if err == nil && !opts.DryRun {
		err = handOverTake(opts.Name, drop, others, unknown, home)
	}
	if len(unknown) > 0 {
		return nil, err
	}
	return removed, err
}

func collectKeepActions(repo types.Repository, opts TakeOptions) (Actions, map[string]Actions, []string, error) {
	var keep Actions
	keep.Add(opts.Keep)
	others := map[string]Actions{}
	var unknown []string
	if repo == nil {
		return keep, others, nil, nil
	}
	tracked, err := repo.ListApps()
	if err != nil {
		return Actions{}, nil, nil, fmt.Errorf("cannot check which applications share its shell startup lines: %w", err)
	}
	for _, other := range tracked {
		if strings.EqualFold(other.Name, opts.Name) || opts.Skip[strings.ToLower(other.Name)] {
			continue
		}
		if opts.Resolve == nil {
			unknown = append(unknown, other.Name)
			continue
		}
		declared, err := opts.Resolve(other.Name)
		if err != nil {
			unknown = append(unknown, other.Name)
			continue
		}
		others[other.Name] = declared
		keep.Add(declared)
	}
	slices.Sort(unknown)
	return keep, others, unknown, nil
}

func emitTakeResults(removed []Removed, unknown []string, opts TakeOptions) {
	if opts.Emit == nil {
		return
	}
	scrub := opts.Redact
	if scrub == nil {
		scrub = func(s string) string { return s }
	}
	for _, file := range removed {
		path := scrub(file.Path)
		for _, entry := range file.Entries {
			line := scrub(entry)
			switch {
			case len(unknown) > 0:
				opts.Emit(fmt.Sprintf("  Keep in %s, because the definition of %s is unavailable and it may need this line: %s", path, strings.Join(unknown, ", "), line))
			case opts.DryRun:
				opts.Emit(fmt.Sprintf("  Would remove from %s: %s", path, line))
			default:
				opts.Emit(fmt.Sprintf("  Remove from %s: %s", path, line))
			}
		}
	}
}

func handOverTake(name string, drop Actions, others map[string]Actions, unknown []string, home string) error {
	var failures []error
	if added, err := Recorded(name); err != nil {
		failures = append(failures, err)
	} else if owned := added.in(drop, home); !owned.Empty() {
		for other, declared := range others {
			failures = append(failures, handOverLines(owned, other, declared, home))
		}
		// With an unknown definition all lines stay, for a later attempt.
		if len(unknown) == 0 {
			failures = append(failures, retire(name, owned))
		}
	}
	if len(unknown) != 0 && !HasProfileHistory(home) {
		drop = drop.beforeProfiles()
	}
	for _, other := range unknown {
		failures = append(failures, Assign(other, drop))
	}
	return errors.Join(failures...)
}
