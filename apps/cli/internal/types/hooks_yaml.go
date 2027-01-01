package types

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

var hooksKeys = map[string]bool{
	"pre_install":  true,
	"post_install": true,
}

type rawHooks struct {
	PreInstall  []InstallCommand `yaml:"pre_install,omitempty"`
	PostInstall []InstallCommand `yaml:"post_install,omitempty"`
}

// UnmarshalYAML decodes a Hooks mapping and rejects any unknown keys.
func (h *Hooks) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*h = Hooks{}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("hooks must be a YAML mapping (line %d)", value.Line)
	}

	entries, err := FlattenMappingNode(value)
	if err != nil {
		return err
	}

	baseNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i+1 < len(entries); i += 2 {
		keyNode, valNode := entries[i], entries[i+1]
		if !hooksKeys[keyNode.Value] {
			return fmt.Errorf("unknown field %q in hooks (line %d, column %d)", keyNode.Value, keyNode.Line, keyNode.Column)
		}
		baseNode.Content = append(baseNode.Content, keyNode, valNode)
	}

	var raw rawHooks
	if err := baseNode.Decode(&raw); err != nil {
		return err
	}
	*h = Hooks(raw)
	return nil
}

var installCommandKeys = map[string]bool{
	"shell_init": true,
	"path":       true,
	"alias":      true,
	"scope":      true,
	"shell":      true,
	"copy":       true,
	"sleep":      true,
}

type rawInstallCommand struct {
	ShellInit map[string]string `yaml:"shell_init,omitempty"`
	Path      []string          `yaml:"path,omitempty"`
	Alias     map[string]string `yaml:"alias,omitempty"`
	Scope     string            `yaml:"scope,omitempty"`
	Shell     string            `yaml:"shell,omitempty"`
	Copy      *CopyCommand      `yaml:"copy,omitempty"`
	Sleep     int               `yaml:"sleep,omitempty"`
}

// UnmarshalYAML decodes an InstallCommand mapping and rejects any unknown or
// removed hook keys.
func (command *InstallCommand) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*command = InstallCommand{}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("install hook must be a YAML mapping (line %d)", value.Line)
	}

	entries, err := FlattenMappingNode(value)
	if err != nil {
		return err
	}

	baseNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i+1 < len(entries); i += 2 {
		keyNode, valNode := entries[i], entries[i+1]
		key := keyNode.Value
		if !installCommandKeys[key] {
			switch key {
			case "command":
				return fmt.Errorf("unknown field %q in install hook (line %d, column %d): use \"shell\" instead", key, keyNode.Line, keyNode.Column)
			case "update_shell_config":
				return fmt.Errorf("unknown field %q in install hook (line %d, column %d): use \"shell_init\" or \"path\" instead", key, keyNode.Line, keyNode.Column)
			default:
				return fmt.Errorf("unknown field %q in install hook (line %d, column %d)", key, keyNode.Line, keyNode.Column)
			}
		}
		baseNode.Content = append(baseNode.Content, keyNode, valNode)
	}

	var raw rawInstallCommand
	if err := baseNode.Decode(&raw); err != nil {
		return err
	}
	*command = InstallCommand(raw)
	return nil
}

var copyCommandKeys = map[string]bool{
	"source":      true,
	"destination": true,
}

type rawCopyCommand struct {
	Source      string `yaml:"source"`
	Destination string `yaml:"destination"`
}

// UnmarshalYAML decodes a CopyCommand mapping and rejects any unknown keys.
func (c *CopyCommand) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value.Kind == yaml.ScalarNode && value.Tag == "!!null" {
		*c = CopyCommand{}
		return nil
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("copy hook must be a YAML mapping (line %d)", value.Line)
	}

	entries, err := FlattenMappingNode(value)
	if err != nil {
		return err
	}

	baseNode := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for i := 0; i+1 < len(entries); i += 2 {
		keyNode, valNode := entries[i], entries[i+1]
		if !copyCommandKeys[keyNode.Value] {
			return fmt.Errorf("unknown field %q in copy hook (line %d, column %d)", keyNode.Value, keyNode.Line, keyNode.Column)
		}
		baseNode.Content = append(baseNode.Content, keyNode, valNode)
	}

	var raw rawCopyCommand
	if err := baseNode.Decode(&raw); err != nil {
		return err
	}
	*c = CopyCommand(raw)
	return nil
}
