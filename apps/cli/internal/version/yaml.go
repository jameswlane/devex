package version

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

func readMapping(root *os.Root, name string) (*yaml.Node, error) {
	data, err := root.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var doc yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
		doc.Kind = yaml.DocumentNode
		doc.Content = []*yaml.Node{mapping()}
		doc.HeadComment = strings.TrimSpace(string(data))
		return &doc, nil
	} else if err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected a single YAML document")
	}
	node := doc.Content[0]
	if node.ShortTag() == "!!null" {
		node.Kind, node.Tag, node.Value, node.Style = yaml.MappingNode, "!!map", "", 0
	}
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("expected a YAML mapping")
	}
	// Decode before expanding references. This validates duplicate keys,
	// circular aliases and the decoder's limit on alias expansion.
	if err := doc.Decode(new(any)); err != nil {
		return nil, err
	}
	if hasReferences(node) {
		doc.Content[0] = independentCopy(node)
	}
	return &doc, nil
}

func hasReferences(node *yaml.Node) bool {
	return node.Kind == yaml.AliasNode || node.ShortTag() == "!!merge" || slices.ContainsFunc(node.Content, hasReferences)
}

// An edit to an anchor must neither change nor invalidate its other uses.
func independentCopy(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		value := independentCopy(node.Alias)
		value.HeadComment, value.LineComment, value.FootComment = node.HeadComment, node.LineComment, node.FootComment
		return value
	}
	value := *node
	value.Anchor = ""
	value.Content = make([]*yaml.Node, len(node.Content))
	for i, child := range node.Content {
		value.Content[i] = independentCopy(child)
	}
	if value.Kind == yaml.MappingNode {
		flattenMerge(&value)
	}
	return &value
}

// Explicit keys win regardless of where the merge appears. For a sequence,
// fill missing keys from each source in order so the first value wins.
func flattenMerge(mapping *yaml.Node) {
	for i := 0; i < len(mapping.Content); i += 2 {
		if mapping.Content[i].ShortTag() != "!!merge" {
			continue
		}
		source := mapping.Content[i+1]
		mapping.Content = slices.Delete(mapping.Content, i, i+2)
		if source.Kind == yaml.SequenceNode {
			for _, item := range source.Content {
				inheritKeys(mapping, item)
			}
		} else {
			inheritKeys(mapping, source)
		}
		return
	}
}

func inheritKeys(mapping, source *yaml.Node) {
	for i := 0; i < len(source.Content); i += 2 {
		if keyIndex(mapping, source.Content[i].Value) < 0 {
			mapping.Content = append(mapping.Content, source.Content[i:i+2]...)
		}
	}
}

func keyIndex(parent *yaml.Node, name string) int {
	for i := 0; i < len(parent.Content); i += 2 {
		if parent.Content[i].Value == name {
			return i
		}
	}
	return -1
}

func appendKey(parent *yaml.Node, name string, value *yaml.Node) {
	key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
	parent.Content = append(parent.Content, key, value)
}

func parentOf(root *yaml.Node, path string, create bool) (*yaml.Node, string, error) {
	keys := strings.Split(path, ".")
	if slices.Contains(keys, "") {
		return nil, "", fmt.Errorf("invalid key path %q", path)
	}
	parent := root
	for _, key := range keys[:len(keys)-1] {
		i := keyIndex(parent, key)
		if i < 0 {
			if !create {
				return nil, "", nil
			}
			child := mapping()
			appendKey(parent, key, child)
			parent = child
			continue
		}
		parent = parent.Content[i+1]
		if parent.Kind != yaml.MappingNode {
			return nil, "", fmt.Errorf("%q is not a mapping", key)
		}
	}
	return parent, keys[len(keys)-1], nil
}

func (change MigrationChange) edit(root *yaml.Node, path string) error {
	create := change.Type == "add" || change.Type == "modify"
	parent, key, err := parentOf(root, path, create)
	if err != nil {
		return err
	}
	switch change.Type {
	case "add", "modify":
		return setKey(parent, key, change.NewValue)
	case "remove":
		if parent != nil {
			if i := keyIndex(parent, key); i >= 0 {
				parent.Content = slices.Delete(parent.Content, i, i+2)
			}
		}
	case "rename":
		target, ok := change.NewValue.(string)
		if !ok || strings.TrimSpace(target) == "" {
			return errors.New("rename requires a non-empty string new_value")
		}
		if parent != nil {
			return renameKey(root, parent, key, path, target)
		}
	default:
		return fmt.Errorf("unknown change type: %s", change.Type)
	}
	return nil
}

func setKey(parent *yaml.Node, key string, data any) error {
	value := new(yaml.Node)
	if err := value.Encode(data); err != nil {
		return err
	}
	i := keyIndex(parent, key)
	if i < 0 {
		appendKey(parent, key, value)
		return nil
	}
	old := parent.Content[i+1]
	value.HeadComment, value.LineComment, value.FootComment = old.HeadComment, old.LineComment, old.FootComment
	value.Anchor = old.Anchor
	*old = *value
	return nil
}

func renameKey(root, parent *yaml.Node, key, path, target string) error {
	i := keyIndex(parent, key)
	if i < 0 {
		return nil
	}
	if strings.HasPrefix(target, path+".") {
		return errors.New("cannot rename a key into itself")
	}
	dest, name, err := parentOf(root, target, true)
	if err != nil {
		return err
	}
	if keyIndex(dest, name) >= 0 {
		return fmt.Errorf("key %q already exists", target)
	}
	parent.Content[i].Value = name
	if dest != parent {
		dest.Content = append(dest.Content, parent.Content[i:i+2]...)
		parent.Content = slices.Delete(parent.Content, i, i+2)
	}
	return nil
}
