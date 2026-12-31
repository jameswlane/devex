package agentapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// configuredApplications resolves the config read by initializeConfig after Cobra
// parses flags. Inline definitions override bundled definitions by name.
func ConfiguredApplications(ctx context.Context, settings config.CrossPlatformSettings) ([]types.CrossPlatformApp, config.CrossPlatformSettings, bool, error) {
	entries, present, err := listedEntries()
	if err != nil || !present {
		return nil, settings, present, err
	}
	known := settings.GetAllApps()
	requested := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.definition == nil {
			requested = append(requested, entry.name)
			continue
		}
		app := *entry.definition
		replaced := false
		for i := range known {
			if normalizeInstallLookup(known[i].Name) == normalizeInstallLookup(app.Name) {
				known[i] = app
				replaced = true
			}
		}
		if !replaced {
			known = append(known, app)
		}
		requested = append(requested, app.Name)
	}
	// Flatten a copy so every selection path uses the same merged lookup, without
	// mutating the caller's settings slices.
	merged := config.CrossPlatformSettings{Terminal: config.TerminalApplicationsConfig{Utilities: known}}
	resolved, err := ResolveAppsByName(merged, requested)
	if err != nil {
		return nil, settings, true, err
	}
	// Keep runtime and non-application settings for the installers.
	settings.ApplicationOverrides = known
	if err := config.RequireValidConfig(ctx, settings); err != nil {
		return nil, settings, true, ConfigError(err)
	}
	return resolved, settings, true, nil
}

// listedEntry is one entry of the applications list: a definition, or the name
// of a known application.
type listedEntry struct {
	name       string
	definition *types.CrossPlatformApp
}

// syntheticYAMLPosition marks nodes synthesized from Viper's in-memory value so
// decoder errors can have their synthetic positions removed without stripping
// user text or disabling positive-line checks in type decoders.
const syntheticYAMLPosition = math.MaxInt32

// listedEntries decodes the applications list of the CLI config file, and
// reports whether there is one.
func listedEntries() ([]listedEntry, bool, error) {
	if !viper.IsSet("applications") {
		return nil, false, nil
	}
	listNode, fromFile, err := applicationsListNode(viper.Get("applications"))
	if err != nil {
		return nil, true, err
	}
	if !fromFile {
		markSyntheticPositions(listNode, map[*yaml.Node]bool{})
	}
	var itemNodes []*yaml.Node
	if listNode.Kind == yaml.SequenceNode {
		itemNodes = listNode.Content
	} else {
		var nodes []yaml.Node
		if err := listNode.Decode(&nodes); err != nil {
			return nil, true, ConfigError(fmt.Errorf("applications must be a list: %w", stripSyntheticPosition(err, fromFile)))
		}
		itemNodes = make([]*yaml.Node, len(nodes))
		for i := range nodes {
			itemNodes[i] = &nodes[i]
		}
	}
	entries := make([]listedEntry, 0, len(itemNodes))
	for _, node := range itemNodes {
		node = derefYAMLNode(node)
		if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
			entries = append(entries, listedEntry{name: node.Value})
			continue
		}
		if node.Kind != yaml.MappingNode {
			return nil, true, ConfigError(errors.New("applications entries must be app names or definitions"))
		}
		var app types.CrossPlatformApp
		if err := node.Decode(&app); err != nil {
			return nil, true, ConfigError(fmt.Errorf("invalid application definition: %w", stripSyntheticPosition(err, fromFile)))
		}
		if err := app.Validate(); err != nil {
			category := "invalid_config"
			if app.Name != "" && !app.IsSupported() {
				category = "unsupported_platform"
			}
			return nil, true, showable(category, fmt.Errorf("invalid application %q: %w", app.Name, err))
		}
		entries = append(entries, listedEntry{definition: &app})
	}
	return entries, true, nil
}

// applicationsListNode returns the YAML node for the applications list: from
// the CLI config file itself when it can be read as YAML and matches Viper's
// value (preserving real line and column numbers), or else re-encoded from
// Viper's value with fromFile == false so callers omit positions.
func applicationsListNode(raw any) (*yaml.Node, bool, error) {
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, false, fmt.Errorf("invalid applications: %w", err)
	}
	if node, ok := applicationsNodeFromConfigFile(data); ok {
		return node, true, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, ConfigError(fmt.Errorf("applications must be a list: %w", err))
	}
	if len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, false, nil
	}
	return derefYAMLNode(doc.Content[0]), false, nil
}

// applicationsNodeFromConfigFile parses viper.ConfigFileUsed() as YAML and
// returns its applications node when its decoded value equals viperYAML.
func applicationsNodeFromConfigFile(viperYAML []byte) (*yaml.Node, bool) {
	file := viper.ConfigFileUsed()
	if file == "" {
		return nil, false
	}
	switch strings.ToLower(filepath.Ext(file)) {
	case ".yaml", ".yml", ".json", "":
	default:
		return nil, false
	}
	fileData, err := configoverlay.ReadFile(file)
	if err != nil {
		return nil, false
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(fileData, &doc); err != nil || len(doc.Content) == 0 {
		return nil, false
	}
	root := derefYAMLNode(doc.Content[0])
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, false
	}
	lowerMappingKeys(root, map[*yaml.Node]bool{})
	entries, err := types.FlattenMappingNode(root)
	if err != nil {
		return nil, false
	}
	var appsNode *yaml.Node
	for i := 0; i+1 < len(entries); i += 2 {
		if entries[i].Value == "applications" {
			appsNode = derefYAMLNode(entries[i+1])
			break
		}
	}
	if appsNode == nil {
		return nil, false
	}
	var fileVal, viperVal any
	if err := appsNode.Decode(&fileVal); err != nil {
		return nil, false
	}
	if err := yaml.Unmarshal(viperYAML, &viperVal); err != nil {
		return nil, false
	}
	if !reflect.DeepEqual(fileVal, viperVal) {
		return nil, false
	}
	return appsNode, true
}

func derefYAMLNode(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// lowerMappingKeys lowercases every mapping key below node, matching Viper's
// case-insensitive config loading without altering node line or column numbers.
func lowerMappingKeys(node *yaml.Node, visited map[*yaml.Node]bool) {
	if node == nil || visited[node] {
		return
	}
	visited[node] = true
	if node.Kind == yaml.AliasNode && node.Alias != nil {
		lowerMappingKeys(node.Alias, visited)
		return
	}
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			child.Value = strings.ToLower(child.Value)
		}
		lowerMappingKeys(child, visited)
	}
}

func markSyntheticPositions(node *yaml.Node, visited map[*yaml.Node]bool) {
	if node == nil || visited[node] {
		return
	}
	visited[node] = true
	node.Line = syntheticYAMLPosition
	node.Column = syntheticYAMLPosition
	if node.Alias != nil {
		markSyntheticPositions(node.Alias, visited)
	}
	for _, child := range node.Content {
		markSyntheticPositions(child, visited)
	}
}

func stripSyntheticPosition(err error, fromFile bool) error {
	if err == nil || fromFile {
		return err
	}
	pos := strconv.Itoa(syntheticYAMLPosition)
	var typeErr *yaml.TypeError
	if errors.As(err, &typeErr) && err.Error() == typeErr.Error() {
		cleaned := make([]string, len(typeErr.Errors))
		for i, item := range typeErr.Errors {
			cleaned[i] = stripSyntheticText(item, pos)
		}
		return &yaml.TypeError{Errors: cleaned}
	}
	return errors.New(stripSyntheticText(err.Error(), pos))
}

func stripSyntheticText(message, pos string) string {
	message = strings.ReplaceAll(message, fmt.Sprintf(" (line %s, column %s)", pos, pos), "")
	message = strings.ReplaceAll(message, fmt.Sprintf(" (line %s)", pos), "")
	message = strings.ReplaceAll(message, fmt.Sprintf("line %s: ", pos), "")
	message = strings.ReplaceAll(message, fmt.Sprintf(" at line %s", pos), "")
	return message
}
