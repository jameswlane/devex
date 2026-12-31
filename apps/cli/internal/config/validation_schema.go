package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/BurntSushi/toml"
	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"gopkg.in/yaml.v3"
)

// removedAppTopKeys are v1 catalog keys that are always rejected even when
// non-strict schema validation is used.
var removedAppTopKeys = map[string]bool{
	"linux":                 true,
	"macos":                 true,
	"windows":               true,
	"all_platforms":         true,
	"alternatives":          true,
	"channel":               true,
	"install_method":        true,
	"install_command":       true,
	"uninstall_command":     true,
	"installed_binary":      true,
	"platform_requirements": true,
	"official_support":      true,
	"install_scope":         true,
	"download_url":          true,
	"dependencies":          true,
	"pre_install":           true,
	"post_install":          true,
	"packages":              true,
	"options":               true,
	"verification":          true,
	"install_dir":           true,
	"cleanup_files":         true,
	"self_updating":         true,
	"docker_options":        true,
	"symlink":               true,
	"shell_updates":         true,
	"gpg_key":               true,
	"repository":            true,
	"ppa":                   true,
	"snap_classic":          true,
	"flatpak_remote":        true,
}

// validateEffectiveDirectory follows the same directories and depth limits as
// directory_loader.go. Optional absent tiers do not require a system directory.
func (v *ConfigValidator) validateEffectiveDirectory(dir string, sources map[string]string) error {
	for _, name := range CrossPlatformFiles {
		path := filepath.Join(dir, name)
		if _, err := configoverlay.Stat(path); os.IsNotExist(err) {
			continue
		}
		if name == "security.yaml" {
			v.validateSecurityFile(path)
			continue
		}
		node := v.validateSchema(path, reflect.TypeOf(CrossPlatformSettings{}))
		v.rejectSecurityBlock(node, path)
		if node != nil && name == "applications.yaml" {
			v.checkApplicationsFile(node, path, sources)
		}
	}
	groups := []struct {
		name   string
		depth  int
		schema reflect.Type
	}{
		{"applications", 4, reflect.TypeOf(types.CrossPlatformApp{})},
		{"environments/programming-languages", 1, reflect.TypeOf(types.CrossPlatformApp{})},
		{"environments/shell", 1, reflect.TypeOf(types.CrossPlatformApp{})},
		{"environments/fonts", 1, reflect.TypeOf(types.Font{})},
		{"system", 3, nil}, {"desktop", 4, reflect.TypeOf(DesktopEnvConfig{})},
	}
	for _, group := range groups {
		root := filepath.Join(dir, group.name)
		files, err := configFilesIfPresent(root, group.depth)
		if err != nil {
			v.addError(root, "", "Unable to read configuration directory", err)
			continue
		}
		for _, name := range files {
			path := filepath.Join(root, name)
			schema := group.schema
			if group.name == "desktop" && len(strings.Split(filepath.ToSlash(name), "/")) < 2 {
				continue
			}
			if group.name == "system" {
				switch name {
				case "git.yaml":
					schema = reflect.TypeOf(types.GitConfig{})
				case "global.yaml":
					schema = reflect.TypeOf(struct {
						GlobalTheme string `mapstructure:"global_theme"`
					}{})
					// SSH and terminal settings are intentionally open maps in the loader.
				}
			}
			node := v.validateSchema(path, schema)
			if node == nil {
				continue
			}
			if strings.HasPrefix(group.name, "applications") || group.name == "environments/shell" || group.name == "environments/programming-languages" {
				var app types.CrossPlatformApp
				if err := node.Decode(&app); err != nil {
					v.addError(path, "", "Invalid application structure", err)
					continue
				}
				sources[strings.ToLower(app.Name)] = path
				if strings.TrimSpace(app.Name) == "" {
					v.addError(path, "name", "Application name cannot be empty", nil)
				}
				v.validateCrossPlatformApp(app, path)
			}
		}
	}
	return nil
}

// validateSecurityFile checks a security.yaml as the command policy reads it.
func (v *ConfigValidator) validateSecurityFile(path string) {
	if v.validateSchema(path, reflect.TypeOf(SecurityConfigField{})) == nil {
		return
	}
	if _, err := security.LoadSecurityConfig(path); err != nil {
		v.addError(path, "", "The command policy can't use this file", err)
	}
}

// checkSecurityPlace reports a security.yaml in dir, a tier above the shipped
// configuration, where the command policy doesn't read it.
func (v *ConfigValidator) checkSecurityPlace(dir string) {
	err := misplacedSecurityFile(v.homeDir, dir)
	if err == nil {
		return
	}
	file := filepath.Join(dir, "security.yaml")
	if isShippedSecurityFile(dir) {
		v.addWarning(file, "", err.Error(), nil)
	} else {
		v.addError(file, "", err.Error(), nil)
	}
}

// misplacedSecurityFile returns an error when dir holds a security.yaml that is
// not the file the command policy reads.
func misplacedSecurityFile(homeDir, dir string) error {
	file := filepath.Join(dir, "security.yaml")
	misplaced, err := os.Stat(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect security config: %w", err)
	}
	// A link, or two directories set to the same path, can make it one the
	// policy reads after all.
	userFile := security.UserSecurityConfigPath(homeDir)
	for _, read := range []string{userFile, filepath.Join(devexpaths.ForHome(homeDir).Defaults(), "security.yaml")} {
		if applied, err := os.Stat(read); err == nil && os.SameFile(misplaced, applied) {
			return nil
		}
	}
	return fmt.Errorf("the command policy doesn't read this file; move its settings to %s, then delete it", userFile)
}

// isShippedSecurityFile reports whether the security.yaml in dir is DevEx's own
// unedited copy, which a configuration reset used to put there. It holds no
// settings of the user's.
func isShippedSecurityFile(dir string) bool {
	data, err := os.ReadFile(filepath.Join(dir, "security.yaml"))
	if err != nil {
		return false
	}
	if shipped, err := shipconfig.Files.ReadFile("security.yaml"); err == nil && bytes.Equal(data, shipped) {
		return true
	}
	manifest, exists, err := readShippedManifest(dir)
	return err == nil && exists && manifest.Files["security.yaml"] == sha256Hex(data)
}

// rejectSecurityBlock reports a `security:` block outside security.yaml. The
// command policy has one user file, and a block elsewhere would replace it or,
// at level 0, be ignored.
func (v *ConfigValidator) rejectSecurityBlock(node *yaml.Node, path string) {
	var root map[string]yaml.Node
	if node == nil || node.Decode(&root) != nil {
		return
	}
	for key, value := range root {
		// A list under this key is a category of a legacy applications.yaml.
		if strings.EqualFold(key, "security") && value.Kind != yaml.SequenceNode {
			v.addError(path, key, fmt.Sprintf("Command policy settings belong in %s; move this block's settings there", security.UserSecurityConfigPath(v.homeDir)), nil)
		}
	}
}

// validateSchema checks YAML keys against the actual decoded type rather than
// maintaining a second hand-written list of allowed fields.
// readConfiguration returns the contents of path, or false after recording why
// it can't be read.
func (v *ConfigValidator) readConfiguration(path string) ([]byte, bool) {
	info, err := configoverlay.Stat(path)
	if err != nil {
		v.addError(path, "", "Cannot inspect configuration", err)
		return nil, false
	}
	if info.Size() > maxFileSize {
		v.addError(path, "", "Configuration exceeds maximum size", nil)
		return nil, false
	}
	data, err := configoverlay.ReadFile(path)
	if err != nil {
		v.addError(path, "", "Cannot read configuration", err)
		return nil, false
	}
	return data, true
}

func (v *ConfigValidator) validateSchema(path string, schema reflect.Type) *yaml.Node {
	data, ok := v.readConfiguration(path)
	if !ok {
		return nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		v.addError(path, "", "Invalid YAML", err)
		return nil
	}
	if len(doc.Content) == 0 {
		return nil
	}
	node := doc.Content[0]
	if schema != nil {
		v.checkSchema(node, schema, path, "")
	}
	return node
}

func schemaFields(t reflect.Type) map[string]reflect.Type {
	fields := map[string]reflect.Type{}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("mapstructure")
		if tag == "" {
			tag = f.Tag.Get("yaml")
		}
		parts := strings.Split(tag, ",")
		if parts[0] == "-" {
			continue
		}
		if parts[0] == "" && len(parts) > 1 && f.Type.Kind() == reflect.Struct {
			for key, value := range schemaFields(f.Type) {
				fields[key] = value
			}
			continue
		}
		key := parts[0]
		if key == "" {
			key = strings.ToLower(f.Name)
		}
		fields[key] = f.Type
	}
	return fields
}

// CheckStrictYAMLSchema validates node strictly against targetType using the
// reflective schema checker and returns any unknown-field errors with YAML
// line and column locations.
func CheckStrictYAMLSchema(node *yaml.Node, targetType reflect.Type) []ValidationError {
	v := &ConfigValidator{strict: true}
	v.checkSchemaAt(node, targetType, "", "", 0)
	return v.errors
}

// agentsKeyIgnoresCase reports whether the loader accepts key in any case: the
// agents section and its fields (see lowerFieldKeys).
func agentsKeyIgnoresCase(t reflect.Type, key string) bool {
	switch t {
	case reflect.TypeOf(CrossPlatformSettings{}):
		return strings.EqualFold(key, "agents")
	case reflect.TypeOf(AgentsConfig{}), reflect.TypeOf(AgentOverrideConfig{}), reflect.TypeOf(AgentMCPServerConfig{}):
		return true
	}
	return false
}

func (v *ConfigValidator) checkSchema(node *yaml.Node, t reflect.Type, path, field string) {
	v.checkSchemaAt(node, t, path, field, 0)
}

func (v *ConfigValidator) checkSchemaAt(node *yaml.Node, t reflect.Type, path, field string, depth int) {
	if depth > 100 {
		v.addError(path, field, "YAML schema nesting exceeds maximum depth", nil)
		return
	}

	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if node.Kind == yaml.AliasNode {
		v.checkSchemaAt(node.Alias, t, path, field, depth+1)
		return
	}
	if t == reflect.TypeOf(types.GitSettings{}) {
		var gs types.GitSettings
		if err := node.Decode(&gs); err != nil {
			v.addError(path, field, "Invalid Git settings", err)
		}
		return
	}
	switch t.Kind() {
	case reflect.Struct:
		// Git configurations accept both one object and a list.
		if node.Kind == yaml.SequenceNode {
			for i, child := range node.Content {
				v.checkSchemaAt(child, t, path, fmt.Sprintf("%s[%d]", field, i), depth+1)
			}
			return
		}
		if node.Kind != yaml.MappingNode {
			return
		}
		// Expand merge keys (<<) as the decoder does, so an install option can
		// name its provider in one mapping and hold its section in another.
		entries, err := types.FlattenMappingNode(node)
		if err != nil {
			v.addError(path, field, "Invalid YAML", err)
			return
		}
		if path != "" && t == reflect.TypeOf(types.CrossPlatformApp{}) {
			v.checkPlatformTargets(node, path, field)
		}
		fields := schemaFields(t)
		if t == reflect.TypeOf(CrossPlatformSettings{}) {
			fields["applications"] = reflect.TypeOf(map[string]interface{}{})
			fields["languages"] = reflect.TypeOf([]string{})
			fields["editor"] = reflect.TypeOf("")
			fields["variables"] = reflect.TypeOf(map[string]interface{}{})
		}
		providerSectionKey := ""
		if t == reflect.TypeOf(types.InstallOption{}) {
			for i := 0; i < len(entries); i += 2 {
				if entries[i].Value == "provider" {
					var provider string
					_ = entries[i+1].Decode(&provider) // the decoder reports a bad provider
					providerSectionKey = strings.TrimSpace(provider)
				}
			}
		}
		for i := 0; i < len(entries); i += 2 {
			key, value := entries[i], entries[i+1]
			location := key.Value
			if field != "" {
				location = field + "." + key.Value
			}
			if providerSectionKey != "" && key.Value == providerSectionKey {
				// Provider-owned section is validated against the plugin's item schema.
				continue
			}
			childType, ok := fields[key.Value]
			if !ok && agentsKeyIgnoresCase(t, key.Value) {
				childType, ok = fields[strings.ToLower(key.Value)]
			}
			if !ok {
				message := "Unknown field"
				if key.Line > 0 {
					message = fmt.Sprintf("Unknown field (line %d, column %d)", key.Line, key.Column)
				}
				if v.strict || t == reflect.TypeOf(types.InstallOption{}) || t == reflect.TypeOf(types.Hooks{}) || t == reflect.TypeOf(types.InstallCommand{}) || t == reflect.TypeOf(types.CopyCommand{}) || (t == reflect.TypeOf(types.CrossPlatformApp{}) && removedAppTopKeys[key.Value]) {
					v.addError(path, location, message, nil)
				} else {
					v.addWarning(path, location, message, nil)
				}
				continue
			}
			v.checkSchemaAt(value, childType, path, location, depth+1)
		}
	case reflect.Slice, reflect.Array:
		if node.Kind == yaml.SequenceNode {
			for i, child := range node.Content {
				v.checkSchemaAt(child, t.Elem(), path, fmt.Sprintf("%s[%d]", field, i), depth+1)
			}
		} else if t.Elem() == reflect.TypeOf(types.GitConfig{}) && node.Kind == yaml.MappingNode {
			v.checkSchemaAt(node, t.Elem(), path, field, depth+1)
		}
	case reflect.Map:
		if node.Kind == yaml.MappingNode {
			for i := 0; i < len(node.Content); i += 2 {
				v.checkSchemaAt(node.Content[i+1], t.Elem(), path, field+"."+node.Content[i].Value, depth+1)
			}
		}
	}
}

// checkListedApplications checks the keys of the definitions in the
// applications list of the CLI config file. Decoding ignores an unknown one.
func (v *ConfigValidator) checkListedApplications(path string) {
	var root *yaml.Node
	switch strings.ToLower(filepath.Ext(path)) {
	case ".yaml", ".yml", ".json":
		root = v.validateSchema(path, nil)
	case ".toml":
		root = v.readTOML(path)
	default:
		return // no other format can hold a list of definitions
	}
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}
	lowerKeys(root)
	entries, err := types.FlattenMappingNode(root)
	if err != nil {
		v.addError(path, "", "Invalid YAML", err)
		return
	}
	for i := 0; i+1 < len(entries); i += 2 {
		list := entries[i+1]
		if list.Kind == yaml.AliasNode {
			list = list.Alias
		}
		if entries[i].Value != "applications" || list.Kind != yaml.SequenceNode {
			continue
		}
		for j, entry := range list.Content {
			v.checkSchema(entry, reflect.TypeOf(types.CrossPlatformApp{}), path, fmt.Sprintf("applications[%d]", j))
		}
	}
}

// readTOML returns the contents of a TOML file as YAML nodes, without
// positions, because those would not be the ones in the file.
func (v *ConfigValidator) readTOML(path string) *yaml.Node {
	data, ok := v.readConfiguration(path)
	if !ok {
		return nil
	}
	var values map[string]any
	if err := toml.Unmarshal(data, &values); err != nil {
		v.addError(path, "", "Invalid TOML", err)
		return nil
	}
	var root yaml.Node
	if err := root.Encode(values); err != nil {
		v.addError(path, "", "Invalid TOML", err)
		return nil
	}
	clearPositions(&root)
	return &root
}

func clearPositions(node *yaml.Node) {
	node.Line, node.Column = 0, 0
	for _, child := range node.Content {
		clearPositions(child)
	}
}

// lowerKeys lower-cases every key below node, as Viper does when it loads the
// CLI config file.
func lowerKeys(node *yaml.Node) {
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 {
			child.Value = strings.ToLower(child.Value)
		}
		lowerKeys(child)
	}
}

func (v *ConfigValidator) checkApplicationsFile(node *yaml.Node, path string, sources map[string]string) {
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == "applications" {
				v.checkApplicationsFile(node.Content[i+1], path, sources)
				return
			}
		}
		for i := 1; i < len(node.Content); i += 2 {
			v.checkApplicationsFile(node.Content[i], path, sources)
		}
	} else if node.Kind == yaml.SequenceNode {
		for i, child := range node.Content {
			v.checkSchema(child, reflect.TypeOf(types.CrossPlatformApp{}), path, fmt.Sprintf("applications[%d]", i))
			app, err := decodeLegacyApplication(child)
			if err != nil {
				v.addError(path, "applications", "Invalid application structure", err)
				continue
			}
			sources[strings.ToLower(app.Name)] = path
			v.validateCrossPlatformApp(app, path)
		}
	}
}

func (v *ConfigValidator) checkPlatformTargets(node *yaml.Node, path, field string) {
	var app types.CrossPlatformApp
	if err := node.Decode(&app); err != nil {
		return
	}
	for _, d := range PlatformWarnings(app) {
		if field != "" {
			d.Field = field + "." + d.Field
		}
		v.addWarning(path, d.Field, d.Message, nil)
	}
}
