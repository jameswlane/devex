package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var knownPlatformTargets = func() map[string]any {
	names := map[string]any{}
	for _, target := range slices.Concat(types.PlatformOSNames(), platform.ReleaseFileIDs()) {
		names[target] = true
	}
	for _, distro := range knownLinuxDistros {
		names[distro.id] = true
		for _, parent := range distro.like {
			names[parent] = true
		}
	}
	return names
}()

// PlatformWarnings flags unfamiliar targets without rejecting an unlisted
// distribution. The running host also knows its own ID and parents.
func PlatformWarnings(app types.CrossPlatformApp) []Diagnostic {
	var warnings []Diagnostic
	for i, option := range app.Install {
		for j, raw := range option.Platforms {
			spec, err := types.ParsePlatformSpec(raw)
			if err != nil || knownPlatformTargets[spec.Target] != nil {
				continue
			}
			if message := unknownPlatform(spec.Target); message != "" {
				warnings = append(warnings, Diagnostic{
					Severity: SeverityWarning, Category: CategorySchema,
					Field:   fmt.Sprintf("install[%d].platforms[%d]", i, j),
					Message: fmt.Sprintf("%s: %s", app.Name, message),
				})
			}
		}
	}
	return warnings
}

func unknownPlatform(target string) string {
	host := types.CatalogPlatform()
	known := maps.Clone(knownPlatformTargets)
	for _, id := range append([]string{host.Distribution}, host.DistributionLike...) {
		if id != "" && id != "unknown" {
			known[strings.ToLower(strings.TrimSpace(id))] = true
		}
	}
	if known[target] != nil {
		return ""
	}
	message := fmt.Sprintf("unknown platform %q", target)
	if nearest := pluginschema.NearestKey(target, known); nearest != "" {
		message += " (did you mean " + nearest + "?)"
	}
	return message
}
