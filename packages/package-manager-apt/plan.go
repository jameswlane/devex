package main

import (
	"context"
	"fmt"
	"os"
	"slices"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// filePlan makes the functions that change files only say what they would do.
// A dry run and describe use it, so they decide like the real run does.
type filePlan struct {
	// applied holds the source definitions that an earlier item brings already.
	applied map[string]bool
	// reported holds the files that an earlier item changes already.
	reported map[string]bool
	removed  map[string]bool
	// owners are the items of the request.
	owners []string
	// replaced holds the installed sources that only those items use.
	replaced []devexSourceClaim
}

// planKey tells the definitions of a source with and without a pin apart.
func (src APTSource) planKey() string {
	return fmt.Sprintf("%s %t", src.Name, src.Pin != nil)
}

// plannedActions words the actions of a real run as plans.
var plannedActions = map[string]string{
	"created": "create",
	"updated": "update",
	"removed": "remove",
	"skipped": "skip",
}

// planState reads the ownership state for a dry run. It takes no lock, because
// that creates files, and it must never be saved.
func (a *APTInstaller) planState() (*ownershipState, error) {
	st, err := a.loadOwnership()
	if err != nil {
		return nil, err
	}
	st.plan = &filePlan{applied: map[string]bool{}, reported: map[string]bool{}, removed: map[string]bool{}}
	return st, nil
}

// replaces reports whether only items of this request own entry. Switching an
// app to another channel removes its old source first, but checks the new one
// with a dry run before that, so its own old source is no error, only a note.
func (p *filePlan) replaces(entry *ownedFile) bool {
	return !slices.ContainsFunc(entry.Owners, func(owner string) bool { return !slices.Contains(p.owners, owner) })
}

// planned words changes as plans and drops those of files changed before.
func (p *filePlan) planned(changes []sdk.Change) []sdk.Change {
	var plans []sdk.Change
	for _, change := range changes {
		if p.reported[change.Name] {
			continue
		}
		p.reported[change.Name] = change.Action != "skipped"
		change.Action = plannedActions[change.Action]
		plans = append(plans, change)
	}
	return plans
}

// planSources returns what applySource would do for an owner's sources.
func (a *APTInstaller) planSources(ctx context.Context, cc *sdk.CommandContext, owner string, sources []APTSource, st *ownershipState) ([]sdk.Change, error) {
	var plans []sdk.Change
	for _, src := range sources {
		changes, _, _, _, err := a.applySource(ctx, cc, owner, src, st)
		plans = append(plans, st.plan.planned(changes)...)
		if err != nil {
			return plans, fmt.Errorf("prepare APT source %s: %w", src.Name, err)
		}
	}
	return plans, nil
}

// planRequestSources plans the sources of the settings and of every item
// without an error in itemErrs, and adds the errors a real run would give. The
// settings changes come first in those of the first item. The notes name old
// sources that an install, unlike a channel switch, doesn't accept.
func (a *APTInstaller) planRequestSources(ctx context.Context, cc *sdk.CommandContext, settingsSources []APTSource, items []APTItem, itemSources [][]APTSource, itemErrs []error) ([][]sdk.Change, []string, error) {
	plans := make([][]sdk.Change, max(len(items), 1))
	if !anySources(settingsSources, itemSources, itemErrs) {
		return plans, nil, nil
	}
	st, err := a.planState()
	if err != nil {
		return nil, nil, err
	}
	// A hook can still change the files that an error is about.
	hooksFirst := os.Getenv("DEVEX_PRE_INSTALL_HOOKS") == "1"
	for _, item := range items {
		st.plan.owners = append(st.plan.owners, normalizeOwner(item.itemID()))
	}
	duplicates, err := a.checkDuplicateDevExSources(settingsSources, itemSources, itemErrs, st)
	if err != nil && !hooksFirst {
		return nil, nil, err
	}
	plans[0], err = a.planSources(ctx, cc, settingsSourceOwner, settingsSources, st)
	if err != nil && !hooksFirst {
		return nil, nil, err
	}
	var notes []string
	for i, item := range items {
		if itemErrs[i] != nil {
			continue
		}
		if !hooksFirst && duplicates[i] != nil {
			itemErrs[i] = duplicates[i]
			continue
		}
		for _, src := range itemSources[i] {
			if old, found := findDuplicateClaim(src, st.plan.replaced); found {
				notes = append(notes, fmt.Sprintf("source %q duplicates DevEx source %q at %s: installing %s fails unless that source is removed first", src.Name, old.name, old.path, item.itemID()))
			}
		}
		changes, planErr := a.planSources(ctx, cc, item.itemID(), itemSources[i], st)
		plans[i] = append(plans[i], changes...)
		if !hooksFirst {
			itemErrs[i] = planErr
		}
	}
	return plans, notes, nil
}

func (a *APTInstaller) warnAll(notes []string) {
	for _, note := range notes {
		a.getLogger().Warning("%s", note)
	}
}

func anySources(settingsSources []APTSource, itemSources [][]APTSource, itemErrs []error) bool {
	if len(settingsSources) > 0 {
		return true
	}
	for i, sources := range itemSources {
		if itemErrs[i] == nil && len(sources) > 0 {
			return true
		}
	}
	return false
}

// planRemoval returns what removeSourcesForItem would do.
func (a *APTInstaller) planRemoval(ctx context.Context, owner string, sources []APTSource, st *ownershipState) ([]sdk.Change, error) {
	changes, _, err := a.removeSourcesForItem(ctx, owner, sources, st)
	return st.plan.planned(changes), err
}

// planKeyRefresh returns the keyrings an upgrade would replace.
func (a *APTInstaller) planKeyRefresh(ctx context.Context, cc *sdk.CommandContext, owner string, sources []APTSource, st *ownershipState) ([]sdk.Change, error) {
	changes, err := a.refreshKeyrings(ctx, owner, sources, st, cc.Options.Offline)
	return st.plan.planned(changes), err
}

// refreshKeyrings refreshes the keyring of each source and stops at an error.
func (a *APTInstaller) refreshKeyrings(ctx context.Context, owner string, sources []APTSource, st *ownershipState, offline bool) ([]sdk.Change, error) {
	var changes []sdk.Change
	for _, src := range sources {
		if src.KeyData != "" || src.KeyFile != "" {
			loaded, err := a.loadKey(src)
			if err != nil {
				return changes, err
			}
			src = loaded
		}
		if err := st.claimKey(src); err != nil {
			return changes, err
		}
		change, err := a.refreshKeyring(ctx, owner, src, st, offline)
		if err != nil {
			return changes, err
		}
		if change != nil {
			changes = append(changes, *change)
		}
	}
	return changes, nil
}

func plannedResult(item APTItem, changes []sdk.Change, err error) sdk.Result {
	result := sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned, Changes: changes}
	if err != nil {
		result.Status, result.Error = sdk.StatusFailed, err.Error()
	}
	return result
}

// planUpgrade returns what handleUpgrade would do.
func (a *APTInstaller) planUpgrade(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings) ([]sdk.Result, error) {
	st, err := a.planState()
	if err != nil {
		return nil, err
	}
	settingsChanges, err := a.planKeyRefresh(ctx, cc, settingsSourceOwner, settings.Sources, st)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return []sdk.Result{{Item: "apt", Status: sdk.StatusPlanned, Changes: settingsChanges}}, nil
	}
	results := make([]sdk.Result, 0, len(items))
	for i, item := range items {
		changes, itemErr := a.planKeyRefresh(ctx, cc, item.itemID(), item.Sources, st)
		if i == 0 {
			changes = append(settingsChanges, changes...)
		}
		if itemErr == nil {
			changes = append(changes, packageChanges(item.effectivePackages(), "upgrade")...)
		}
		results = append(results, plannedResult(item, changes, itemErr))
	}
	return results, nil
}
