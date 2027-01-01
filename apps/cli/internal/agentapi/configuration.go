package agentapi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"reflect"
	"slices"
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
	entries, present, errs := listedEntries(settings)
	if !present {
		return nil, settings, false, nil
	}
	if len(errs) > 0 {
		return nil, settings, true, errs[0]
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
	resolved, _, err := resolveAppsByName(merged, requested, readApplicationsList)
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
// reports whether there is one. Every decodable entry (including definitions
// that fail app.Validate) is returned so validation can check all entries even
// when an earlier entry is malformed. The errors are in list order: validation
// reports them all, and an install stops on the first.
func listedEntries(settings config.CrossPlatformSettings) ([]listedEntry, bool, []error) {
	if !viper.IsSet("applications") {
		return nil, false, nil
	}
	listNode, fromFile, err := applicationsListNode(config.ApplicationsList())
	if err != nil {
		return nil, true, []error{err}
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
			return nil, true, []error{ConfigError(fmt.Errorf("applications must be a list: %w", stripSyntheticPosition(err, fromFile)))}
		}
		itemNodes = make([]*yaml.Node, len(nodes))
		for i := range nodes {
			itemNodes[i] = &nodes[i]
		}
	}
	var errs []error
	recordErr := func(err error) { errs = append(errs, err) }
	entries := make([]listedEntry, 0, len(itemNodes))
	userConfigDir := settings.GetUserConfigDir()
	for _, node := range itemNodes {
		node = derefYAMLNode(node)
		if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
			entries = append(entries, listedEntry{name: node.Value})
			continue
		}
		if node.Kind != yaml.MappingNode {
			recordErr(ConfigError(errors.New("applications entries must be app names or definitions")))
			continue
		}
		var app types.CrossPlatformApp
		if err := node.Decode(&app); err != nil {
			recordErr(ConfigError(fmt.Errorf("invalid application definition: %w", stripSyntheticPosition(err, fromFile))))
			continue
		}
		// This list is part of the user's configuration.
		app.SetAptKeyFileRoot(userConfigDir)
		validate := app.Validate
		if !app.IsSupported() && len(config.PlatformWarnings(app)) > 0 {
			validate = func() error {
				if slices.ContainsFunc(app.Install, func(opt types.InstallOption) bool { return strings.TrimSpace(opt.Provider) == "" }) {
					return errors.New("every install option needs a provider")
				}
				return app.ValidateDefinition()
			}
		}
		if err := validate(); err != nil {
			category := "invalid_config"
			if app.Name != "" && !app.IsSupported() {
				category = "unsupported_platform"
			}
			recordErr(showable(category, fmt.Errorf("invalid application %q: %w", app.Name, err)))
		}
		for i, opt := range app.Install {
			for _, problem := range opt.PluginCommandErrors() {
				recordErr(ConfigError(fmt.Errorf("invalid application %q: install[%d].%s: %w", app.Name, i, problem.Field, problem.Err)))
			}
		}
		entries = append(entries, listedEntry{definition: &app})
	}
	return entries, true, errs
}

// applicationsListNode returns Viper's re-encoded YAML node for the
// applications list so Viper remains authoritative for all decoded values.
// When the CLI config file can be read as YAML and its applications node has
// the same shape and values, Line and Column numbers are copied from the file
// nodes onto Viper's nodes and fromFile is true.
func applicationsListNode(raw any) (*yaml.Node, bool, error) {
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, false, fmt.Errorf("invalid applications: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, false, ConfigError(fmt.Errorf("applications must be a list: %w", err))
	}
	if len(doc.Content) == 0 {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}, false, nil
	}
	viperNode := derefYAMLNode(doc.Content[0])
	fromFile := copyPositionsFromConfigFile(viperNode)
	return viperNode, fromFile, nil
}

type nodePosition struct {
	target *yaml.Node
	line   int
	column int
}

const maxYAMLPositionDepth = 64

// copyPositionsFromConfigFile parses viper.ConfigFileUsed() as YAML and copies
// real Line and Column positions onto viperNode when the entire applications
// list matches in shape and decoded values.
func copyPositionsFromConfigFile(viperNode *yaml.Node) bool {
	fileNode, ok := sectionNodeFromConfigFile("applications")
	if !ok {
		return false
	}
	var plan []nodePosition
	if !collectMatchingPositions(viperNode, fileNode, &plan, 0) {
		return false
	}
	for _, pos := range plan {
		pos.target.Line = pos.line
		pos.target.Column = pos.column
	}
	return true
}

func sectionNodeFromConfigFile(key string) (*yaml.Node, bool) {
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
	entries, err := types.FlattenMappingNode(root)
	if err != nil {
		return nil, false
	}
	var section *yaml.Node
	for i := 0; i+1 < len(entries); i += 2 {
		if strings.EqualFold(entries[i].Value, key) {
			if section != nil {
				return nil, false
			}
			section = derefYAMLNode(entries[i+1])
		}
	}
	return section, section != nil
}

func collectMatchingPositions(viperNode, fileNode *yaml.Node, plan *[]nodePosition, depth int) bool {
	if depth > maxYAMLPositionDepth {
		return false
	}
	viperNode = derefYAMLNode(viperNode)
	fileNode = derefYAMLNode(fileNode)
	if viperNode == nil || fileNode == nil {
		return viperNode == nil && fileNode == nil
	}
	if viperNode.Kind != fileNode.Kind {
		return false
	}
	*plan = append(*plan, nodePosition{target: viperNode, line: fileNode.Line, column: fileNode.Column})
	switch viperNode.Kind {
	case yaml.MappingNode:
		return collectMappingPositions(viperNode, fileNode, plan, depth+1)
	case yaml.SequenceNode:
		if len(viperNode.Content) != len(fileNode.Content) {
			return false
		}
		for i := range viperNode.Content {
			if !collectMatchingPositions(viperNode.Content[i], fileNode.Content[i], plan, depth+1) {
				return false
			}
		}
		return true
	case yaml.ScalarNode:
		var viperVal, fileVal any
		if err := viperNode.Decode(&viperVal); err != nil {
			return false
		}
		if err := fileNode.Decode(&fileVal); err != nil {
			return false
		}
		return reflect.DeepEqual(viperVal, fileVal)
	default:
		return false
	}
}

func collectMappingPositions(viperNode, fileNode *yaml.Node, plan *[]nodePosition, depth int) bool {
	fileEntries, err := types.FlattenMappingNode(fileNode)
	if err != nil {
		return false
	}
	if len(viperNode.Content) != len(fileEntries) {
		return false
	}
	// Viper lower-cases keys, but not the names of aliases
	// (config.ApplicationsList).
	find := func(key string) int {
		found := -1
		for i := 0; i+1 < len(fileEntries); i += 2 {
			if fileEntries[i].Value == key {
				return i
			}
			if strings.ToLower(fileEntries[i].Value) == key {
				found = i
			}
		}
		return found
	}
	for i := 0; i+1 < len(viperNode.Content); i += 2 {
		vKey, vVal := viperNode.Content[i], viperNode.Content[i+1]
		at := find(vKey.Value)
		if at < 0 {
			return false
		}
		*plan = append(*plan, nodePosition{target: vKey, line: fileEntries[at].Line, column: fileEntries[at].Column})
		if !collectMatchingPositions(vVal, fileEntries[at+1], plan, depth) {
			return false
		}
	}
	return true
}

func derefYAMLNode(node *yaml.Node) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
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
