package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// tapSource is a nested provider section: a custom plugin type's own fields.
type tapSource struct {
	Name string `json:"name" devex:"required,description=Tap name"`
	URL  string `json:"url,omitempty" devex:"source=url"`
}

// customItem is the provider section a sample custom plugin accepts inside a
// catalog install option, on top of the fields every item carries.
type customItem struct {
	sdk.ItemBase
	Tap      string      `json:"tap,omitempty" devex:"source=tap,description=Tap the formula comes from"`
	Cask     bool        `json:"cask,omitempty"`
	Taps     []tapSource `json:"taps,omitempty"`
	Replaces sdk.StringList
}

// customSettings is the sample plugin's plugin-wide block.
type customSettings struct {
	sdk.SettingsBase
	Token   string            `json:"token,omitempty" devex:"secret,description=Registry token"`
	Scope   string            `json:"scope,omitempty" devex:"enum=user|system"`
	Retries int               `json:"retries,omitempty"`
	Env     map[string]string `json:"env,omitempty" devex:"keys=^[A-Z_]+$"`
	Name    string            `json:"name,omitempty" devex:"keys=^[a-z]+$"`
	Labels  map[string]string `json:"labels,omitempty" devex:"keys=^ "`
}

func section(schema map[string]any, name string) map[string]any {
	properties, ok := schema["properties"].(map[string]any)
	Expect(ok).To(BeTrue(), "schema has properties")
	body, ok := properties[name].(map[string]any)
	Expect(ok).To(BeTrue(), "schema has a %s section", name)
	return body
}

func field(schema map[string]any, name string) map[string]any {
	properties, ok := schema["properties"].(map[string]any)
	Expect(ok).To(BeTrue(), "object has properties")
	value, ok := properties[name].(map[string]any)
	Expect(ok).To(BeTrue(), "object declares %s", name)
	return value
}

var _ = Describe("Config schemas", func() {
	Describe("generated from Go structs", func() {
		var doc map[string]any

		BeforeEach(func() {
			provider := sdk.NewProvider[customItem, customSettings](sdk.PluginInfo{
				Name: "package-manager-sample", Version: "1.2.3",
			})
			doc = provider.Schema()
		})

		It("describes the item and settings sections", func() {
			Expect(doc["$schema"]).To(Equal(sdk.SchemaDialect))
			Expect(doc["title"]).To(Equal("package-manager-sample"))
			Expect(doc["version"]).To(Equal("1.2.3"))
			item := section(doc, "item")
			Expect(item["type"]).To(Equal("object"))
			Expect(item["additionalProperties"]).To(BeFalse())
			Expect(field(item, "cask")["type"]).To(Equal("boolean"))
		})

		It("promotes the fields of an embedded ItemBase", func() {
			item := section(doc, "item")
			Expect(field(item, "id")["type"]).To(Equal("string"))
			Expect(field(item, "packages")["type"]).To(Equal("array"))
			Expect(field(item, "options")["type"]).To(Equal("object"))
		})

		It("describes nested objects and lists", func() {
			taps := field(section(doc, "item"), "taps")
			Expect(taps["type"]).To(Equal("array"))
			element, ok := taps["items"].(map[string]any)
			Expect(ok).To(BeTrue())
			Expect(element["required"]).To(Equal([]string{"name"}))
			Expect(field(element, "url")[sdk.AnnotationSource]).To(Equal("url"))
		})

		It("accepts a string or a list where StringList does", func() {
			Expect(field(section(doc, "item"), "Replaces")).To(HaveKey("oneOf"))
		})

		It("marks the sources a plugin will trust", func() {
			Expect(field(section(doc, "item"), "tap")[sdk.AnnotationSource]).To(Equal("tap"))
			Expect(field(section(doc, "item"), "tap")["description"]).To(Equal("Tap the formula comes from"))
		})

		It("marks the operands that are sources for some commands only", func() {
			type item struct {
				sdk.PackagesItem `devex:"operands=pull:image| install:image |bad"`

				Container string `json:"container,omitempty"`
			}
			marked := section(sdk.NewProvider[item, struct{}](sdk.PluginInfo{Name: "sample"}).Schema(), "item")
			Expect(marked[sdk.AnnotationOperandSources]).To(Equal(map[string]any{"pull": "image", "install": "image"}))
			Expect(marked["properties"]).To(And(HaveKey("packages"), HaveKey("container")))
			Expect(section(doc, "item")).NotTo(HaveKey(sdk.AnnotationOperandSources))
		})

		It("marks a source written over several fields, and what an id names", func() {
			type tool struct {
				Tool    string            `json:"tool" devex:"source=tool,prefix=backend,options=backend_options"`
				Backend string            `json:"backend,omitempty"`
				Options map[string]string `json:"backend_options,omitempty"`
			}
			type item struct {
				ID    string `json:"id,omitempty" devex:"operands=install:tool"`
				Tools []tool `json:"tools,omitempty"`
			}
			marked := section(sdk.NewProvider[item, struct{}](sdk.PluginInfo{Name: "sample"}).Schema(), "item")
			Expect(marked[sdk.AnnotationOperandSources]).To(Equal(map[string]any{"install": "tool"}))
			property := field(field(marked, "tools")["items"].(map[string]any), "tool")
			Expect(property).To(HaveKeyWithValue(sdk.AnnotationSource, "tool"))
			Expect(property).To(HaveKeyWithValue(sdk.AnnotationSourceParts, map[string]any{"prefix": "backend", "options": "backend_options"}))
			Expect(field(section(doc, "item"), "tap")).NotTo(HaveKey(sdk.AnnotationSourceParts))
		})

		It("publishes the URLs a command fetches by itself (#1471)", func() {
			type item struct {
				sdk.PackagesItem `devex:"fetches=add-a:https://a.example/x?y=1|add-both:https://a.example/x|add-both:https://b.example:8443/|bad"`
			}
			marked := section(sdk.NewProvider[item, struct{}](sdk.PluginInfo{Name: "sample"}).Schema(), "item")
			Expect(marked[sdk.AnnotationCommandSources]).To(Equal(map[string]any{
				"add-a":    []string{"https://a.example/x?y=1"},
				"add-both": []string{"https://a.example/x", "https://b.example:8443/"},
			}))
			Expect(section(doc, "item")).NotTo(HaveKey(sdk.AnnotationCommandSources))
		})

		It("publishes the commands whose downloads only describe can tell (#1540)", func() {
			type item struct {
				ID string `json:"id" devex:"operands=install:url,describes=install| ensure-installed|"`
			}
			marked := section(sdk.NewProvider[item, struct{}](sdk.PluginInfo{Name: "sample"}).Schema(), "item")
			Expect(marked[sdk.AnnotationDescribedSources]).To(Equal([]string{"install", "ensure-installed"}))
			Expect(section(doc, "item")).NotTo(HaveKey(sdk.AnnotationDescribedSources))
		})

		It("describes a struct that embeds itself", func() {
			type Recursive struct {
				*Recursive
				Tag string `json:"tag"`
			}
			settings := section(sdk.NewProvider[sdk.PackagesItem, Recursive](sdk.PluginInfo{Name: "sample"}).Schema(), "settings")
			Expect(settings["properties"]).To(HaveKey("tag"))
		})

		It("takes the field encoding/json reads when an embedded struct has the same name", func() {
			type region struct {
				Region string `json:"region" devex:"required,description=embedded"`
				Zone   string `json:"zone" devex:"required"`
			}
			type outer struct {
				region
				Region string `json:"region,omitempty" devex:"description=outer"`
			}
			settings := section(sdk.NewProvider[sdk.PackagesItem, outer](sdk.PluginInfo{Name: "sample"}).Schema(), "settings")
			Expect(field(settings, "region")["description"]).To(Equal("outer"))
			Expect(settings["required"]).To(Equal([]string{"zone"}))
		})

		It("resolves equally nested fields of one name as encoding/json does", func() {
			type tagged struct {
				Address string `json:"URL" devex:"source=url"`
				Tie     string `devex:"required"`
			}
			type untagged struct {
				URL string
			}
			type tied struct {
				Tie string
			}
			type outer struct {
				tagged
				untagged
				tied
			}
			var decoded outer
			Expect(json.Unmarshal([]byte(`{"URL":"https://example.test/","Tie":"x"}`), &decoded)).To(Succeed())
			Expect(decoded.Address).To(Equal("https://example.test/"))
			Expect(decoded.tagged.Tie + decoded.tied.Tie).To(BeEmpty())

			settings := section(sdk.NewProvider[sdk.PackagesItem, outer](sdk.PluginInfo{Name: "sample"}).Schema(), "settings")
			Expect(field(settings, "URL")).To(HaveKeyWithValue(sdk.AnnotationSource, "url"))
			Expect(settings["properties"]).NotTo(HaveKey("Tie"))
			Expect(settings).NotTo(HaveKey("required"))
		})

		It("keeps the fields below a struct embedded along two paths, as encoding/json does", func() {
			type Leaf struct {
				URL string `devex:"source=url"`
			}
			type Common struct {
				Leaf
				Hidden string
			}
			type Left struct{ Common }
			type Right struct{ Common }
			type outer struct {
				Left
				Right
			}
			var decoded outer
			Expect(json.Unmarshal([]byte(`{"URL":"https://example.test/","Hidden":"x"}`), &decoded)).To(Succeed())
			Expect(decoded.Left.URL).To(Equal("https://example.test/"))
			Expect(decoded.Left.Hidden + decoded.Right.Hidden).To(BeEmpty())

			settings := section(sdk.NewProvider[sdk.PackagesItem, outer](sdk.PluginInfo{Name: "sample"}).Schema(), "settings")
			Expect(field(settings, "URL")).To(HaveKeyWithValue(sdk.AnnotationSource, "url"))
			Expect(settings["properties"]).NotTo(HaveKey("Hidden"))
		})

		It("marks secrets, enumerations and required fields", func() {
			settings := section(doc, "settings")
			Expect(field(settings, "token")[sdk.AnnotationSecret]).To(BeTrue())
			Expect(field(settings, "scope")["enum"]).To(Equal([]string{"user", "system"}))
			Expect(field(settings, "retries")["type"]).To(Equal("integer"))
		})

		It("constrains the keys of a map field", func() {
			settings := section(doc, "settings")
			Expect(field(settings, "env")["propertyNames"]).To(Equal(map[string]any{"pattern": "^[A-Z_]+$"}))
			Expect(field(settings, "env")["additionalProperties"]).To(Equal(map[string]any{"type": "string"}))
		})

		It("keeps the spaces a key pattern begins or ends with", func() {
			Expect(field(section(doc, "settings"), "labels")["propertyNames"]).To(Equal(map[string]any{"pattern": "^ "}))
		})

		It("ignores a key pattern on a field that is not a map", func() {
			Expect(field(section(doc, "settings"), "name")).NotTo(HaveKey("propertyNames"))
		})

		It("always allows the settings the CLI reads itself", func() {
			Expect(field(section(doc, "settings"), "enabled")["type"]).To(Equal("boolean"))
		})

		It("marks a setting the CLI consumes as the CLI's own", func() {
			// customSettings embeds SettingsBase, so the property is the
			// provider's own declaration; the CLI still consumes it and never
			// forwards it, so it is not a flag the provider accepts.
			Expect(field(section(doc, "settings"), "enabled")[sdk.AnnotationCLIOwned]).To(BeTrue())
		})
	})

	It("gives a simple package manager the default PackagesItem schema", func() {
		provider := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "package-manager-plain"})
		item := section(provider.Schema(), "item")
		Expect(item["properties"]).To(HaveKey("id"))
		Expect(item["properties"]).To(HaveKey("packages"))
		// The settings block still accepts what the CLI itself reads, marked
		// as the CLI's own.
		settings := section(provider.Schema(), "settings")
		Expect(settings["properties"]).To(HaveKey("enabled"))
		Expect(field(settings, "enabled")[sdk.AnnotationCLIOwned]).To(BeTrue())
	})

	It("lets a plugin publish a schema of its own", func() {
		provider := sdk.NewProvider[sdk.PackagesItem, struct{}](sdk.PluginInfo{Name: "custom"}).
			HandleSchema(func() map[string]any { return map[string]any{"title": "handwritten"} })
		Expect(provider.Schema()).To(Equal(map[string]any{"title": "handwritten"}))
	})

	Describe("--schema", func() {
		It("prints the schema for every provider", func() {
			provider := sdk.NewProvider[customItem, customSettings](sdk.PluginInfo{Name: "package-manager-sample"})
			var stdout, stderr bytes.Buffer
			Expect(sdk.RunWithContext(context.Background(), provider, []string{"--schema"}, &stdout, &stderr)).To(Equal(0))
			var doc sdk.ConfigSchema
			Expect(json.Unmarshal(stdout.Bytes(), &doc)).To(Succeed())
			Expect(doc.Title).To(Equal("package-manager-sample"))
			Expect(doc.Properties.Item).To(HaveKey("properties"))
			Expect(doc.Properties.Settings).To(HaveKey("properties"))
			Expect(stderr.String()).To(BeEmpty())
		})

		It("is also answered by the standard schema command", func() {
			provider := sdk.NewProvider[customItem, customSettings](sdk.PluginInfo{Name: "package-manager-sample"})
			results, err := provider.ExecuteRequest(context.Background(), sdk.NewRequest(sdk.CommandSchema), nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(results).To(HaveLen(1))
			var doc sdk.ConfigSchema
			Expect(json.Unmarshal(results[0].Data, &doc)).To(Succeed())
			Expect(doc.Properties.Settings).To(HaveKey("properties"))
		})
	})

	Describe("NormalizeBooleanSettings", func() {
		It("coerces string true and false for boolean schema properties while leaving other strings intact", func() {
			schema := map[string]any{
				"type": "object",
				"properties": map[string]any{
					"update":      map[string]any{"type": "boolean"},
					"skip_update": map[string]any{"type": "boolean"},
					"query":       map[string]any{"type": "string"},
				},
			}
			normalized := sdk.NormalizeBooleanSettings(schema, map[string]any{
				"update":      "false",
				"SKIP_UPDATE": "true",
				"query":       "false",
				"other":       "true",
			})
			Expect(normalized["update"]).To(Equal(false))
			Expect(normalized["SKIP_UPDATE"]).To(Equal(true))
			Expect(normalized["query"]).To(Equal("false"))
			Expect(normalized["other"]).To(Equal("true"))

			// Non-boolean strings for boolean fields are left unconverted so schema validation rejects them.
			invalid := sdk.NormalizeBooleanSettings(schema, map[string]any{
				"update": "maybe",
			})
			Expect(invalid["update"]).To(Equal("maybe"))
		})
	})
})
