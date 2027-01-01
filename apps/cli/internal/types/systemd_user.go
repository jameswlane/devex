package types

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// SystemdUserUnit is the systemd_user action: a unit of the user's own systemd
// to install, enable and start.
type SystemdUserUnit struct {
	Unit string `mapstructure:"unit" yaml:"unit"`
	// Source is the unit file to install. Without it the unit must come from
	// somewhere else, such as the application's package.
	Source string `mapstructure:"source" yaml:"source,omitempty"`
	// Enable starts the unit at every login, Now right away. Both default to true.
	Enable *bool `mapstructure:"enable" yaml:"enable,omitempty"`
	Now    *bool `mapstructure:"now" yaml:"now,omitempty"`
}

// Enabled returns Enable or its default.
func (u SystemdUserUnit) Enabled() bool { return u.Enable == nil || *u.Enable }

// Started returns Now or its default.
func (u SystemdUserUnit) Started() bool { return u.Now == nil || *u.Now }

// systemdUnitName is a unit that systemctl takes as it is: no option, no path
// and no pattern. The second group is the instance of a template.
var systemdUnitName = regexp.MustCompile(`^[A-Za-z0-9:_][A-Za-z0-9:_.\\-]*(@[A-Za-z0-9:_.\\-]*)?\.(service|socket|timer|path|target)$`)

// Validate checks the name of the unit and that the action does something.
func (u SystemdUserUnit) Validate() error {
	if u.Unit == "" {
		return errors.New("systemd_user needs a unit, such as syncthing.service")
	}
	name := systemdUnitName.FindStringSubmatch(u.Unit)
	switch {
	case name == nil || len(u.Unit) > 255:
		return fmt.Errorf("invalid systemd_user unit %q: give the full name of a service, socket, timer, path or target, such as syncthing.service", u.Unit)
	case name[1] == "@":
		return fmt.Errorf("invalid systemd_user unit %q: give the instance too, such as %s", u.Unit, strings.Replace(u.Unit, "@", "@name", 1))
	case name[1] != "" && u.Source != "":
		return fmt.Errorf("systemd_user unit %q is an instance of a template, so it can't have a source", u.Unit)
	case u.Source == "" && !u.Enabled() && !u.Started():
		return fmt.Errorf("systemd_user for %s does nothing: set source, enable or now", u.Unit)
	case strings.ContainsAny(u.Source, "\x00\r\n"):
		return fmt.Errorf("the systemd_user source of %s must be a single line", u.Unit)
	case strings.Contains(u.Source, "://"):
		return fmt.Errorf("the systemd_user source of %s must be a local file, not a URL", u.Unit)
	}
	return nil
}

var systemdUserKeys = map[string]bool{"unit": true, "source": true, "enable": true, "now": true}

// UnmarshalYAML decodes a systemd_user mapping and rejects any unknown keys.
func (u *SystemdUserUnit) UnmarshalYAML(value *yaml.Node) error {
	type raw SystemdUserUnit
	return decodeKnown(value, "systemd_user hook", systemdUserKeys, (*raw)(u))
}

// decodeKnown decodes a mapping into out and rejects keys that aren't in keys.
func decodeKnown[T any](value *yaml.Node, what string, keys map[string]bool, out *T) error {
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	var decoded T
	if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*out = decoded
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("%s must be a YAML mapping (line %d)", what, value.Line)
	}
	entries, err := FlattenMappingNode(value)
	if err != nil {
		return err
	}
	for i := 0; i+1 < len(entries); i += 2 {
		if key := entries[i]; !keys[key.Value] {
			return fmt.Errorf("unknown field %q in %s (line %d, column %d)", key.Value, what, key.Line, key.Column)
		}
	}
	if err := (&yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: entries}).Decode(&decoded); err != nil {
		return err
	}
	*out = decoded
	return nil
}
