package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"go.yaml.in/yaml/v4"
)

const terminalCommand = "terminal"

var terminalInfo = sdk.PluginCommand{
	Name:        terminalCommand,
	Description: "Merge settings into Windows Terminal",
	Usage:       "terminal [--apply] [--dry-run] [--config FILE] [--restore RECORD]",
	Flags: map[string]string{
		"apply":   "Apply the terminal: section of system/windows/config.yaml",
		"dry-run": "Show the planned changes without making them",
		"config":  "Read the terminal: section from this YAML file",
		"restore": "Undo the changes recorded in this file",
	},
}

// TerminalConfig is the `terminal:` section of system/windows/config.yaml. The
// keys inside an entry are Windows Terminal's own.
type TerminalConfig struct {
	// Defaults is merged into profiles.defaults.
	Defaults map[string]any `yaml:"defaults"`
	// Profiles are merged into the profiles with the same guid or name, or added.
	Profiles []map[string]any `yaml:"profiles"`
	// Schemes are merged into the color schemes with the same name, or added.
	Schemes []map[string]any `yaml:"schemes"`
}

// The keys and the kinds of value they take are from Windows Terminal's
// published settings schema (doc/cascadia/profiles.schema.json). Windows Terminal
// ignores a key it does not know, so a typo would silently do nothing.
var (
	terminalAppearanceKeys = keysByKind(map[string][]string{
		"number": {
			"backgroundImageOpacity", "opacity",
		},
		"text": {
			"adjustIndistinguishableColors", "backgroundImageAlignment", "backgroundImageStretchMode", "cursorShape",
			"experimental.pixelShaderImagePath", "experimental.pixelShaderPath", "intenseTextStyle",
		},
		"text, keys": {
			"colorScheme",
		},
		"text, null": {
			"background", "backgroundImage", "cursorColor", "foreground", "selectionBackground",
		},
		"true or false": {
			"experimental.retroTerminalEffect", "useAcrylic",
		},
		"whole number, null": {
			"cursorHeight",
		},
	})
	terminalProfileKeys = withKeys(terminalAppearanceKeys, keysByKind(map[string][]string{
		"keys": {
			"environment",
		},
		"keys, null": {
			"font", "unfocusedAppearance",
		},
		"number": {
			"acrylicOpacity", "fontSize",
		},
		"text": {
			"antialiasingMode", "commandline", "connectionType", "dragDropDelimiter", "fontFace", "guid", "name",
			"pathTranslationStyle", "scrollbarState", "source",
		},
		"text, list, null": {
			"bellSound",
		},
		"text, null": {
			"answerbackMessage", "icon", "startingDirectory", "tabColor", "tabTitle",
		},
		"text, true or false": {
			"closeOnExit",
		},
		"text, true or false, list": {
			"bellStyle",
		},
		"text, whole number": {
			"fontWeight", "padding",
		},
		"true or false": {
			"altGrAliasing", "autoMarkPrompts", "compatibility.allowCursorBlinking", "compatibility.allowDECRQCRA",
			"compatibility.allowOSC52", "compatibility.allowOSC777", "compatibility.input.forceVT",
			"compatibility.kittyKeyboardMode", "compatibility.reloadEnvironmentVariables", "cursorBlinking", "elevate",
			"experimental.autoMarkPrompts", "experimental.rainbowSuggestions", "experimental.repositionCursorWithMouse",
			"experimental.rightClickContextMenu", "experimental.showMarksOnScrollbar", "hidden", "rightClickContextMenu",
			"showMarksOnScrollbar", "snapOnInput", "suppressApplicationTitle",
		},
		"whole number": {
			"historySize",
		},
	}))
	terminalFontKeys = keysByKind(map[string][]string{
		"keys": {
			"axes", "features",
		},
		"number": {
			"size",
		},
		"text": {
			"face",
		},
		"text, null": {
			"cellHeight", "cellWidth",
		},
		"text, whole number": {
			"weight",
		},
		"true or false": {
			"builtinGlyphs", "colorGlyphs",
		},
	})
	terminalSchemeColors = []string{
		"black", "red", "green", "yellow", "blue", "purple", "cyan", "white",
		"brightBlack", "brightRed", "brightGreen", "brightYellow", "brightBlue", "brightPurple", "brightCyan", "brightWhite",
	}
	terminalSchemeKeys = keysByKind(map[string][]string{
		"text": append([]string{"name", "background", "cursorColor", "foreground", "selectionBackground"}, terminalSchemeColors...),
	})
	// terminalNestedKeys are the keys inside a key that holds an object.
	terminalNestedKeys = map[string]map[string]string{
		"font": terminalFontKeys, "unfocusedAppearance": terminalAppearanceKeys,
		"colorScheme": keysByKind(map[string][]string{"text": {"dark", "light"}}),
	}
	// terminalItemKinds are the kinds of value in a key that holds a list or
	// keys with any name.
	terminalItemKinds = map[string]string{
		"axes": "number", "bellSound": "text", "bellStyle": "text", "environment": "text", "features": "whole number",
	}

	terminalColor = regexp.MustCompile(`^#(?:[0-9A-Fa-f]{3}){1,2}$`)
	terminalGUID  = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)
)

// keysByKind turns the lists around: it returns the kinds of value of each key.
func keysByKind(kinds map[string][]string) map[string]string {
	keys := map[string]string{}
	for kind, names := range kinds {
		for _, name := range names {
			keys[name] = kind
		}
	}
	return keys
}

func withKeys(a, b map[string]string) map[string]string {
	all := maps.Clone(a)
	maps.Copy(all, b)
	return all
}

// loadTerminal returns the configured section and its file. Both are empty
// when nothing is configured.
func loadTerminal(explicit string, paths sdk.Paths) (*TerminalConfig, string, error) {
	node, source, err := loadSystemSection(explicit, paths, "windows", terminalCommand, []string{"defaults", "profiles", "schemes"})
	if err != nil || node == nil {
		return nil, "", err
	}
	if err := checkNoLostValue(node); err != nil {
		return nil, "", fmt.Errorf("invalid terminal configuration in %s: %w", source, err)
	}
	var cfg TerminalConfig
	if err := node.Decode(&cfg); err != nil {
		return nil, "", fmt.Errorf("parse terminal section in %s: %w", source, err)
	}
	if err := cfg.check(); err != nil {
		return nil, "", fmt.Errorf("invalid terminal configuration in %s: %w", source, err)
	}
	return &cfg, source, nil
}

// checkNoLostValue refuses a key without a value, which is what an unquoted
// "#1E1E2E" leaves: YAML reads it as a comment. A written null is fine.
func checkNoLostValue(node *yaml.Node) error {
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 1 && child.Kind == yaml.ScalarNode && child.Tag == "!!null" && child.Value == "" {
			return fmt.Errorf("line %d: %s has no value; put a color such as \"#1E1E2E\" in quotes", child.Line, node.Content[i-1].Value)
		}
		if err := checkNoLostValue(child); err != nil {
			return err
		}
	}
	return nil
}

func (c TerminalConfig) check() error {
	if err := checkTerminalKeys("defaults", c.Defaults, terminalProfileKeys); err != nil {
		return err
	}
	for _, key := range []string{"guid", "name", "source"} {
		if _, ok := c.Defaults[key]; ok {
			return fmt.Errorf("defaults can't set %s, which belongs to one profile", key)
		}
	}
	sources := map[string][]string{}
	for i, profile := range c.Profiles {
		where := fmt.Sprintf("profiles entry %d", i+1)
		if err := checkTerminalKeys(where, profile, terminalProfileKeys); err != nil {
			return err
		}
		id, err := profileID(where, profile)
		if err != nil {
			return err
		}
		source := ""
		if textOf(profile, "guid") == "" {
			source = textOf(profile, "source")
		}
		// An entry without a source is about every source.
		if slices.ContainsFunc(sources[id], func(other string) bool { return other == source || other == "" || source == "" }) {
			return fmt.Errorf("%s: %s is listed twice; give each one its own source or guid", where, id)
		}
		sources[id] = append(sources[id], source)
	}
	seen := map[string]bool{}
	for i, scheme := range c.Schemes {
		where := fmt.Sprintf("schemes entry %d", i+1)
		if err := checkScheme(where, scheme); err != nil {
			return err
		}
		name := textOf(scheme, "name")
		if seen[name] {
			return fmt.Errorf("%s: %s is listed twice", where, name)
		}
		seen[name] = true
	}
	return nil
}

// profileID returns what the profile is found by: its guid, or else its name.
func profileID(where string, profile map[string]any) (string, error) {
	guid, name := textOf(profile, "guid"), textOf(profile, "name")
	if _, ok := profile["source"]; ok && textOf(profile, "source") == "" {
		return "", fmt.Errorf("%s: source must not be empty", where)
	}
	if _, ok := profile["guid"]; ok && !terminalGUID.MatchString(guid) {
		return "", fmt.Errorf("%s: guid must look like {01234567-89ab-cdef-0123-456789abcdef}", where)
	}
	if guid != "" {
		return strings.ToLower(guid), nil
	}
	if name == "" {
		return "", fmt.Errorf("%s needs a name or a guid", where)
	}
	return name, nil
}

func checkScheme(where string, scheme map[string]any) error {
	if err := checkTerminalKeys(where, scheme, terminalSchemeKeys); err != nil {
		return err
	}
	if textOf(scheme, "name") == "" {
		return fmt.Errorf("%s needs a name", where)
	}
	for _, key := range slices.Sorted(maps.Keys(scheme)) {
		if key != "name" && !terminalColor.MatchString(textOf(scheme, key)) {
			return fmt.Errorf(`%s: %s must be a color such as "#1E1E2E", with the quotes`, where, key)
		}
	}
	return nil
}

func textOf(object map[string]any, key string) string {
	text, _ := object[key].(string)
	return text
}

func checkTerminalKeys(where string, object map[string]any, allowed map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(object)) {
		kinds, ok := allowed[key]
		if !ok {
			return fmt.Errorf("%s has the unknown key %q", where, key)
		}
		if !slices.ContainsFunc(kindsOf(object[key]), func(kind string) bool { return slices.Contains(strings.Split(kinds, ", "), kind) }) {
			return fmt.Errorf("%s: %s must be %s", where, key, strings.ReplaceAll(kinds, ", ", " or "))
		}
		if err := checkTerminalValue(object[key]); err != nil {
			return fmt.Errorf("%s: %s %w", where, key, err)
		}
		if err := checkTerminalItems(object[key], terminalItemKinds[key]); err != nil {
			return fmt.Errorf("%s: %s: %w", where, key, err)
		}
		if nested, ok := object[key].(map[string]any); ok && terminalNestedKeys[key] != nil {
			if err := checkTerminalKeys(where+": "+key, nested, terminalNestedKeys[key]); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkTerminalItems(value any, kind string) error {
	if kind == "" {
		return nil
	}
	items := map[string]any{}
	switch value := value.(type) {
	case map[string]any:
		items = value
	case []any:
		for i, item := range value {
			items[fmt.Sprintf("entry %d", i+1)] = item
		}
	}
	for _, name := range slices.Sorted(maps.Keys(items)) {
		if !slices.Contains(kindsOf(items[name]), kind) {
			return fmt.Errorf("%s must be %s", name, kind)
		}
	}
	return nil
}

func kindsOf(value any) []string {
	switch value.(type) {
	case nil:
		return []string{"null"}
	case string:
		return []string{"text"}
	case bool:
		return []string{"true or false"}
	case int, int64, uint64:
		return []string{"whole number", "number"}
	case float64:
		return []string{"number"}
	case []any:
		return []string{"list"}
	case map[string]any:
		return []string{"keys"}
	}
	return nil
}

// checkTerminalValue refuses what JSON can't hold.
func checkTerminalValue(value any) error {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			if err := checkTerminalValue(item); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, item := range value {
			if err := checkTerminalValue(item); err != nil {
				return err
			}
		}
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return errors.New("has a value that is not a number")
		}
	default:
		if kindsOf(value) == nil {
			return fmt.Errorf("has a value of an unsupported type (%T)", value)
		}
	}
	return nil
}

// newProfileGUID derives the guid of an added profile from its name and source,
// so that every computer and every preview gets the same one.
func newProfileGUID(name, source string) string {
	if source != "" {
		name += "\x00" + source
	}
	sum := sha256.Sum256([]byte("devex/windows-terminal/" + name))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80 // UUID version 8
	return fmt.Sprintf("{%x-%x-%x-%x-%x}", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}
