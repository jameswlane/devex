package sdk

import "go.yaml.in/yaml/v3"

// CatalogPolicy describes how to parse and plan an install option even when
// the provider cannot run on the machine editing the catalog. All fields are
// declarative. No executable commands are read from registry metadata.
type CatalogPolicy struct {
	SetupPlatforms     []string            `json:"setup_platforms,omitempty" yaml:"setup_platforms"`
	Retry              string              `json:"retry,omitempty" yaml:"retry"`
	Reversible         bool                `json:"reversible,omitempty" yaml:"reversible"`
	ContainerExclusion string              `json:"container_exclusion,omitempty" yaml:"container_exclusion"`
	Structured         bool                `json:"structured,omitempty" yaml:"structured"`
	ArtifactSuffix     string              `json:"artifact_suffix,omitempty" yaml:"artifact_suffix"`
	Aliases            []string            `json:"aliases,omitempty" yaml:"aliases"`
	Choices            map[string][]string `json:"choices,omitempty" yaml:"choices"`
	DebianPackages     bool                `json:"debian_packages,omitempty" yaml:"debian_packages"`
	DefaultRemote      string              `json:"default_remote,omitempty" yaml:"default_remote"`
	Dependents         bool                `json:"dependents,omitempty" yaml:"dependents"`
	EnsureTool         bool                `json:"ensure_tool,omitempty" yaml:"ensure_tool"`
	Flags              []string            `json:"flags,omitempty" yaml:"flags"`
	Inventory          bool                `json:"inventory,omitempty" yaml:"inventory"`
	Maintenance        []string            `json:"maintenance,omitempty" yaml:"maintenance"`
	ProbeTracked       bool                `json:"probe_tracked,omitempty" yaml:"probe_tracked"`
	Protect            []string            `json:"protect,omitempty" yaml:"protect"`
	QueryUninstall     bool                `json:"query_uninstall,omitempty" yaml:"query_uninstall"`
	RefreshLists       bool                `json:"refresh_lists,omitempty" yaml:"refresh_lists"`
	RefreshPin         bool                `json:"refresh_pin,omitempty" yaml:"refresh_pin"`
	RequireURL         bool                `json:"require_url,omitempty" yaml:"require_url"`
	Resource           string              `json:"resource,omitempty" yaml:"resource"`
	ScriptDownload     bool                `json:"script_download,omitempty" yaml:"script_download"`
	TargetOption       string              `json:"target_option,omitempty" yaml:"target_option"`
	ScopeOption        string              `json:"scope_option,omitempty" yaml:"scope_option"`
	Selector           string              `json:"selector,omitempty" yaml:"selector"`
	Short              map[string]string   `json:"short,omitempty" yaml:"short"`
	UpgradeItem        bool                `json:"upgrade_item,omitempty" yaml:"upgrade_item"`
	Values             []string            `json:"values,omitempty" yaml:"values"`
	Verb               string              `json:"verb,omitempty" yaml:"verb"`
}

// CatalogFromMetadata reads the same policy the registry publishes from the
// plugin's embedded metadata.yaml. Invalid embedded data is a build defect.
func CatalogFromMetadata(data []byte) *CatalogPolicy {
	var doc struct {
		Catalog *CatalogPolicy `yaml:"catalog"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		panic(err)
	}
	return doc.Catalog
}
