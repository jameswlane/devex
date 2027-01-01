package channels

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/version"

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
	return editConfig(UserConfigPath(homeDir), func(root *yaml.Node) error {
		*configValue(root, "stack") = *stack.node()
		return nil
	})
}

// ActiveConfigPath is where the next run will look for channel preferences.
func ActiveConfigPath(homeDir string) string {
	if path := viper.ConfigFileUsed(); path != "" {
		return path
	}
	return UserConfigPath(homeDir)
}

// SaveChannels records the selected channels of apps in the confirmed plan.
func SaveChannels(homeDir, path string, apps []types.CrossPlatformApp) error {
	if len(apps) == 0 {
		return nil
	}
	release, err := version.LockConfiguration(devexpaths.ForHome(homeDir).Config, time.Minute)
	if err != nil {
		return err
	}
	defer release()
	return editConfig(path, func(root *yaml.Node) error {
		entries := configValue(root, "channels")
		if entries.Kind == 0 || entries.ShortTag() == "!!null" {
			entries.Kind, entries.Tag, entries.Value = yaml.MappingNode, "!!map", ""
			// A block mapping has no scalar line on which to emit the old comment.
			if entries.LineComment != "" {
				entries.HeadComment = strings.TrimSpace(entries.HeadComment + "\n" + entries.LineComment)
				entries.LineComment = ""
			}
		}
		if entries.Kind != yaml.MappingNode {
			return fmt.Errorf("channels in %s must be a YAML mapping", path)
		}
		for _, app := range apps {
			ch := app.SelectedChannel()
			// Match the command that lookupAppChannel sees before resolution.
			app.SelectedOptionID = ""
			value := configValue(entries, app.Name, appChannelKeys(app)...)
			value.Kind, value.Tag, value.Value = yaml.ScalarNode, "!!str", ch
			value.Content, value.Alias = nil, nil
		}
		return nil
	})
}

func configValue(root *yaml.Node, name string, aliases ...string) *yaml.Node {
	for i := 0; i+1 < len(root.Content); i += 2 {
		key := root.Content[i].Value
		if strings.EqualFold(key, name) || slices.Contains(aliases, normalizeAppKey(key)) {
			return root.Content[i+1]
		}
	}
	value := new(yaml.Node)
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, value)
	return value
}

// init already holds the configuration lock while saving a profile stack.
func editConfig(path string, edit func(*yaml.Node) error) error {
	target, err := configTarget(path)
	if err != nil {
		return err
	}
	doc, err := readConfigDocument(target)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if err := edit(doc.Content[0]); err != nil {
		return err
	}
	// The usual two spaces; the default of four would re-indent the whole file.
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := errors.Join(encoder.Encode(doc), encoder.Close()); err != nil {
		return err
	}
	var check map[string]any
	if err := yaml.Unmarshal(out.Bytes(), &check); err != nil {
		return fmt.Errorf("validate %s: %w", path, err)
	}
	return replaceConfig(target, out.Bytes())
}

// Follow the last component too, including a link to a new file.
func configTarget(path string) (string, error) {
	for range 40 {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			if !info.Mode().IsRegular() {
				return "", fmt.Errorf("%s is not a regular file", path)
			}
			return path, nil
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		path = target
	}
	return "", fmt.Errorf("too many symlinks resolving %s", path)
}

func readConfigDocument(path string) (*yaml.Node, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- the user's own config file
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var doc yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&doc); errors.Is(err, io.EOF) {
		root := &yaml.Node{Kind: yaml.MappingNode, HeadComment: strings.TrimSpace(string(data))}
		return &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}, nil
	} else if err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("the file is not a YAML mapping")
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected a single YAML document")
	}
	return &doc, nil
}

func replaceConfig(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	existing, err := os.Stat(path)
	if err == nil {
		mode = existing.Mode().Perm()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err := errors.Join(err, keepOwner(tmp, existing), tmp.Chmod(mode), tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// keepOwner gives tmp the owner of the file it replaces. Under sudo, the new
// file would otherwise belong to root wherever --config or a link leads.
func keepOwner(tmp *os.File, existing os.FileInfo) error {
	if existing == nil {
		return nil
	}
	created, err := tmp.Stat()
	if err != nil {
		return err
	}
	uid, gid, ok := configOwner(existing)
	newUID, newGID, _ := configOwner(created)
	if !ok || uid == newUID && gid == newGID {
		return nil
	}
	return chownConfig(tmp, uid, gid)
}

// Both are replaced in tests, which don't run as root.
var (
	configOwner = homeowner.Owner
	chownConfig = (*os.File).Chown
)
