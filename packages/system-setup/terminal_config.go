package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const terminalCommand = "terminal"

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

// The keys below are from Windows Terminal's published settings schema
// (doc/cascadia/profiles.schema.json). Windows Terminal ignores a key it does
// not know, so a typo would silently do nothing.
var (
	terminalAppearanceKeys = []string{
		"adjustIndistinguishableColors", "background", "backgroundImage", "backgroundImageAlignment", "backgroundImageOpacity",
		"backgroundImageStretchMode", "colorScheme", "cursorColor", "cursorHeight", "cursorShape", "experimental.pixelShaderImagePath",
		"experimental.pixelShaderPath", "experimental.retroTerminalEffect", "foreground", "intenseTextStyle", "opacity",
		"selectionBackground", "useAcrylic",
	}
	terminalProfileKeys = append([]string{
		"acrylicOpacity", "altGrAliasing", "answerbackMessage", "antialiasingMode", "autoMarkPrompts", "bellSound", "bellStyle",
		"closeOnExit", "commandline", "compatibility.allowCursorBlinking", "compatibility.allowDECRQCRA", "compatibility.allowOSC52",
		"compatibility.allowOSC777", "compatibility.input.forceVT", "compatibility.kittyKeyboardMode",
		"compatibility.reloadEnvironmentVariables", "connectionType", "cursorBlinking", "dragDropDelimiter", "elevate", "environment",
		"experimental.autoMarkPrompts", "experimental.rainbowSuggestions", "experimental.repositionCursorWithMouse",
		"experimental.rightClickContextMenu", "experimental.showMarksOnScrollbar", "font", "fontFace", "fontSize", "fontWeight",
		"guid", "hidden", "historySize", "icon", "name", "padding", "pathTranslationStyle", "rightClickContextMenu",
		"scrollbarState", "showMarksOnScrollbar", "snapOnInput", "source", "startingDirectory", "suppressApplicationTitle",
		"tabColor", "tabTitle", "unfocusedAppearance",
	}, terminalAppearanceKeys...)
	terminalFontKeys = []string{
		"axes", "builtinGlyphs", "cellHeight", "cellWidth", "colorGlyphs", "face", "features", "size", "weight",
	}
	terminalSchemeColors = []string{
		"black", "red", "green", "yellow", "blue", "purple", "cyan", "white",
		"brightBlack", "brightRed", "brightGreen", "brightYellow", "brightBlue", "brightPurple", "brightCyan", "brightWhite",
	}
	terminalSchemeKeys = append([]string{"name", "background", "cursorColor", "foreground", "selectionBackground"}, terminalSchemeColors...)
	// terminalNestedKeys are the keys inside a key that holds an object.
	terminalNestedKeys = map[string][]string{
		"font": terminalFontKeys, "unfocusedAppearance": terminalAppearanceKeys, "colorScheme": {"dark", "light"},
	}

	terminalColor = regexp.MustCompile(`^#(?:[0-9A-Fa-f]{3}){1,2}$`)
	terminalGUID  = regexp.MustCompile(`^\{[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}\}$`)
)

// loadTerminal returns the configured section and its file. Both are empty
// when nothing is configured.
func loadTerminal(explicit string, paths sdk.Paths) (*TerminalConfig, string, error) {
	node, source, err := loadSystemSection(explicit, paths, "windows", terminalCommand, []string{"defaults", "profiles", "schemes"})
	if err != nil || node == nil {
		return nil, "", err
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

func (c TerminalConfig) check() error {
	if err := checkTerminalKeys("defaults", c.Defaults, terminalProfileKeys); err != nil {
		return err
	}
	for _, key := range []string{"guid", "name", "source"} {
		if _, ok := c.Defaults[key]; ok {
			return fmt.Errorf("defaults can't set %s, which belongs to one profile", key)
		}
	}
	seen := map[string]bool{}
	for i, profile := range c.Profiles {
		where := fmt.Sprintf("profiles entry %d", i+1)
		if err := checkTerminalKeys(where, profile, terminalProfileKeys); err != nil {
			return err
		}
		id, err := profileID(where, profile)
		if err != nil {
			return err
		}
		if seen[id] {
			return fmt.Errorf("%s: %s is listed twice", where, id)
		}
		seen[id] = true
	}
	clear(seen)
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

func checkTerminalKeys(where string, object map[string]any, allowed []string) error {
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("%s has the unknown key %q", where, key)
		}
		if err := checkTerminalValue(object[key]); err != nil {
			return fmt.Errorf("%s: %s %w", where, key, err)
		}
		if err := checkTerminalShape(where, key, object[key]); err != nil {
			return err
		}
	}
	return nil
}

// checkTerminalShape checks the keys whose value has to be a text or an object.
func checkTerminalShape(where, key string, value any) error {
	text, isText := value.(string)
	if slices.Contains([]string{"guid", "name", "source"}, key) && text == "" {
		return fmt.Errorf("%s: %s must be a text", where, key)
	}
	keys, ok := terminalNestedKeys[key]
	if !ok || key == "colorScheme" && isText {
		return nil
	}
	nested, ok := value.(map[string]any)
	if !ok {
		return fmt.Errorf("%s: %s must hold the keys %s", where, key, strings.Join(keys, ", "))
	}
	return checkTerminalKeys(where+": "+key, nested, keys)
}

// checkTerminalValue refuses what JSON can't hold, and empty values: an
// unquoted "#1E1E2E" is a YAML comment.
func checkTerminalValue(value any) error {
	switch value := value.(type) {
	case nil:
		return errors.New("has no value; put a color such as \"#1E1E2E\" in quotes")
	case string, bool, int, int64, uint64, float64:
		return nil
	case []any:
		for _, item := range value {
			if err := checkTerminalValue(item); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			if err := checkTerminalValue(value[key]); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("has a value of an unsupported type (%T)", value)
}

// newProfileGUID derives the guid of an added profile from its name, so that
// every computer and every preview gets the same one.
func newProfileGUID(name string) string {
	sum := sha256.Sum256([]byte("devex/windows-terminal/" + name))
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80 // UUID version 8
	return fmt.Sprintf("{%x-%x-%x-%x-%x}", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}
