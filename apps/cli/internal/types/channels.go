package types

import (
	"fmt"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
)

// ChannelOfficial is the special channel selector meaning the application's
// vendor-supported official option (or the default option when none is marked).
const ChannelOfficial = "official"

// ChannelInfo describes one installation option offered by an application on
// the current catalog operating system.
type ChannelInfo struct {
	Name          string `json:"name" yaml:"name"`
	InstallMethod string `json:"install_method" yaml:"install_method"`
	Official      bool   `json:"official" yaml:"official"`
	Default       bool   `json:"default" yaml:"default"`
	Available     bool   `json:"available" yaml:"available"`
}

var pinnedCatalogPlatform *platform.DetectionResult

func currentCatalogPlatform() platform.DetectionResult {
	if pinnedCatalogPlatform != nil {
		detected := *pinnedCatalogPlatform
		if detected.Architecture == "" {
			detected.Architecture = catalogArch
		}
		return detected
	}
	detected := catalogPlatform()
	detected.Architecture = catalogArch
	return detected
}

// PinCatalogPlatformForTesting overrides the detected platform used for option
// selection and availability checks. Production code must not call it.
func PinCatalogPlatformForTesting(detected platform.DetectionResult) (restore func()) {
	previous := pinnedCatalogPlatform
	copyVal := detected
	pinnedCatalogPlatform = &copyVal
	return func() { pinnedCatalogPlatform = previous }
}

// SelectedChannel returns the option id that SelectedOption() currently selects.
func (app CrossPlatformApp) SelectedChannel() string {
	return app.SelectedOption().OptionID()
}

// optionsForCurrentOS returns the install options targeting the current catalogOS,
// in catalog list order.
func (app CrossPlatformApp) optionsForCurrentOS() []InstallOption {
	var out []InstallOption
	for _, opt := range app.Install {
		if opt.AppliesToOS(catalogOS) {
			out = append(out, opt)
		}
	}
	return out
}

// CatalogChannelOrder returns the option ids for the current catalog OS in
// catalog order, unchanged by WithChannel selecting another option.
func (app CrossPlatformApp) CatalogChannelOrder() []string {
	opts := app.optionsForCurrentOS()
	if len(opts) == 0 {
		return nil
	}
	names := make([]string, 0, len(opts))
	seen := map[string]bool{}
	for _, opt := range opts {
		name := opt.OptionID()
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		names = append(names, name)
	}
	return names
}

// DefaultChannel returns the option id the catalog selects for this platform
// when no preference applies, even after WithChannel chose another one.
func (app CrossPlatformApp) DefaultChannel() string {
	raw, ok := app.selectRawOption(catalogOS, currentCatalogPlatform(), "")
	if !ok {
		return ""
	}
	return raw.OptionID()
}

// Channels returns every option defined for the current catalog OS, with
// official, default and platform availability metadata.
func (app CrossPlatformApp) Channels() []ChannelInfo {
	opts := app.optionsForCurrentOS()
	if len(opts) == 0 {
		return nil
	}
	defaultName := app.DefaultChannel()
	detected := currentCatalogPlatform()

	infos := make([]ChannelInfo, 0, len(opts))
	index := map[string]int{}
	for _, opt := range opts {
		name := opt.OptionID()
		if name == "" {
			continue
		}
		available := opt.MatchesHost(catalogOS, detected)
		// Platform/architecture variants of one option id are listed once.
		// Official and provider come from a variant available here.
		if i, seen := index[strings.ToLower(name)]; seen {
			if !infos[i].Available && available {
				infos[i].Available = true
				infos[i].Official = opt.Official
				infos[i].InstallMethod = opt.Provider
			}
			continue
		}
		index[strings.ToLower(name)] = len(infos)
		infos = append(infos, ChannelInfo{
			Name:          name,
			InstallMethod: opt.Provider,
			Official:      opt.Official,
			Default:       strings.EqualFold(name, defaultName),
			Available:     available,
		})
	}
	return infos
}

// WithChannel returns a copy of app whose SelectedOption() selects the option
// with the given id, provided its platforms match the current host.
//
// The special name "official" selects the available option with official: true
// (preferring the default option when it is official), falling back to the
// default option when no option is marked official.
func (app CrossPlatformApp) WithChannel(name string) (CrossPlatformApp, error) {
	wanted := strings.TrimSpace(name)
	if wanted == "" {
		return app, nil
	}

	opts := app.optionsForCurrentOS()
	if len(opts) == 0 {
		return CrossPlatformApp{}, fmt.Errorf("%s has no channel %q on %s; available channels: none", app.Name, wanted, catalogOS)
	}

	defaultName := app.DefaultChannel()
	detected := currentCatalogPlatform()

	matchIdx := -1
	knownButUnavailable := false
	if strings.EqualFold(wanted, ChannelOfficial) {
		// Prefer the default option when it is both official and available.
		for i, opt := range opts {
			if strings.EqualFold(opt.OptionID(), defaultName) && opt.Official && opt.MatchesHost(catalogOS, detected) {
				matchIdx = i
				break
			}
		}
		// Otherwise pick the best-matching available option marked official.
		if matchIdx < 0 {
			bestRank := rankNoMatch
			for i, opt := range opts {
				if !opt.Official {
					continue
				}
				if rank, ok := opt.PlatformRank(catalogOS, detected); ok && rank < bestRank {
					bestRank = rank
					matchIdx = i
				}
			}
		}
		// The catalog marks an official option for this OS but none is
		// available on this host: refuse rather than silently pick a community one.
		if matchIdx < 0 {
			for _, opt := range opts {
				if opt.Official {
					return CrossPlatformApp{}, fmt.Errorf("%s has no official channel available on %s; available channels: %s", app.Name, catalogOS, FormatAvailableChannels(app.Channels()))
				}
			}
		}
		// No option is marked official: fall back to the default option if available.
		if matchIdx < 0 {
			for i, opt := range opts {
				if strings.EqualFold(opt.OptionID(), defaultName) && opt.MatchesHost(catalogOS, detected) {
					matchIdx = i
					break
				}
			}
		}
		// Final fallback: best-matching available option.
		if matchIdx < 0 {
			bestRank := rankNoMatch
			for i, opt := range opts {
				if rank, ok := opt.PlatformRank(catalogOS, detected); ok && rank < bestRank {
					bestRank = rank
					matchIdx = i
				}
			}
		}
	} else {
		// Several entries may share an option id when they are disjoint
		// architecture variants of one option; pick the matching one.
		bestRank := rankNoMatch
		for i, opt := range opts {
			if !strings.EqualFold(opt.OptionID(), wanted) {
				continue
			}
			if rank, ok := opt.PlatformRank(catalogOS, detected); ok {
				if rank < bestRank {
					bestRank = rank
					matchIdx = i
				}
			} else {
				knownButUnavailable = true
			}
		}
	}

	if matchIdx < 0 {
		avail := FormatAvailableChannels(app.Channels())
		if knownButUnavailable {
			return CrossPlatformApp{}, fmt.Errorf("%s channel %q is not available on %s; available channels: %s", app.Name, wanted, catalogOS, avail)
		}
		return CrossPlatformApp{}, fmt.Errorf("%s has no channel %q on %s; available channels: %s", app.Name, wanted, catalogOS, avail)
	}

	chosenID := opts[matchIdx].OptionID()
	// Preserve exact struct equality when the default option is already active.
	if app.SelectedOptionID == "" && strings.EqualFold(chosenID, defaultName) {
		return app, nil
	}

	copied := app
	copied.SelectedOptionID = chosenID
	return copied, nil
}

// FormatAvailableChannels formats the available channels in infos as a
// comma-separated list with official and default markers.
func FormatAvailableChannels(infos []ChannelInfo) string {
	parts := make([]string, 0, len(infos))
	for _, ch := range infos {
		if !ch.Available {
			continue
		}
		var tags []string
		if ch.Official {
			tags = append(tags, "official")
		}
		if ch.Default {
			tags = append(tags, "default")
		}
		if len(tags) > 0 {
			parts = append(parts, fmt.Sprintf("%s (%s)", ch.Name, strings.Join(tags, ", ")))
		} else {
			parts = append(parts, ch.Name)
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

// WithDetectionHintsFrom returns app with a missing destination on its active
// option filled from the same option in catalog, when both install the same
// binary through the same provider.
func (app CrossPlatformApp) WithDetectionHintsFrom(catalog CrossPlatformApp) CrossPlatformApp {
	active, ok := app.SelectedOptionForPlatform(catalogOS, currentCatalogPlatform())
	if !ok || active.Destination() != "" || active.Verify.Binary == "" {
		return app
	}
	current, err := catalog.WithChannel(app.SelectedChannel())
	if err != nil {
		return app
	}
	hint, ok := current.SelectedOptionForPlatform(catalogOS, currentCatalogPlatform())
	if !ok || hint.Provider != active.Provider || hint.Verify.Binary != active.Verify.Binary || hint.Destination() == "" {
		return app
	}
	copied := app
	copied.Install = append([]InstallOption(nil), app.Install...)
	detected := currentCatalogPlatform()
	for i, opt := range copied.Install {
		if strings.EqualFold(opt.OptionID(), active.OptionID()) && opt.MatchesHost(catalogOS, detected) {
			copied.Install[i] = opt.SetDestination(hint.Destination())
			break
		}
	}
	return copied
}
