// Package policytest gives organization policy fixed plugin schemas in specs,
// so policy finds provider-section sources without running a plugin.
package policytest

import (
	"context"
	"fmt"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/onsi/ginkgo/v2"
)

// Schemas maps a plugin name to the schema it publishes. A plugin missing
// from the map has no readable schema.
type Schemas map[string]*pluginschema.Doc

// Load returns plugin's schema, or pluginschema.ErrUnavailable.
func (s Schemas) Load(_ context.Context, plugin string) (*pluginschema.Doc, error) {
	doc, ok := s[plugin]
	if !ok {
		return nil, fmt.Errorf("%w: plugin %s is not installed", pluginschema.ErrUnavailable, plugin)
	}
	return doc, nil
}

// Describer is Schemas whose installed plugins answer describe with Downloads.
type Describer struct {
	Schemas
	Downloads func(plugin string, req sdk.Request, opts sdk.PluginRunOptions) []sdk.PlannedDownload
}

// InstalledPlugins reports every plugin that has a schema as installed.
func (d Describer) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	installed := map[string]sdk.PluginMetadata{}
	for name := range d.Schemas {
		installed[name] = sdk.PluginMetadata{PluginInfo: sdk.PluginInfo{Name: name}}
	}
	return installed
}

// DescribePlugin describes only what req would download.
func (d Describer) DescribePlugin(_ context.Context, plugin string, req sdk.Request, opts sdk.PluginRunOptions) (sdk.Description, error) {
	return sdk.Description{Downloads: d.Downloads(plugin, req, opts)}, nil
}

// Use installs schemas as organization policy's schema loader for the rest
// of the current spec.
func Use(schemas security.SchemaLoader) {
	security.SetSchemaLoader(schemas)
	ginkgo.DeferCleanup(func() { security.SetSchemaLoader(nil) })
}

// Object returns an object schema with the given properties.
func Object(properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": properties}
}

// Described returns an item schema whose commands name in describe what they
// download.
func Described(commands ...any) *pluginschema.Doc {
	return &pluginschema.Doc{Item: map[string]any{
		"type":                         "object",
		sdk.AnnotationOperandSources:   map[string]any{},
		sdk.AnnotationDescribedSources: commands,
	}}
}

// List returns an array schema whose elements follow items.
func List(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

// Source returns a string schema the plugin marks x-devex-source with kind.
func Source(kind string) map[string]any {
	return map[string]any{"type": "string", "x-devex-source": kind}
}

// APTSources is the item and settings schema of an apt-like plugin whose
// sources carry a repository URI and signing key URL.
func APTSources() *pluginschema.Doc {
	source := Object(map[string]any{"name": map[string]any{"type": "string"}, "uri": Source("repository"), "key_url": Source("key")})
	return &pluginschema.Doc{
		Item:     Object(map[string]any{"packages": List(map[string]any{"type": "string"}), "sources": List(source)}),
		Settings: Object(map[string]any{"sources": List(source)}),
	}
}
