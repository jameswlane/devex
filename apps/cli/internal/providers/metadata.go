package providers

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"gopkg.in/yaml.v3"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// metadataFile is the part of a plugin's metadata.yaml the registry serves
// as provider metadata.
type metadataFile struct {
	Catalog    *sdk.CatalogPolicy `yaml:"catalog"`
	Name       string             `yaml:"name"`
	Type       string             `yaml:"type"`
	APIVersion int                `yaml:"api_version"`
	Priority   int                `yaml:"priority"`
	Platforms  map[string]struct {
		Distros []string `yaml:"distros"`
	} `yaml:"platforms"`
	Conflicts []string `yaml:"conflicts"`
	Provides  []string `yaml:"provides"`
	Roles     []string `yaml:"roles"`
	Requires  []string `yaml:"requires"`
	// ItemFromOperand is served in the registry under supports (#1036).
	ItemFromOperand []sdk.OperandRule `yaml:"item_from_operand"`
	// Detect is served in the registry under supports (#1034).
	Detect []string `yaml:"detect"`
}

// ReadMetadataDir reads every <dir>/*/metadata.yaml, such as the repository's
// packages directory, as plugin manifests. Tools that check the bundled
// catalog without a registry use it.
func ReadMetadataDir(dir string) (map[string]sdk.PluginMetadata, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*", "metadata.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	out := make(map[string]sdk.PluginMetadata, len(files))
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // dir is a trusted repository path
		if err != nil {
			return nil, err
		}
		var doc metadataFile
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		if doc.Name == "" {
			continue
		}
		var platforms []string
		for platform := range doc.Platforms {
			platforms = append(platforms, platform)
		}
		sort.Strings(platforms)
		out[doc.Name] = sdk.PluginMetadata{
			PluginInfo: sdk.PluginInfo{
				Catalog:    doc.Catalog,
				APIVersion: doc.APIVersion,
				Name:       doc.Name,
				Provides:   doc.Provides,
				Roles:      doc.Roles,
				Requires:   doc.Requires,
			},
			Conflicts: doc.Conflicts,
			Platforms: osFamilies(platforms),
			Priority:  doc.Priority,
			Supports:  sdk.PluginSupport{Distributions: doc.Platforms["linux"].Distros, ItemFromOperand: doc.ItemFromOperand, Detect: doc.Detect},
			Type:      doc.Type,
		}
	}
	return out, nil
}
