package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/viper"
)

// Where a definition can come from, other than a configuration tier.
const (
	// OriginConfigFile is the applications list of the CLI config file.
	OriginConfigFile = "config_file"
	// OriginCatalog is the catalog, for an application no tier defines.
	OriginCatalog = "catalog"
)

// AppOrigin says where the definition that DevEx uses for an application comes
// from.
type AppOrigin struct {
	// Tier is the key of a configuration tier, or one of the Origin constants.
	Tier string `json:"tier" yaml:"tier"`
	// Overrides are the tiers whose definition this one replaces.
	Overrides []string `json:"overrides,omitempty" yaml:"overrides,omitempty"`
}

// AppOrigins holds the origin of each application in the configuration.
type AppOrigins struct {
	names    map[string]string // tier key to what messages call it
	order    []string
	display  map[string]string // lowercase application name to the name as written
	origins  map[string]AppOrigin
	defaults map[string]bool
	// turnedOff are default applications that a later tier made optional.
	turnedOff map[string]bool
}

// LoadAppOrigins finds which tier each application comes from.
func LoadAppOrigins(settings CrossPlatformSettings) (*AppOrigins, error) {
	o := &AppOrigins{names: map[string]string{}, display: map[string]string{}, origins: map[string]AppOrigin{}, defaults: map[string]bool{}, turnedOff: map[string]bool{}}
	for _, tier := range ConfigTiers(settings) {
		loaded, err := LoadTierApplications(tier.Dir)
		if err != nil {
			return nil, fmt.Errorf("find the applications of the tier %s: %w", tier.Name, err)
		}
		o.order = append(o.order, tier.Key)
		o.names[tier.Key] = tier.Name
		for _, app := range loaded.Apps() {
			o.define(app.Name, tier.Key, app.Default)
		}
	}
	o.order = append(o.order, OriginConfigFile, OriginCatalog)
	o.names[OriginConfigFile] = "applications list in the CLI config file"
	o.names[OriginCatalog] = "catalog"
	for _, name := range listedDefinitionNames() {
		// An install takes everything in the list.
		o.define(name, OriginConfigFile, true)
	}
	return o, nil
}

func (o *AppOrigins) define(name, tier string, isDefault bool) {
	key := normalizeDepName(name)
	o.turnedOff[key] = !isDefault && (o.turnedOff[key] || o.defaults[key])
	o.defaults[key] = isDefault
	origin, exists := o.origins[key]
	if exists && origin.Tier != tier {
		origin.Overrides = append(slices.Clone(origin.Overrides), origin.Tier)
	}
	origin.Tier = tier
	o.origins[key] = origin
	o.display[key] = name
}

// listedDefinitionNames returns the applications that the list in the CLI
// config file defines, not those it only names.
func listedDefinitionNames() []string {
	listed, _ := ApplicationsList().([]any)
	var names []string
	for _, entry := range listed {
		fields, _ := stringKeys(entry)
		if name, _ := fields["name"].(string); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// Of returns the origin of an application.
func (o *AppOrigins) Of(app string) AppOrigin {
	if origin, ok := o.origins[normalizeDepName(app)]; ok {
		return origin
	}
	return AppOrigin{Tier: OriginCatalog}
}

// ByTier returns the applications of the configuration, sorted by name, under
// the key of the tier each comes from.
func (o *AppOrigins) ByTier() map[string][]string {
	byTier := map[string][]string{}
	for key, origin := range o.origins {
		byTier[origin.Tier] = append(byTier[origin.Tier], o.display[key])
	}
	for _, apps := range byTier {
		slices.Sort(apps)
	}
	return byTier
}

// Tiers returns the keys that AppOrigin.Tier can have, in loading order.
func (o *AppOrigins) Tiers() []string { return slices.Clone(o.order) }

// TierName returns what messages call the tier with key.
func (o *AppOrigins) TierName(key string) string { return o.names[key] }

// Describe returns the application's name, with the tiers it overrides.
func (o *AppOrigins) Describe(app string) string {
	origin := o.Of(app)
	if len(origin.Overrides) == 0 {
		return app
	}
	names := make([]string, 0, len(origin.Overrides))
	for _, tier := range origin.Overrides {
		names = append(names, o.names[tier])
	}
	return fmt.Sprintf("%s (overrides %s)", app, strings.Join(names, ", "))
}

// Lines lists apps under the tier that each comes from, in loading order.
func (o *AppOrigins) Lines(apps []string) []string {
	var lines []string
	for _, tier := range o.order {
		var described []string
		for _, app := range apps {
			if o.Of(app).Tier == tier {
				described = append(described, o.Describe(app))
			}
		}
		if len(described) > 0 {
			lines = append(lines, fmt.Sprintf("%s: %s", o.names[tier], strings.Join(described, ", ")))
		}
	}
	return lines
}

// TurnedOffLines lists the default applications that a later tier made optional,
// under the tier that did.
func (o *AppOrigins) TurnedOffLines() []string {
	var apps []string
	for key, off := range o.turnedOff {
		if off {
			apps = append(apps, o.display[key])
		}
	}
	if len(apps) == 0 {
		return nil
	}
	slices.Sort(apps)
	lines := []string{"Not installed by default, because a later tier says so:"}
	for _, line := range o.Lines(apps) {
		lines = append(lines, "  "+line)
	}
	return lines
}

// MachineReport says which machine folder DevEx looks for, and which it leaves
// out.
type MachineReport struct {
	// Name is the folder name DevEx looks for.
	Name string `json:"name" yaml:"name"`
	// Folder is the folder for this machine, or where it would be.
	Folder string `json:"folder" yaml:"folder"`
	Used   bool   `json:"used" yaml:"used"`
	Error  string `json:"error,omitempty" yaml:"error,omitempty"`
	// Unused are the folders for other machines.
	Unused []UnusedMachineFolder `json:"unused,omitempty" yaml:"unused,omitempty"`
}

// UnusedMachineFolder is a folder for another machine.
type UnusedMachineFolder struct {
	Folder       string   `json:"folder" yaml:"folder"`
	Applications []string `json:"applications,omitempty" yaml:"applications,omitempty"`
	Error        string   `json:"error,omitempty" yaml:"error,omitempty"`
}

// MachineReport describes the machine tier of settings.
func (s *CrossPlatformSettings) MachineReport() MachineReport {
	machine := s.Machine()
	report := MachineReport{Name: machine.Name, Folder: machine.Dir, Used: machine.Found && machine.Err == nil}
	if machine.Err != nil {
		report.Error = machine.Err.Error()
	} else if machine.NameErr != nil {
		report.Error = machine.NameErr.Error()
	}
	for _, name := range machine.Others {
		unused := UnusedMachineFolder{Folder: filepath.Join(s.GetUserConfigDir(), MachinesDirectory, name)}
		loaded, err := LoadTierApplications(unused.Folder)
		if err != nil {
			unused.Error = err.Error()
		}
		for _, app := range loaded.Apps() {
			unused.Applications = append(unused.Applications, app.Name)
		}
		slices.Sort(unused.Applications)
		report.Unused = append(report.Unused, unused)
	}
	return report
}

// Lines is the report as text.
func (r MachineReport) Lines() []string {
	var lines []string
	switch {
	case r.Name == "":
		lines = append(lines, "Machine name: unknown")
	case r.Used:
		lines = append(lines, fmt.Sprintf("Machine name: %s, uses %s", r.Name, r.Folder))
	case r.Error != "":
		lines = append(lines, "Machine name: "+r.Name)
	default:
		lines = append(lines, fmt.Sprintf("Machine name: %s, no folder %s", r.Name, r.Folder))
	}
	if r.Error != "" {
		lines = append(lines, "Problem: "+r.Error)
	}
	for _, unused := range r.Unused {
		line := fmt.Sprintf("Not used, for another machine: %s", unused.Folder)
		if len(unused.Applications) > 0 {
			line += fmt.Sprintf(" (%s)", strings.Join(unused.Applications, ", "))
		}
		if unused.Error != "" {
			line += " (can't be read: run 'devex config validate')"
		}
		lines = append(lines, line)
	}
	return lines
}

// OriginLines tells a dry run where apps come from and which machine folder
// counts. A configuration that can't be read has failed before that.
func OriginLines(settings CrossPlatformSettings, apps []string) ([]string, error) {
	origins, err := LoadAppOrigins(settings)
	if err != nil {
		return nil, err
	}
	var lines []string
	if len(apps) > 0 {
		lines = append(lines, "Applications by configuration tier:")
		for _, line := range origins.Lines(apps) {
			lines = append(lines, "  "+line)
		}
	}
	lines = append(lines, origins.TurnedOffLines()...)
	var left []string
	for _, app := range origins.ByTier()[TierMachine] {
		selected := slices.ContainsFunc(apps, func(name string) bool { return normalizeDepName(name) == normalizeDepName(app) })
		if !selected && origins.defaults[normalizeDepName(app)] {
			left = append(left, app)
		}
	}
	if len(left) > 0 {
		line := fmt.Sprintf("Not part of this run, from %s: %s", origins.names[TierMachine], strings.Join(left, ", "))
		if viper.IsSet("applications") {
			line += " (the applications list in the CLI config file decides what an install takes)"
		}
		lines = append(lines, line)
	}
	return append(lines, settings.MachineReport().Lines()...), nil
}
