package pluginschema_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// sampleItem is a custom plugin type's own provider section: its fields are
// the plugin's, and the CLI learns them only from the schema.
type sampleItem struct {
	sdk.ItemBase
	Tap      string `json:"tap,omitempty" devex:"source=tap"`
	Cask     bool   `json:"cask,omitempty"`
	Registry struct {
		URL   string `json:"url" devex:"required,source=url"`
		Token string `json:"token,omitempty" devex:"secret"`
	} `json:"registry,omitempty"`
}

// sampleSettings is the custom plugin's plugin-wide block. Like a real
// plugin's it declares only the plugin's own settings: the CLI's own `enabled`
// is added to the published schema by the SDK.
type sampleSettings struct {
	Tap     string   `json:"tap,omitempty" devex:"source=tap"`
	Cask    bool     `json:"cask,omitempty"`
	Token   string   `json:"token,omitempty" devex:"secret"`
	Scope   string   `json:"scope,omitempty" devex:"enum=user|system"`
	Retries int      `json:"retries,omitempty"`
	Mirrors []string `json:"mirrors,omitempty" devex:"source=url"`
	// A plugin may name a field in any case its own decoder reads.
	APIToken string `json:"apiToken,omitempty" devex:"secret"`
	// A required setting may come from the block or from a command's flags.
	Channel string `json:"channel" devex:"required"`
	// A secret list: what is wrong inside it is reported at the list.
	Secrets []string `json:"secrets,omitempty" devex:"secret"`
	// A free-form map whose keys the plugin constrains.
	Env map[string]any `json:"env,omitempty" devex:"keys=^[a-z][a-z0-9_]*(\\.[a-z][a-z0-9_]*)*$"`
}

// fakeSource stands in for the plugin system: it serves a plugin binary on
// disk and counts how often the plugin was actually asked for its schema.
type fakeSource struct {
	plugins map[string]sdk.PluginMetadata
	schema  map[string]any
	fetches int
	err     error
}

func (f *fakeSource) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return f.plugins
}

func (f *fakeSource) RunInstalledPlugin(_ context.Context, name string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	if f.err != nil {
		return sdk.Response{}, f.err
	}
	Expect(req.Command).To(Equal(sdk.CommandSchema))
	Expect(f.plugins).To(HaveKey(name))
	f.fetches++
	data, err := json.Marshal(f.schema)
	Expect(err).ToNot(HaveOccurred())
	return sdk.Response{Results: []sdk.Result{{Item: sdk.CommandSchema, Status: sdk.StatusPlanned, Data: data}}}, nil
}

// writeBinary creates a stand-in plugin binary with the given contents, so
// the schema cache has a real file to checksum.
func writeBinary(dir, name, contents string) string {
	path := filepath.Join(dir, name)
	Expect(os.WriteFile(path, []byte(contents), 0o700)).To(Succeed())
	return path
}

func sampleSchema(name, version string) map[string]any {
	doc := sdk.SchemaDocument(name, version, reflect.TypeOf(sampleItem{}), reflect.TypeOf(sampleSettings{}))
	var round map[string]any
	data, err := json.Marshal(doc)
	Expect(err).ToNot(HaveOccurred())
	Expect(json.Unmarshal(data, &round)).To(Succeed())
	return round
}

var _ = Describe("Plugin-owned schemas", func() {
	const plugin = "package-manager-sample"

	var (
		home   string
		source *fakeSource
		store  *pluginschema.Store
		ctx    context.Context
	)

	BeforeEach(func() {
		ctx = context.Background()
		home = GinkgoT().TempDir()
		binaryDir := GinkgoT().TempDir()
		source = &fakeSource{
			plugins: map[string]sdk.PluginMetadata{plugin: {
				PluginInfo: sdk.PluginInfo{Name: plugin, Version: "1.0.0", APIVersion: sdk.APIVersion},
				Path:       writeBinary(binaryDir, plugin, "v1 binary"),
			}},
			schema: sampleSchema(plugin, "1.0.0"),
		}
		store = pluginschema.NewStore(home, source)
	})

	Describe("loading", func() {
		It("replaces a stale schema without truncating the previous file (#1786)", func() {
			dir := filepath.Join(devexpaths.ForHome(home).Cache, "plugin-schemas")
			Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
			path := filepath.Join(dir, plugin+".json")
			Expect(os.WriteFile(path, []byte("stale"), 0o600)).To(Succeed())
			previous := filepath.Join(dir, "previous")
			Expect(os.Link(path, previous)).To(Succeed())
			_, err := store.Load(ctx, plugin)
			Expect(err).NotTo(HaveOccurred())
			info, err := os.Stat(previous)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Size()).To(Equal(int64(len("stale"))))
			_, err = pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).NotTo(HaveOccurred())
			Expect(source.fetches).To(Equal(1))
		})

		It("reads the item and settings sections the plugin publishes", func() {
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(doc.Plugin).To(Equal(plugin))
			Expect(doc.Version).To(Equal("1.0.0"))
			Expect(doc.Checksum).ToNot(BeEmpty())
			Expect(doc.Item).To(HaveKey("properties"))
			Expect(doc.Settings).To(HaveKey("properties"))
		})

		It("can preview a schema without populating the disk cache", func() {
			_, err := pluginschema.NewReadOnlyStore(home, source).Load(ctx, plugin)
			Expect(err).NotTo(HaveOccurred())
			_, err = store.Load(ctx, plugin)
			Expect(err).NotTo(HaveOccurred())
			Expect(source.fetches).To(Equal(2))
		})
		It("asks a plugin once and serves the rest from the cache", func() {
			_, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			_, err = store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			// A second process reads the same cache from disk.
			_, err = pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(source.fetches).To(Equal(1))
		})

		It("reads the schema again after the plugin is upgraded", func() {
			_, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())

			upgraded := source.plugins[plugin]
			upgraded.Version = "2.0.0"
			Expect(os.WriteFile(upgraded.Path, []byte("v2 binary, longer"), 0o700)).To(Succeed())
			source.plugins[plugin] = upgraded
			source.schema = sampleSchema(plugin, "2.0.0")

			doc, err := pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(doc.Version).To(Equal("2.0.0"))
			Expect(source.fetches).To(Equal(2))
		})

		It("reads the schema again when a rebuilt binary keeps its version", func() {
			first, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(os.WriteFile(source.plugins[plugin].Path, []byte("rebuilt binary"), 0o700)).To(Succeed())

			second, err := pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(source.fetches).To(Equal(2))
			Expect(second.Checksum).ToNot(Equal(first.Checksum))
		})

		It("reads the schema again for a replacement that kept its timestamp", func() {
			first, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())

			// A replacement of the same size at the same version, copied with
			// its modification time preserved, is a different binary with
			// possibly different annotations.
			path := source.plugins[plugin].Path
			info, err := os.Stat(path)
			Expect(err).ToNot(HaveOccurred())
			Expect(os.WriteFile(path, []byte("v1 BINARY"), 0o700)).To(Succeed())
			Expect(os.Chtimes(path, info.ModTime(), info.ModTime())).To(Succeed())

			second, err := pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(source.fetches).To(Equal(2))
			Expect(second.Checksum).ToNot(Equal(first.Checksum))
		})

		It("reports a plugin that is not installed as unavailable", func() {
			_, err := store.Load(ctx, "package-manager-absent")
			Expect(err).To(MatchError(pluginschema.ErrUnavailable))
			Expect(err.Error()).To(ContainSubstring("not installed"))
		})

		It("asks again after a cancelled request instead of remembering it as a failure", func() {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			source.err = context.Canceled
			_, err := store.Load(cancelled, plugin)
			Expect(err).To(HaveOccurred())
			source.err = nil
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(doc.Settings).To(HaveKey("properties"))
		})

		It("serves only cached schemas from a cache-only store, without running the plugin", func() {
			binaryDir := GinkgoT().TempDir()
			binaryName := "devex-plugin-" + plugin
			if runtime.GOOS == "windows" {
				binaryName += ".exe"
			}
			source.plugins[plugin] = sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{Name: plugin, Version: "1.0.0", APIVersion: sdk.APIVersion},
				Path:       writeBinary(binaryDir, binaryName, "v1 binary"),
			}
			cached := pluginschema.NewCachedStore(home, binaryDir)

			_, err := cached.Load(ctx, plugin)
			Expect(err).To(MatchError(pluginschema.ErrUnavailable))
			Expect(err.Error()).To(ContainSubstring("no cached schema"))

			_, err = store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			doc, err := cached.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(doc.Version).To(Equal("1.0.0"))
			Expect(doc.Item).To(HaveKey("properties"))
			Expect(source.fetches).To(Equal(1))

			// A replaced binary is not described by the cached schema.
			writeBinary(binaryDir, binaryName, "v2 binary, rebuilt")
			_, err = cached.Load(ctx, plugin)
			Expect(err).To(MatchError(pluginschema.ErrUnavailable))
			_, err = cached.Load(ctx, "package-manager-absent")
			Expect(err).To(MatchError(ContainSubstring("not installed")))
		})

		It("reads the cache but writes nothing in a dry run", func() {
			viper.Set("dry-run", true)
			DeferCleanup(viper.Set, "dry-run", false)
			_, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			entries, err := os.ReadDir(home)
			Expect(err).ToNot(HaveOccurred())
			Expect(entries).To(BeEmpty())

			viper.Set("dry-run", false)
			_, err = pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(source.fetches).To(Equal(2))

			viper.Set("dry-run", true)
			_, err = pluginschema.NewStore(home, source).Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			Expect(source.fetches).To(Equal(2))
		})

		It("reports a plugin that cannot be run as unavailable", func() {
			source.err = errors.New("offline: no plugin binary could be started")
			_, err := store.Load(ctx, plugin)
			Expect(err).To(MatchError(pluginschema.ErrUnavailable))
			Expect(err.Error()).To(ContainSubstring("offline"))
		})
	})

	Describe("validating a plugins block", func() {
		var checker *pluginschema.Checker

		BeforeEach(func() { checker = pluginschema.NewChecker(store) })

		It("accepts a block the plugin's schema allows", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"tap": "jesseduffield/lazydocker", "scope": "user", "retries": 2, "enabled": true},
			})
			Expect(findings).To(BeEmpty())
		})

		It("names the file and a pointer to a field of the wrong type", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"tap": true},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].File).To(Equal("plugins.yaml"))
			Expect(findings[0].Field).To(Equal("plugins." + plugin + "/tap"))
			Expect(findings[0].Message).To(Equal("expected string, got true"))
			Expect(findings[0].Unvalidated).To(BeFalse())
		})

		It("rejects a field the plugin does not define", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"taps": "homebrew/core"},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Field).To(Equal("plugins." + plugin + "/taps"))
			Expect(findings[0].Message).To(ContainSubstring(`unknown field "taps"`))
			Expect(findings[0].Message).To(ContainSubstring(`did you mean "tap"?`))
		})

		It("rejects a value outside an enumeration", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"scope": "everywhere"},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Message).To(Equal("must be one of user, system"))
		})

		It("rejects a map key outside the pattern the plugin declares (#906)", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"env": map[string]any{"bad key!": true, "python.compile": true}},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Field).To(Equal("plugins." + plugin + "/env/bad key!"))
			Expect(findings[0].Message).To(ContainSubstring(`key "bad key!" does not match the pattern`))
		})

		It("accepts map keys that match the declared pattern", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"env": map[string]any{"experimental": true, "python.compile": false}},
			})
			Expect(findings).To(BeEmpty())
		})

		It("locates a field inside a list", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"mirrors": []any{"https://one.example", 7}},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Field).To(Equal("plugins." + plugin + "/mirrors/1"))
		})

		It("reports a block it could not check instead of dropping it", func() {
			findings := checker.CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				"package-manager-absent": {"anything": "goes"},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Unvalidated).To(BeTrue())
			Expect(findings[0].Field).To(Equal("plugins.package-manager-absent"))
			Expect(findings[0].Message).To(ContainSubstring("not checked"))
		})

		It("reports every block when no plugin system is available", func() {
			findings := pluginschema.NewChecker(nil).CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"tap": true},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Unvalidated).To(BeTrue())
		})
	})

	Describe("validating the flags of a plugin command", func() {
		It("checks a quoted plugin flag as a setting", func() {
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx, "", "Sample", "plugin",
				plugin+` install "--casks=false"`)
			Expect(findings).To(ConsistOf(HaveField("Message", ContainSubstring("unsupported flag --casks"))))
		})

		DescribeTable("redacts quoted plugin secrets", func(flags, expected string) {
			checker := pluginschema.NewChecker(store)
			for _, show := range []func(context.Context, string) string{checker.RedactCommand, checker.RedactKnownSecrets} {
				Expect(show(ctx, plugin+" install "+flags)).To(Equal(expected))
			}
		},
			Entry("double quotes", `--token="first second" 'two words'`, plugin+" install --token=[redacted] 'two words'"),
			Entry("single quotes", `'--token=first second'`, plugin+" install --token=[redacted]"),
			Entry("unterminated value", `--token="first second`, pluginschema.RedactedValue),
		)

		It("accepts a boolean flag the provider decodes from its text", func() {
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				plugin+" ensure-installed --cask=false")
			Expect(findings).To(BeEmpty())
		})

		It("refuses a flag naming a setting the CLI consumes itself", func() {
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				plugin+" ensure-installed --enabled=false")
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Message).To(Equal(
				"unsupported flag --enabled; this provider accepts --apiToken, --cask, --channel, --env, --mirrors, --retries, --scope, --secrets, --tap, --token"))
		})

		It("reports the flags of a command whose plugin is not installed as unchecked", func() {
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				"package-manager-absent ensure-installed --cask=false")
			Expect(findings).To(ConsistOf(And(HaveField("Unvalidated", true), HaveField("App", "Sample"),
				HaveField("Message", "not checked: plugin package-manager-absent is not installed"))))
			Expect(pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				"package-manager-absent ensure-installed")).To(BeEmpty(), "there are no flags to check")
		})

		It("does not judge a command that needs a newer plugin than is installed", func() {
			// The install updates the plugin first, so these flags will meet
			// the newer release's schema, not the one installed here.
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				plugin+"@2.0.0 ensure-installed --casks=false")
			Expect(findings).To(ConsistOf(And(HaveField("Unvalidated", true),
				HaveField("Message", ContainSubstring("this needs 2.0.0 or newer")))))
		})

		It("checks a command whose plugin requirement the installed version meets", func() {
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				plugin+"@1.0.0 ensure-installed --casks=false")
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Message).To(Equal(`unsupported flag --casks; did you mean "cask"?`))
		})

		It("names the closest flag when one is misspelled", func() {
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				plugin+" ensure-installed --casks=false")
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Message).To(Equal(`unsupported flag --casks; did you mean "cask"?`))
			Expect(findings[0].App).To(Equal("Sample"))
		})

		It("uses fallback redaction for a newer plugin requirement", func() {
			checker := pluginschema.NewChecker(store)
			command := plugin + "@2.0.0 install --registry-password=sample --tap=demo"
			Expect(checker.RedactCommand(ctx, command)).To(Equal(pluginschema.RedactFlagValues(command)))
			Expect(checker.RedactKnownSecrets(ctx, command)).To(Equal(pluginschema.RedactLikelySecrets(command)))
		})

		It("redacts a secret flag value in a command it shows the user", func() {
			shown := pluginschema.NewChecker(store).RedactCommand(ctx,
				plugin+" install --token=ghp_do_not_print_me --tap=sample/tap lazydocker")
			Expect(shown).To(Equal(plugin + " install --token=" + pluginschema.RedactedValue + " --tap=sample/tap lazydocker"))
		})

		It("replaces every flag value when the plugin's schema cannot be read", func() {
			// The first install of a plugin runs before its schema can be
			// read, so no value may be printed.
			shown := pluginschema.NewChecker(store).RedactCommand(ctx,
				"package-manager-absent install --token=ghp_do_not_print_me --cask=true lazydocker")
			Expect(shown).To(Equal(
				"package-manager-absent install --token=" + pluginschema.RedactedValue +
					" --cask=" + pluginschema.RedactedValue + " lazydocker"))
		})

		It("keeps a command readable on screen while hiding its secret", func() {
			shown := pluginschema.NewChecker(store).RedactKnownSecrets(ctx,
				plugin+" install --token=ghp_do_not_print_me --env=FOO=bar --registry-password=not-annotated --cask=true lazydocker")
			Expect(shown).To(Equal(
				plugin + " install --token=" + pluginschema.RedactedValue + " --env=FOO=bar --registry-password=not-annotated --cask=true lazydocker"))
		})

		It("hides likely secret flags on screen when the schema cannot be read", func() {
			command := "package-manager-absent install --env=TOKEN=s3cr3t --build-arg=NPM_TOKEN=abc --token=ghp_do_not_print_me --registry-password=hunter2 --add-user --theme=agnoster --author=alice --keyring=gnome"
			Expect(pluginschema.NewChecker(store).RedactKnownSecrets(ctx, command)).To(Equal(
				"package-manager-absent install" +
					" --env=" + pluginschema.RedactedValue +
					" --build-arg=" + pluginschema.RedactedValue +
					" --token=" + pluginschema.RedactedValue +
					" --registry-password=" + pluginschema.RedactedValue +
					" --add-user --theme=agnoster --author=alice --keyring=gnome"))
		})

		It("accepts a block that leaves a required setting to a command's flags", func() {
			findings := pluginschema.NewChecker(store).CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"tap": "sample/tap"},
			})
			Expect(findings).To(BeEmpty())
		})

		It("accepts a flag when a required setting came from the plugin's block", func() {
			// Required settings reach the provider from the block and the
			// command together, so neither alone must carry all of them.
			findings := pluginschema.NewChecker(store).CheckPluginCommand(ctx,
				"applications/development/sample.yaml", "Sample", "linux.install_command",
				plugin+" ensure-installed --cask=true")
			Expect(findings).To(BeEmpty())
		})
	})

	It("reports a provider section whose plugin is not installed as unchecked (#1469)", func() {
		findings := pluginschema.NewChecker(store).CheckProviderSection(ctx, "sample.yaml", "Sample", "install[0].absent", "absent", map[string]any{"image": "x"})
		Expect(findings).To(ConsistOf(And(HaveField("Unvalidated", true), HaveField("Field", "install[0].absent"),
			HaveField("Message", "not checked: plugin package-manager-absent is not installed"))))
	})

	It("accepts installed_ids, which DevEx reads itself, and still refuses a field nobody reads (#1499)", func() {
		section := map[string]any{"installed_ids": []any{"Google.Chrome.EXE"}}
		check := func() []pluginschema.Finding {
			return pluginschema.NewChecker(store).CheckProviderSection(ctx, "sample.yaml", "Sample", "install[0].sample", "sample", section)
		}
		Expect(check()).To(BeEmpty())
		Expect(section).To(HaveKey("installed_ids"))
		section["installed_id"] = "Google.Chrome.EXE"
		Expect(check()).To(ConsistOf(HaveField("Message", ContainSubstring("unknown field"))))
	})

	Describe("a setting the plugin requires", func() {
		It("reports it missing from a section that must be complete", func() {
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			issues := pluginschema.Validate(doc.Item, map[string]any{"registry": map[string]any{}})
			Expect(issues).To(HaveLen(1))
			Expect(issues[0].String()).To(Equal("/registry/url: is required"))
		})

		It("accepts it written in another case, as the plugin decodes it", func() {
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			issues := pluginschema.Validate(doc.Item, map[string]any{
				"registry": map[string]any{"URL": "https://registry.example"},
			})
			Expect(issues).To(BeEmpty())
		})
	})

	Describe("secrets", func() {
		It("never shows a value the plugin marked x-devex-secret", func() {
			shown := pluginschema.NewChecker(store).SecretsOf(ctx, plugin, map[string]any{
				"tap":   "jesseduffield/lazydocker",
				"token": "ghp_do_not_print_me",
			})
			Expect(shown).To(Equal(map[string]any{
				"tap":   "jesseduffield/lazydocker",
				"token": pluginschema.RedactedValue,
			}))
		})

		It("keeps a rejected secret value out of the message that rejects it", func() {
			findings := pluginschema.NewChecker(store).CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"token": 123456},
			})
			Expect(findings).To(HaveLen(1))
			Expect(findings[0].Message).To(Equal("expected string, got " + pluginschema.RedactedValue))
			Expect(findings[0].Message).ToNot(ContainSubstring("123456"))
		})

		It("keeps a rejected secret element out of the message that rejects it", func() {
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			issues := pluginschema.ValidateShape(doc.Settings, map[string]any{
				"token": map[string]any{"nested": "ghp_do_not_print_me"},
			})
			Expect(issues).To(HaveLen(1))
			Expect(issues[0].String()).To(Equal("/token: expected string, got a mapping"))
		})

		It("reads a key the configuration loader lowercased", func() {
			findings := pluginschema.NewChecker(store).CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"apitoken": "ghp_do_not_print_me"},
			})
			Expect(findings).To(BeEmpty())

			shown := pluginschema.NewChecker(store).SecretsOf(ctx, plugin, map[string]any{
				"apitoken": "ghp_do_not_print_me",
			})
			Expect(shown).To(Equal(map[string]any{"apitoken": pluginschema.RedactedValue}))
		})

		It("reports a wrong value inside a secret without naming what is inside", func() {
			findings := pluginschema.NewChecker(store).CheckSettings(ctx, "plugins.yaml", map[string]map[string]any{
				plugin: {"mirrors": []any{"https://one.example"}, "token": "ok"},
			})
			Expect(findings).To(BeEmpty())

			// A list the plugin marked secret is still checked, and what is
			// wrong is reported at the list, not at an element.
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			issues := pluginschema.ValidateShape(doc.Settings, map[string]any{
				"secrets": []any{123456},
			})
			Expect(issues).To(HaveLen(1))
			Expect(issues[0].Pointer).To(Equal("/secrets"))
			Expect(issues[0].Message).To(Equal("does not match what this plugin accepts here"))
		})

		It("finds a secret a hand-written schema declares in an alternative branch", func() {
			// A plugin may publish its own schema instead of one generated
			// from its types, and put a property in a oneOf branch.
			branched := map[string]any{
				"type": "object",
				"oneOf": []any{
					map[string]any{
						"type": "object",
						"properties": map[string]any{
							"token": map[string]any{"type": "string", sdk.AnnotationSecret: true},
						},
					},
					map[string]any{"type": "object", "properties": map[string]any{"tap": map[string]any{"type": "string"}}},
				},
			}
			Expect(pluginschema.SecretFields(branched)).To(Equal(map[string]bool{"token": true}))
			Expect(pluginschema.Redact(branched, map[string]any{"token": "ghp_do_not_print_me"})).
				To(Equal(map[string]any{"token": pluginschema.RedactedValue}))
		})

		It("redacts a whole block whose schema it cannot read", func() {
			shown := pluginschema.NewChecker(store).SecretsOf(ctx, "package-manager-absent", map[string]any{
				"token": "ghp_do_not_print_me",
			})
			Expect(shown).To(Equal(map[string]any{"token": pluginschema.RedactedValue}))
		})

		It("extracts trimmed string and number leaves under secret nodes, skipping empties and booleans", func() {
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())

			raw := `{
				"token": "  ghp_secret_1  ",
				"tap": "public/tap",
				"cask": true,
				"retries": 3,
				"secrets": ["  s1  ", "", "   ", true, false, 9876543210, {"nested": ["deep-val", 42.5, true]}],
				"apiToken": "ghp_secret_2"
			}`
			dec := json.NewDecoder(strings.NewReader(raw))
			dec.UseNumber()
			var decoded any
			Expect(dec.Decode(&decoded)).To(Succeed())

			Expect(pluginschema.SecretValues(doc.Settings, decoded)).To(ConsistOf(
				"ghp_secret_1",
				"ghp_secret_2",
				"s1",
				"9876543210",
				"deep-val",
				"42.5",
			))
		})

		It("falls back to likely secret top-level keys when schema is nil", func() {
			raw := `{
				"api_token": "tok-123",
				"env": ["SECRET=abc", ""],
				"dry_flag": true,
				"tap": "public/tap",
				"pin_secret": 654321,
				"token_enabled": true,
				"token_storage": 1,
				"token_mode": "       1"
			}`
			dec := json.NewDecoder(strings.NewReader(raw))
			dec.UseNumber()
			var decoded any
			Expect(dec.Decode(&decoded)).To(Succeed())

			Expect(pluginschema.SecretValues(nil, decoded)).To(ConsistOf(
				"tok-123",
				"SECRET=abc",
				"654321",
			))
		})
	})

	Describe("sources a plugin will trust", func() {
		It("reports every annotated value with its kind", func() {
			doc, err := store.Load(ctx, plugin)
			Expect(err).ToNot(HaveOccurred())
			sources := pluginschema.Sources(doc.Settings, map[string]any{
				"tap":     "jesseduffield/lazydocker",
				"mirrors": []any{"https://one.example", "https://two.example"},
			})
			Expect(sources).To(ConsistOf(
				pluginschema.Source{Kind: "url", Value: "https://one.example", Pointer: "/mirrors/0"},
				pluginschema.Source{Kind: "url", Value: "https://two.example", Pointer: "/mirrors/1"},
				pluginschema.Source{Kind: "tap", Value: "jesseduffield/lazydocker", Pointer: "/tap"},
			))
		})
	})

	Describe("sources written over several fields (#1470)", func() {
		tools := map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{
			"tool":    map[string]any{"type": "string", "x-devex-source": "tool", "x-devex-source-parts": map[string]any{"prefix": "backend", "options": "backend_options"}},
			"backend": map[string]any{"type": "string"}, "backend_options": map[string]any{"type": "object"},
		}}}
		values := func(tool map[string]any) []string {
			sources := pluginschema.Sources(tools, []any{tool})
			out := make([]string, 0, len(sources))
			for _, source := range sources {
				Expect(source.Kind).To(Equal("tool"))
				Expect(strings.ToLower(source.Pointer)).To(Equal("/0/tool"))
				out = append(out, source.Value)
			}
			return out
		}

		It("joins a tool with its backend and options", func() {
			Expect(values(map[string]any{"tool": "corp/x", "backend": "github"})).To(ConsistOf("github:corp/x"))
			Expect(values(map[string]any{"Tool": "corp/x", "Backend": "ubi", "backend_options": map[string]any{"provider": "gitlab", "exe": "x"}})).
				To(ConsistOf("ubi:corp/x[exe=x,provider=gitlab]"))
			Expect(values(map[string]any{"tool": "corp/x", "backend": "aqua", "Backend": "github"})).
				To(ConsistOf("aqua:corp/x", "github:corp/x"), "the plugin's decoder keeps only one of them")
		})

		DescribeTable("lists only a tool that names a repository", func(tool string, repository bool) {
			Expect(pluginschema.ToolNamesRepository(tool)).To(Equal(repository))
			backend, id, _ := strings.Cut(tool, ":")
			if id != "" && !strings.ContainsAny(tool, "[") {
				Expect(values(map[string]any{"tool": id, "backend": backend})).To(HaveLen(map[bool]int{true: 1}[repository]))
			}
		},
			Entry("plain", "node", false),
			Entry("plain with a version", "node@24", false),
			Entry("npm", "npm:prettier", false),
			Entry("scoped npm", "npm:@corp/tool", false),
			Entry("scoped npm with a version", "npm:@corp/tool@1", false),
			Entry("pipx", "pipx:aider-chat[python=3.12]@latest", false),
			Entry("cargo", "cargo:eza", false),
			Entry("github", "github:corp/x@1", true),
			Entry("ubi", "ubi:corp/x", true),
			Entry("aqua", "aqua:corp/x", true),
			Entry("go", "go:github.com/corp/x/cmd/x", true),
			Entry("pipx from GitHub", "pipx:corp/x", true),
			Entry("npm from GitHub", "npm:corp/x", true),
			Entry("a backend DevEx doesn't know", "spm:corp/x", true),
		)

		It("lists the URLs in a map of settings", func() {
			settings := map[string]any{"type": "object", "x-devex-source": "url", "additionalProperties": map[string]any{}}
			Expect(pluginschema.Sources(settings, map[string]any{"node.mirror_url": "https://a.example", "jobs": 4, "urls": []any{"https://b.example"}})).To(Equal([]pluginschema.Source{
				{Kind: "url", Value: "https://a.example", Pointer: "/node.mirror_url"},
				{Kind: "url", Value: "https://b.example", Pointer: "/urls/0"},
			}))
		})
	})

	Describe("the settings sent to a plugin", func() {
		It("keeps the plugin's own keys and drops the ones the CLI reads", func() {
			Expect(pluginschema.ProviderSettings(map[string]any{"tap": "a", "enabled": false})).
				To(Equal(map[string]any{"tap": "a"}))
			Expect(pluginschema.ProviderSettings(map[string]any{"enabled": true})).To(BeNil())
			Expect(pluginschema.ProviderSettings(nil)).To(BeNil())
		})

		It("reads enabled: false as a plugin the user turned off", func() {
			Expect(pluginschema.Disabled(map[string]any{"enabled": false})).To(BeTrue())
			Expect(pluginschema.Disabled(map[string]any{"enabled": "false"})).To(BeTrue())
			Expect(pluginschema.Disabled(map[string]any{"enabled": true})).To(BeFalse())
			Expect(pluginschema.Disabled(nil)).To(BeFalse())
		})
	})
})
