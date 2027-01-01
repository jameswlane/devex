package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// FeatureItem is a set of Windows optional features, or WSL.
type FeatureItem struct {
	sdk.ItemBase
	Features []string `json:"features,omitempty" devex:"description=Windows optional features to turn on, by the names Get-WindowsOptionalFeature lists"`
	WSL      bool     `json:"wsl,omitempty" devex:"description=Install Windows Subsystem for Linux without a Linux distribution"`
}

// FeatureSettings has only the settings every plugin takes.
type FeatureSettings struct {
	sdk.SettingsBase
}

func (i FeatureItem) id() string {
	if i.ID == "" && len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.ID
}

// featureName covers the names Windows uses. It has no wildcards, which the
// DISM commands would accept, and no quotation marks.
var featureName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~$+-]*$`)

func (i FeatureItem) validate() error {
	if i.id() == "" {
		return errors.New("no Windows feature specified")
	}
	if i.WSL == (len(i.Features) > 0) {
		return fmt.Errorf("%s: set either features or wsl: true", i.id())
	}
	if len(i.Features) > maxFeatures {
		return fmt.Errorf("%s: list at most %d features", i.id(), maxFeatures)
	}
	for n, name := range i.Features {
		if !featureName.MatchString(name) {
			return fmt.Errorf("%s: %q is not the name of a Windows feature; wildcards are not supported", i.id(), name)
		}
		if slices.ContainsFunc(i.Features[:n], func(earlier string) bool { return strings.EqualFold(earlier, name) }) {
			return fmt.Errorf("%s: %s is listed twice", i.id(), name)
		}
	}
	return nil
}
