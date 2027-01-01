package main

import (
	"context"
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// describeSources adds what an install would do to the keys, sources and pins
// of the settings and items.
func (a *APTInstaller) describeSources(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings, desc *sdk.Description) error {
	defaultArch := defaultHostArch(cc)
	settingsSources, err := a.validateAndDedupeSources(settings.Sources, defaultArch)
	if err != nil {
		return err
	}
	details := map[string]string{}
	a.addSourceDetails(details, settingsSources)
	itemSources := make([][]APTSource, len(items))
	for i, item := range items {
		if itemSources[i], err = a.validateAndDedupeSources(item.Sources, defaultArch); err != nil {
			return err
		}
		a.addSourceDetails(details, itemSources[i])
	}
	itemErrs := make([]error, len(items))
	plans, notes, err := a.planRequestSources(ctx, cc, settingsSources, items, itemSources, itemErrs)
	if err != nil {
		return err
	}
	desc.Notes = append(desc.Notes, notes...)
	for i := range plans {
		if i < len(itemErrs) && itemErrs[i] != nil {
			desc.Notes = append(desc.Notes, fmt.Sprintf("%s would fail: %v", items[i].itemID(), itemErrs[i]))
		}
		describeSourceChanges(plans[i], details, desc)
	}
	return nil
}

// addSourceDetails says, by path, what each file of sources is for.
func (a *APTInstaller) addSourceDetails(details map[string]string, sources []APTSource) {
	for _, src := range sources {
		keyPath, sourcePath, pinPath := a.keyringFilePath(src.Name), a.sourceFilePath(src.Name), a.pinFilePath(src.Name)
		details[keyPath] = fmt.Sprintf("pinned GPG key%s at %s", src.keyOrigin(), keyPath)
		details[sourcePath] = describeAPTSource(src, sourcePath)
		details[pinPath] = fmt.Sprintf("Configure APT preferences pin in %s", pinPath)
	}
}

// keyOrigin says where a key that comes with the configuration is from.
func (src APTSource) keyOrigin() string {
	switch {
	case src.localKey == nil:
		return ""
	case src.KeyFile != "":
		return " from " + src.KeyFile
	default:
		return " from key_data"
	}
}

func describeSourceChanges(changes []sdk.Change, details map[string]string, desc *sdk.Description) {
	for _, change := range changes {
		if change.Action == "skip" {
			desc.Notes = append(desc.Notes, fmt.Sprintf("Would leave %s as it is (%v)", change.Name, change.Detail["reason"]))
			continue
		}
		kind, detail := sdk.ActionFile, details[change.Name]
		switch change.Kind {
		case "apt-source":
			kind = sdk.ActionRepository
		case "apt-keyring":
			verb := "Install "
			if change.Action == "update" {
				verb = "Update "
			}
			detail = verb + detail
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: kind, Target: change.Name, Scope: sdk.ScopeSystem, Detail: detail})
	}
}

// describeKeyRefresh adds the keyrings an upgrade would replace.
func (a *APTInstaller) describeKeyRefresh(ctx context.Context, cc *sdk.CommandContext, items []APTItem, settings APTSettings, desc *sdk.Description) error {
	results, err := a.planUpgrade(ctx, cc, items, settings)
	if err != nil {
		return err
	}
	for _, result := range results {
		if result.Error != "" {
			desc.Notes = append(desc.Notes, fmt.Sprintf("%s would fail: %s", result.Item, result.Error))
		}
		for _, change := range result.Changes {
			if change.Kind == "apt-keyring" {
				describeSourceChanges([]sdk.Change{change}, map[string]string{change.Name: "pinned GPG key at " + change.Name}, desc)
			}
		}
	}
	return nil
}
