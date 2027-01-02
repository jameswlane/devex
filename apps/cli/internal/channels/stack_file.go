package channels

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/filelock"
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
		setStack(root, stack)
		return nil
	}, replaceConfig)
}

// ActiveConfigPath is the config file that the next run reads.
func ActiveConfigPath(homeDir string) string {
	if path := viper.ConfigFileUsed(); path != "" {
		return path
	}
	return UserConfigPath(homeDir)
}

// ChoicesPath returns the file to save `channels:` and `stack:` choices in, and
// whether the next run reads them there. That is the config file in use. DevEx
// writes only YAML, so for another format it is the user config.yaml, which a
// run with that file doesn't read.
func ChoicesPath(homeDir string) (path string, readNext bool) {
	path = ActiveConfigPath(homeDir)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml":
		return path, true
	}
	return UserConfigPath(homeDir), false
}

// SaveChoices writes stack, unless it is nil, and the selected channel of each
// app to the config file at path, in one step.
func SaveChoices(homeDir, path string, stack *Stack, apps []types.CrossPlatformApp, update ChoiceUpdate) error {
	if stack == nil && len(apps) == 0 && len(update.Conflicts) == 0 && len(update.Backends) == 0 {
		return nil
	}
	release, err := version.LockConfiguration(devexpaths.ForHome(homeDir).Config, time.Minute)
	if err != nil {
		return err
	}
	defer release()
	return editConfig(path, func(root *yaml.Node) error {
		if err := update.addConflicts(root); err != nil {
			return err
		}
		if stack != nil {
			if err := validateStackChanges(root, *stack); err != nil {
				return err
			}
			setStack(root, *stack)
		}
		if len(update.Backends) > 0 {
			if err := setForApps(root, path, BackendKey, update.Backends, func(app types.CrossPlatformApp) string { return app.Backend }); err != nil {
				return err
			}
		}
		if len(apps) == 0 {
			return nil
		}
		return setChannels(root, path, apps)
	}, update.commit(homeDir, path))
}

// A saved role may refer to a plugin absent from this machine's index.
// Compare with the locked file, since the wizard updates Viper as it goes.
func validateStackChanges(root *yaml.Node, stack Stack) error {
	var raw any
	if node := configSection(root, "stack"); node.Kind != 0 {
		if err := node.Decode(&raw); err != nil {
			return err
		}
	}
	old, err := ParseStack(raw)
	if err != nil {
		return err
	}
	stack.Roles = maps.Clone(stack.Roles)
	maps.DeleteFunc(stack.Roles, func(role, provider string) bool { return old.Roles[role] == provider })
	return stack.Validate()
}

func setStack(root *yaml.Node, stack Stack) {
	*configSection(root, "stack") = *stack.node()
}

func setChannels(root *yaml.Node, path string, apps []types.CrossPlatformApp) error {
	for _, app := range apps {
		if method := app.SelectedOption().Provider; !CanSaveChannel(method) {
			return fmt.Errorf("channels.%s: unknown provider %q", app.Name, method)
		}
	}
	return setForApps(root, path, "channels", apps, types.CrossPlatformApp.SelectedChannel)
}

// setForApps saves one value for each application in a section of the file.
func setForApps(root *yaml.Node, path, section string, apps []types.CrossPlatformApp, value func(types.CrossPlatformApp) string) error {
	entries := configSection(root, section)
	if entries.Kind == 0 || entries.ShortTag() == "!!null" {
		entries.Kind, entries.Tag, entries.Value = yaml.MappingNode, "!!map", ""
		// A block mapping has no scalar line on which to emit the old comment.
		if entries.LineComment != "" {
			entries.HeadComment = strings.TrimSpace(entries.HeadComment + "\n" + entries.LineComment)
			entries.LineComment = ""
		}
	}
	if entries.Kind != yaml.MappingNode {
		return fmt.Errorf("%s in %s must be a YAML mapping", section, path)
	}
	for _, app := range apps {
		chosen := value(app)
		if chosen == "" || (section == BackendKey && !slices.Contains(types.DockerBackends, chosen)) {
			return fmt.Errorf("invalid choice %q for %s.%s", chosen, section, app.Name)
		}
		// Match the command that lookupAppChannel sees before resolution.
		app.SelectedOptionID = ""
		setChannel(root, entries, app, chosen)
	}
	return nil
}

// setChannel updates every spelling of the app that lookupAppChannel accepts,
// so none of them overrides the choice, and adds its name when there is none.
func setChannel(root, entries *yaml.Node, app types.CrossPlatformApp, channel string) {
	spellings := appChannelKeys(app)
	found := false
	for i := 0; i+1 < len(entries.Content); i += 2 {
		if slices.Contains(spellings, normalizeAppKey(entries.Content[i].Value)) {
			value := entries.Content[i+1]
			expandAliases(root, value)
			value.Kind, value.Tag, value.Value = yaml.ScalarNode, "!!str", channel
			value.Content, value.Alias = nil, nil
			found = true
		}
	}
	if !found {
		entries.Content = append(entries.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: app.Name},
			&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: channel})
	}
}

// expandAliases gives every alias of target its own copy, so that changing
// target changes nothing else in the file.
func expandAliases(node, target *yaml.Node) {
	if target.Anchor == "" {
		return
	}
	replaceAliases(node, target)
	target.Anchor = ""
}

func replaceAliases(node, target *yaml.Node) {
	for i, child := range node.Content {
		if child.Kind == yaml.AliasNode && child.Alias == target {
			node.Content[i] = copyNode(target)
			continue
		}
		replaceAliases(child, target)
	}
}

// configSection returns the value of a top-level key, which it adds if needed.
// A value that comes from an alias or a merge key is copied first: changing the
// anchor would change other sections, and a new key would hide its entries.
func configSection(root *yaml.Node, name string) *yaml.Node {
	for i := 0; i+1 < len(root.Content); i += 2 {
		// Viper reads config keys case-insensitively, so `Stack:` is this key too.
		if strings.EqualFold(root.Content[i].Value, name) {
			if value := root.Content[i+1]; value.Kind == yaml.AliasNode {
				root.Content[i+1] = copyNode(value.Alias)
			}
			expandAliases(root, root.Content[i+1])
			return root.Content[i+1]
		}
	}
	value := new(yaml.Node)
	if merged := mergedSection(root, name); merged != nil {
		value = copyNode(merged)
	}
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, value)
	return value
}

// mergedSection finds the value that `<<` gives a mapping for name.
func mergedSection(mapping *yaml.Node, name string) *yaml.Node {
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value != "<<" {
			continue
		}
		sources := []*yaml.Node{mapping.Content[i+1]}
		if sources[0].Kind == yaml.SequenceNode {
			sources = sources[0].Content
		}
		for _, source := range sources {
			if value := sectionIn(resolveAlias(source), name); value != nil {
				return value
			}
		}
	}
	return nil
}

func sectionIn(mapping *yaml.Node, name string) *yaml.Node {
	if mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if strings.EqualFold(mapping.Content[i].Value, name) {
			return resolveAlias(mapping.Content[i+1])
		}
	}
	return mergedSection(mapping, name)
}

func resolveAlias(node *yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

func copyNode(node *yaml.Node) *yaml.Node {
	clone := *node
	clone.Anchor = ""
	clone.Content = make([]*yaml.Node, len(node.Content))
	for i, child := range node.Content {
		clone.Content[i] = copyNode(child)
	}
	return &clone
}

// editConfig changes the config file at path, which it replaces in one step. It
// doesn't take the configuration lock: init already holds it while it saves the
// stack of a profile.
func editConfig(path string, edit func(*yaml.Node) error, commit func(string, []byte) error) error {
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
	out, err := encodeConfig(doc)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return commit(target, out)
}

func encodeConfig(doc *yaml.Node) ([]byte, error) {
	// The usual two spaces; the default of four would re-indent the whole file.
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := errors.Join(encoder.Encode(doc), encoder.Close()); err != nil {
		return nil, err
	}
	var check map[string]any
	return out.Bytes(), yaml.Unmarshal(out.Bytes(), &check)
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
	if err := homeowner.MkdirAll(dir, 0o750); err != nil {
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
	return filelock.RetryTransient(func() error { return os.Rename(tmp.Name(), path) })
}

// keepOwner gives tmp the owner of the file it replaces, or a new file the user
// who ran sudo. Otherwise it would belong to root wherever --config or a link
// leads.
func keepOwner(tmp *os.File, existing os.FileInfo) error {
	if existing == nil {
		// Like homeowner.MkdirAll: HandBack reports ownership problems.
		_ = homeowner.Own(tmp)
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
