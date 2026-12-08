package channels

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// MarshalYAML writes the stack as the `stack:` config reads it: role
// entries sorted by role, then `default`.
func (s Stack) MarshalYAML() (any, error) {
	return s.node(), nil
}

func (s Stack) node() *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode}
	roles := make([]string, 0, len(s.Roles))
	for role := range s.Roles {
		roles = append(roles, role)
	}
	slices.Sort(roles)
	for _, role := range roles {
		node.Content = append(node.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: role},
			&yaml.Node{Kind: yaml.ScalarNode, Value: s.Roles[role]})
	}
	if len(s.Default) > 0 {
		list := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
		for _, selector := range s.Default {
			list.Content = append(list.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: selector})
		}
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: stackDefaultKey}, list)
	}
	return node
}

// UserConfigPath returns the user config.yaml that holds `channels:` and
// `stack:`.
func UserConfigPath(homeDir string) string {
	return filepath.Join(devexpaths.ForHome(homeDir).Config, "config.yaml")
}

// SaveStack validates stack and writes it as the `stack:` section of the
// user config.yaml under homeDir, keeping every other key in that file.
func SaveStack(homeDir string, stack Stack) error {
	if err := stack.Validate(); err != nil {
		return err
	}
	path := UserConfigPath(homeDir)
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	data, err := os.ReadFile(path) // #nosec G304 -- the user's own config file
	switch {
	case err == nil && len(data) > 0:
		var existing yaml.Node
		if err := yaml.Unmarshal(data, &existing); err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		if existing.Kind == yaml.DocumentNode && len(existing.Content) == 1 && existing.Content[0].Kind == yaml.MappingNode {
			doc = &existing
		} else if existing.Kind != 0 {
			return fmt.Errorf("read %s: the file is not a YAML mapping", path)
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("read %s: %w", path, err)
	}

	stackNode := stack.node()
	root := doc.Content[0]
	replaced := false
	for i := 0; i+1 < len(root.Content); i += 2 {
		// Viper reads config keys case-insensitively, so `Stack:` is this key too.
		if strings.EqualFold(root.Content[i].Value, "stack") {
			root.Content[i+1] = stackNode
			replaced = true
			break
		}
	}
	if !replaced {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "stack"}, stackNode)
	}

	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o600)
}
