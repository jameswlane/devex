package mcpserver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// A manually expired request reports DeadlineExceeded just like context.WithTimeout.
type requestDeadline struct{ context.Context }

func (d requestDeadline) Err() error { return context.Cause(d.Context) }

// spyPluginSchemaChecker detects both schema validation calls (which
// validate_config must never invoke) and HasSources calls (which plan_install
// continues to invoke on the server's settings).
type spyPluginSchemaChecker struct {
	base            *pluginschema.Checker
	checkCalls      atomic.Int32
	hasSourcesCalls atomic.Int32
	hasSourcesVal   bool
}

func (s *spyPluginSchemaChecker) CheckSettings(ctx context.Context, file string, blocks map[string]map[string]any) []pluginschema.Finding {
	s.checkCalls.Add(1)
	return s.base.CheckSettings(ctx, file, blocks)
}

func (s *spyPluginSchemaChecker) CheckPluginCommand(ctx context.Context, file, app, field, command string) []pluginschema.Finding {
	s.checkCalls.Add(1)
	return s.base.CheckPluginCommand(ctx, file, app, field, command)
}

func (s *spyPluginSchemaChecker) CheckProviderSection(ctx context.Context, file, app, field, provider string, section map[string]any) []pluginschema.Finding {
	s.checkCalls.Add(1)
	return s.base.CheckProviderSection(ctx, file, app, field, provider, section)
}

func (s *spyPluginSchemaChecker) HasSources(_ context.Context, _ string, _, _ map[string]any) (bool, bool) {
	s.hasSourcesCalls.Add(1)
	return s.hasSourcesVal, true
}

type spyPluginSource struct {
	installedCalls atomic.Int32
	runCalls       atomic.Int32
	plugins        map[string]sdk.PluginMetadata
}

func (s *spyPluginSource) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	s.installedCalls.Add(1)
	return s.plugins
}

func (s *spyPluginSource) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	s.runCalls.Add(1)
	return sdk.Response{}, fmt.Errorf("unexpected plugin execution")
}

// readOnlyTools lists every tool the server registers.
var readOnlyTools = []string{"list_apps", "detect_platform", "get_status", "validate_config", "plan_install"}

// mutatingTools lists the tools registered only with mutations enabled.
var mutatingTools = []string{"prepare_install", "install_apps", "prepare_uninstall", "uninstall_apps"}

var _ = Describe("Read-only MCP server", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}}))
	})

	var (
		ctx      context.Context
		settings config.CrossPlatformSettings
		options  mcpserver.Options
	)

	BeforeEach(func() {
		ctx = context.Background()
		viper.Reset()
		DeferCleanup(viper.Reset)
		settings = config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), Catalog: &catalog.Result{}}
		Expect(config.LoadCatalogOffline(ctx, settings)).To(Succeed())
		options = mcpserver.Options{
			Version:  "test",
			Settings: settings,
			DetectPlatform: func(context.Context) (*platform.Platform, error) {
				return &platform.Platform{OS: "linux", Distribution: "ubuntu", Architecture: "amd64", PackageManagers: []string{"apt"}}, nil
			},
		}
	})

	connect := func() *mcp.ClientSession {
		server := mcpserver.New(options)
		serverTransport, clientTransport := mcp.NewInMemoryTransports()
		serverSession, err := server.Connect(ctx, serverTransport, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(serverSession.Close)
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0"}, nil)
		session, err := client.Connect(ctx, clientTransport, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(session.Close)
		return session
	}

	call := func(session *mcp.ClientSession, name string, args any) (*mcp.CallToolResult, error) {
		return session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	}

	structured := func(result *mcp.CallToolResult, target any) {
		Expect(result.IsError).To(BeFalse(), "tool error: %v", result.Content)
		data, err := json.Marshal(result.StructuredContent)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal(data, target)).To(Succeed())
	}

	toolErrorText := func(result *mcp.CallToolResult) string {
		Expect(result.IsError).To(BeTrue())
		Expect(result.Content).NotTo(BeEmpty())
		text, ok := result.Content[0].(*mcp.TextContent)
		Expect(ok).To(BeTrue())
		return text.Text
	}

	It("advertises only read-only tools with schemas and the effective configuration resource", func() {
		session := connect()

		tools, err := session.ListTools(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		names := make([]string, 0, len(tools.Tools))
		for _, tool := range tools.Tools {
			names = append(names, tool.Name)
			Expect(tool.Annotations).NotTo(BeNil())
			Expect(tool.Annotations.ReadOnlyHint).To(BeTrue(), tool.Name)
			Expect(tool.InputSchema).NotTo(BeNil(), tool.Name)
			Expect(tool.OutputSchema).NotTo(BeNil(), tool.Name)
		}
		Expect(names).To(ConsistOf(readOnlyTools))

		resources, err := session.ListResources(ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(resources.Resources).To(HaveLen(1))
		Expect(resources.Resources[0].URI).To(Equal(mcpserver.EffectiveConfigURI))
		Expect(resources.Resources[0].MIMEType).To(Equal("application/json"))
	})

	DescribeTable("rejects mutating tools by name",
		func(name string) {
			_, err := call(connect(), name, map[string]any{"apps": []string{"git"}})
			Expect(err).To(MatchError(ContainSubstring("unknown tool")))
		},
		Entry("install_apps", "install_apps"),
		Entry("uninstall_apps", "uninstall_apps"),
		Entry("run_plugin", "run_plugin"),
	)

	It("lists bundled applications with a search filter, a cap and truncation", func() {
		session := connect()

		result, err := call(session, "list_apps", map[string]any{"search": "git", "limit": 1})
		Expect(err).NotTo(HaveOccurred())
		var out mcpserver.ListAppsOutput
		structured(result, &out)

		Expect(out.Kind).To(Equal("available"))
		Expect(out.Available).To(HaveLen(1))
		Expect(out.Total).To(BeNumerically(">", 1))
		Expect(out.Truncated).To(BeTrue())
	})

	It("includes a skipped application's unknown platform in list_apps", func() {
		options.Settings.ApplicationOverrides = []types.CrossPlatformApp{{Name: "typo-app", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"ubunut"}}}}}
		result, err := call(connect(), "list_apps", map[string]any{})
		Expect(err).NotTo(HaveOccurred())
		var out mcpserver.ListAppsOutput
		structured(result, &out)
		Expect(out.Warnings).To(ConsistOf(And(ContainSubstring("typo-app"), ContainSubstring("ubunut"))))
	})

	It("lists categories", func() {
		result, err := call(connect(), "list_apps", map[string]any{"kind": "categories"})
		Expect(err).NotTo(HaveOccurred())
		var out mcpserver.ListAppsOutput
		structured(result, &out)
		Expect(out.Categories).NotTo(BeEmpty())
		Expect(out.Available).To(BeEmpty())
	})

	DescribeTable("rejects invalid list requests before doing any work",
		func(args map[string]any, message string) {
			result, err := call(connect(), "list_apps", args)
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(ContainSubstring(message))
		},
		Entry("unknown kind", map[string]any{"kind": "everything"}, "invalid_request: kind must be"),
		Entry("limit too large", map[string]any{"limit": mcpserver.MaxListLimit + 1}, "invalid_request: limit must be"),
		Entry("negative limit", map[string]any{"limit": -1}, "invalid_request: limit must be"),
		Entry("oversized search", map[string]any{"search": strings.Repeat("a", mcpserver.MaxTextLength+1)}, "invalid_request: search must be"),
	)

	It("rejects arguments of the wrong type through the input schema", func() {
		result, err := call(connect(), "list_apps", map[string]any{"limit": "ten"})
		// The SDK reports schema validation failures as a protocol error or a
		// tool error result depending on where validation fails.
		if err == nil {
			Expect(result.IsError).To(BeTrue())
		}
	})

	It("detects the platform", func() {
		result, err := call(connect(), "detect_platform", map[string]any{})
		Expect(err).NotTo(HaveOccurred())
		var out platform.Platform
		structured(result, &out)
		Expect(out.Distribution).To(Equal("ubuntu"))
		Expect(out.PackageManagers).To(ConsistOf("apt"))
	})

	It("reports an empty status for an empty home without probing the system", func() {
		result, err := call(connect(), "get_status", map[string]any{})
		Expect(err).NotTo(HaveOccurred())
		var out mcpserver.StatusOutput
		structured(result, &out)
		Expect(out.Apps).To(BeEmpty())
	})

	It("reports status for a known application as unknown instead of probing it", func() {
		result, err := call(connect(), "get_status", map[string]any{"apps": []string{"git"}})
		Expect(err).NotTo(HaveOccurred())
		var out mcpserver.StatusOutput
		structured(result, &out)
		Expect(out.Apps).To(HaveLen(1))
		Expect(out.Apps[0].Status).To(Equal("unknown"))
	})

	It("returns a categorized error for unknown applications", func() {
		result, err := call(connect(), "get_status", map[string]any{"apps": []string{"not-a-devex-application"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(toolErrorText(result)).To(HavePrefix("not_found:"))
	})

	It("rejects oversized name lists", func() {
		names := make([]string, mcpserver.MaxNames+1)
		for i := range names {
			names[i] = "git"
		}
		result, err := call(connect(), "plan_install", map[string]any{"apps": names})
		Expect(err).NotTo(HaveOccurred())
		Expect(toolErrorText(result)).To(ContainSubstring("invalid_request: apps may name at most"))
	})

	It("validates the configuration", func() {
		result, err := call(connect(), "validate_config", map[string]any{"strict": true})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsError).To(BeFalse())
		var out mcpserver.ValidateOutput
		structured(result, &out)
		Expect(out.Valid).To(BeTrue())
		Expect(out.Diagnostics).To(BeEmpty())
		Expect(out.PluginSchemasChecked).To(BeFalse())
	})

	Describe("validate_config plugin sections (#1538)", func() {
		writeUserFile := func(rel, content string) string {
			testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
			file := filepath.Join(settings.GetUserConfigDir(), filepath.FromSlash(rel))
			Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
			Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
			return file
		}

		validate := func(session *mcp.ClientSession, strict bool) (mcpserver.ValidateOutput, string) {
			result, err := call(session, "validate_config", map[string]any{"strict": strict})
			Expect(err).NotTo(HaveOccurred())
			var out mcpserver.ValidateOutput
			structured(result, &out)
			raw, err := json.Marshal(result.StructuredContent)
			Expect(err).NotTo(HaveOccurred())
			return out, string(raw)
		}

		It("documents in tool metadata and output schema that plugin sections are not checked", func() {
			tools, err := connect().ListTools(ctx, nil)
			Expect(err).NotTo(HaveOccurred())
			var validateTool *mcp.Tool
			for _, tool := range tools.Tools {
				if tool.Name == "validate_config" {
					validateTool = tool
					break
				}
			}
			Expect(validateTool).NotTo(BeNil())
			Expect(validateTool.Description).To(And(
				ContainSubstring("does not run plugins"),
				ContainSubstring("devex config validate"),
			))
			schemaJSON, err := json.Marshal(validateTool.OutputSchema)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(schemaJSON)).To(And(
				ContainSubstring("plugin_schemas_checked"),
				ContainSubstring("devex config validate"),
			))
		})

		It("reports the issue's invalid plugin section as error with strict and warning without strict", func() {
			writeUserFile("applications/tools/ee.yaml", "name: ee\ndescription: x\ncategory: tools\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [ee]\n      not_a_field: true\n      token: SECRET_APT_CANARY\n")
			session := connect()

			strictOut, strictRaw := validate(session, true)
			Expect(strictOut.Valid).To(BeFalse())
			Expect(strictOut.Errors).To(Equal(1))
			Expect(strictOut.PluginSchemasChecked).To(BeFalse())
			Expect(strictOut.Diagnostics).To(ContainElement(And(
				HaveField("Severity", agentapi.SeverityError),
				HaveField("Category", agentapi.CategoryPluginUnvalidated),
				HaveField("File", And(HavePrefix("~"), HaveSuffix("ee.yaml"))),
				HaveField("Field", "ee install[0].apt"),
				HaveField("Message", And(ContainSubstring("does not run plugins"), ContainSubstring("devex config validate"))),
			)))
			Expect(strictRaw).NotTo(ContainSubstring("SECRET_APT_CANARY"))
			Expect(strictRaw).NotTo(ContainSubstring(filepath.Base(settings.HomeDir) + string(filepath.Separator)))

			normalOut, _ := validate(session, false)
			Expect(normalOut.Valid).To(BeTrue())
			Expect(normalOut.Warnings).To(Equal(1))
			Expect(normalOut.Diagnostics).To(ContainElement(And(
				HaveField("Severity", agentapi.SeverityWarning),
				HaveField("Category", agentapi.CategoryPluginUnvalidated),
				HaveField("Field", "ee install[0].apt"),
			)))
		})

		DescribeTable("reports every user-written plugin section as warning normally and error with strict",
			func(setup func(), wantField, secret string) {
				setup()
				session := connect()

				normalOut, normalRaw := validate(session, false)
				Expect(normalOut.Valid).To(BeTrue())
				Expect(normalOut.Diagnostics).To(ContainElement(And(
					HaveField("Severity", agentapi.SeverityWarning),
					HaveField("Category", agentapi.CategoryPluginUnvalidated),
					HaveField("File", HavePrefix("~")),
					HaveField("Field", wantField),
				)))
				if secret != "" {
					Expect(normalRaw).NotTo(ContainSubstring(secret))
				}

				strictOut, strictRaw := validate(session, true)
				Expect(strictOut.Valid).To(BeFalse())
				Expect(strictOut.Diagnostics).To(ContainElement(And(
					HaveField("Severity", agentapi.SeverityError),
					HaveField("Category", agentapi.CategoryPluginUnvalidated),
					HaveField("File", HavePrefix("~")),
					HaveField("Field", wantField),
				)))
				if secret != "" {
					Expect(strictRaw).NotTo(ContainSubstring(secret))
				}
			},
			Entry("an install option for another OS",
				func() {
					writeUserFile("applications/tools/mac-only.yaml", "name: mac-only\ndescription: x\ncategory: tools\ninstall:\n  - provider: brew\n    platforms: [macos]\n    brew:\n      packages: [mac-only]\n      api_key: SECRET_MAC_CANARY\n")
				},
				"mac-only install[0].brew", "SECRET_MAC_CANARY",
			),
			Entry("a plugins: block for another platform with a secret",
				func() {
					writeUserFile("plugins.yaml", "plugins:\n  package-manager-winget:\n    enabled: false\n    token: SECRET_PLUGIN_CANARY\n")
				},
				"plugins.package-manager-winget", "SECRET_PLUGIN_CANARY",
			),
			Entry("a plugin command with flags",
				func() {
					writeUserFile("applications/tools/docker-custom.yaml", "name: docker-custom\ndescription: x\ncategory: tools\ninstall:\n  - provider: plugin\n    platforms: [linux]\n    plugin:\n      packages: [package-manager-docker, ensure-installed]\n      options:\n        flags: [--add-user]\n        uninstall_command: package-manager-docker remove-engine --token=SECRET_FLAG_CANARY\n")
				},
				"docker-custom install[0].plugin.packages", "SECRET_FLAG_CANARY",
			),
			Entry("an applications list entry in config.yaml",
				func() {
					testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
					cfgFile := filepath.Join(settings.HomeDir, "config.yaml")
					Expect(os.WriteFile(cfgFile, []byte("applications:\n  - name: inline-app\n    description: x\n    category: tools\n    install:\n      - provider: apt\n        platforms: [linux]\n        apt:\n          packages: [inline-app]\n          secret_field: SECRET_INLINE_CANARY\n"), 0o600)).To(Succeed())
					viper.SetConfigFile(cfgFile)
					Expect(viper.ReadInConfig()).To(Succeed())
				},
				"inline-app install[0].apt", "SECRET_INLINE_CANARY",
			),
		)

		It("still reports plugin command flag parse errors that need no plugin", func() {
			writeUserFile("applications/tools/bad-flag.yaml", "name: bad-flag\ndescription: x\ncategory: tools\ninstall:\n  - provider: plugin\n    platforms: [linux]\n    plugin:\n      packages: [package-manager-docker, ensure-installed]\n      options:\n        flags: [--dry-run, --dry-run]\n")
			out, _ := validate(connect(), false)
			Expect(out.Valid).To(BeFalse())
			Expect(out.Diagnostics).To(ContainElement(And(
				HaveField("Severity", agentapi.SeverityError),
				HaveField("Category", agentapi.CategoryPluginSchema),
				HaveField("Field", "bad-flag install[0].plugin.packages"),
				HaveField("Message", ContainSubstring("--dry-run given more than once")),
			)))
		})

		It("keeps a shipped configuration without user plugin sections valid under strict", func() {
			testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
			Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
			out, _ := validate(connect(), true)
			Expect(out.Valid).To(BeTrue())
			Expect(out.Diagnostics).To(BeEmpty())
		})

		It("never runs plugins during validate_config and leaves plan_install unchanged", func() {
			writeUserFile("applications/tools/ee.yaml", "name: ee\ndescription: x\ncategory: tools\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [ee]\n")
			writeUserFile("plugins.yaml", "plugins:\n  package-manager-apt:\n    extra: true\n")

			fakeBin := filepath.Join(settings.HomeDir, "devex-plugin-package-manager-apt")
			Expect(os.WriteFile(fakeBin, []byte("not-executed"), 0o600)).To(Succeed())
			source := &spyPluginSource{plugins: map[string]sdk.PluginMetadata{
				"package-manager-apt": {
					PluginInfo: sdk.PluginInfo{Name: "package-manager-apt", Version: "1.0.0", APIVersion: sdk.APIVersion},
					Path:       fakeBin,
				},
			}}
			spy := &spyPluginSchemaChecker{
				base:          pluginschema.NewChecker(pluginschema.NewStore(settings.HomeDir, source)),
				hasSourcesVal: true,
			}
			options.Settings.PluginSchemas = spy
			session := connect()

			out, _ := validate(session, true)
			Expect(out.Valid).To(BeFalse())
			Expect(spy.checkCalls.Load()).To(Equal(int32(0)), "validate_config must not call the server's plugin schema checker")
			Expect(source.installedCalls.Load()).To(Equal(int32(0)), "validate_config must not inspect installed plugins")
			Expect(source.runCalls.Load()).To(Equal(int32(0)), "validate_config must not run any plugin")

			// plan_install still uses the server's original settings (including
			// PluginSchemas.HasSources), unaffected by validate_config's copy.
			planResult, err := call(session, "plan_install", map[string]any{"apps": []string{"git"}})
			Expect(err).NotTo(HaveOccurred())
			var plan agentapi.Plan
			structured(planResult, &plan)
			Expect(plan.Apps).To(HaveLen(1))
			Expect(plan.Apps[0].Effects).To(ContainElement("package_sources"))
			Expect(spy.hasSourcesCalls.Load()).To(BeNumerically(">", 0), "plan_install must keep using the server's settings.PluginSchemas")
		})

		It("never invokes the installed-plugin provider loader during validate_config and reports unknown providers as provider_unchecked plus plugin_unvalidated", func() {
			DeferCleanup(providers.UnpinForTesting())
			var installedCalls atomic.Int32
			aptMeta := sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{Name: "package-manager-apt", Provides: []string{"apt"}},
				Platforms:  []string{"linux"},
				Type:       providers.PackageManagerType,
			}
			localMeta := sdk.PluginMetadata{
				PluginInfo: sdk.PluginInfo{Name: "package-manager-localpm", Provides: []string{"localpm"}},
				Platforms:  []string{"linux"},
				Type:       providers.PackageManagerType,
			}
			providers.SetIndex(map[string]sdk.PluginMetadata{aptMeta.Name: aptMeta})
			providers.SetInstalledLoader(func() (map[string]sdk.PluginMetadata, error) {
				installedCalls.Add(1)
				return map[string]sdk.PluginMetadata{localMeta.Name: localMeta}, nil
			})
			DeferCleanup(func() {
				providers.SetInstalledLoader(nil)
				bootstrap.ReloadProvidersForTesting()
			})

			writeUserFile("applications/tools/local-app.yaml", "name: local-app\ndescription: x\ncategory: tools\ninstall:\n  - provider: localpm\n    platforms: [linux]\n    localpm:\n      packages: [local-app]\n")
			session := connect()

			normalOut, _ := validate(session, false)
			Expect(installedCalls.Load()).To(Equal(int32(0)), "validate_config must not invoke the installed-plugin loader")
			Expect(normalOut.Valid).To(BeTrue())
			Expect(normalOut.Diagnostics).To(ContainElements(
				And(
					HaveField("Severity", agentapi.SeverityWarning),
					HaveField("Category", agentapi.CategoryProviderUnchecked),
					HaveField("Message", And(ContainSubstring("validate_config does not run plugins"), ContainSubstring("devex config validate"))),
				),
				And(
					HaveField("Severity", agentapi.SeverityWarning),
					HaveField("Category", agentapi.CategoryPluginUnvalidated),
					HaveField("Field", "local-app install[0].localpm"),
				),
			))
			Expect(normalOut.Diagnostics).NotTo(ContainElement(HaveField("Category", config.CategoryInstallMethodUnknown)))

			strictOut, _ := validate(session, true)
			Expect(installedCalls.Load()).To(Equal(int32(0)))
			Expect(strictOut.Valid).To(BeFalse())
			Expect(strictOut.Diagnostics).To(ContainElements(
				And(HaveField("Severity", agentapi.SeverityError), HaveField("Category", agentapi.CategoryProviderUnchecked)),
				And(HaveField("Severity", agentapi.SeverityError), HaveField("Category", agentapi.CategoryPluginUnvalidated), HaveField("Field", "local-app install[0].localpm")),
			))

			// Outside validate_config, lookups still invoke the installed loader.
			p, ok := providers.Lookup("localpm")
			Expect(ok).To(BeTrue())
			Expect(p.Plugin).To(Equal("package-manager-localpm"))
			Expect(installedCalls.Load()).To(Equal(int32(1)))
		})

		It("reports a provider as unchecked, not only under strict, when there is no provider list either", func() {
			DeferCleanup(providers.UnpinForTesting())
			DeferCleanup(bootstrap.ReloadProvidersForTesting)
			providers.SetIndex(nil)
			// The empty section leaves nothing else to report about this step.
			writeUserFile("applications/tools/local-app.yaml", "name: local-app\ndescription: x\ncategory: tools\ninstall:\n  - provider: localpm\n    platforms: [linux]\n    localpm: {}\n")
			session := connect()
			for strict, severity := range map[bool]config.Severity{false: agentapi.SeverityWarning, true: agentapi.SeverityError} {
				out, _ := validate(session, strict)
				Expect(out.Valid).To(Equal(!strict))
				Expect(out.Diagnostics).To(ContainElement(And(
					HaveField("Severity", severity),
					HaveField("Category", agentapi.CategoryProviderUnchecked),
					HaveField("Message", ContainSubstring("no provider list is available")),
				)))
			}
		})

		// userApp writes a catalog file for one application with these install options.
		userApp := func(name, install string) func() {
			return func() {
				writeUserFile("applications/tools/"+name+".yaml", "name: "+name+"\ndescription: x\ncategory: tools\ninstall:\n"+install)
			}
		}

		// inlinePlugin loads a config file whose applications list has one plugin step with this option.
		inlinePlugin := func(option string) func() {
			return func() {
				testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
				cfgFile := filepath.Join(settings.HomeDir, "config.yaml")
				Expect(os.WriteFile(cfgFile, []byte("applications:\n  - name: inline-plugin\n    install:\n      - provider: plugin\n        platforms: [linux]\n        plugin:\n          packages: [package-manager-docker, ensure-installed]\n          options:\n            "+option+"\n"), 0o600)).To(Succeed())
				viper.SetConfigFile(cfgFile)
				Expect(viper.ReadInConfig()).To(Succeed())
			}
		}

		DescribeTable("diagnostics name the field, not the value",
			func(setup func(), wantField string) {
				const dummyValue = "DUMMY_CONFIG_VALUE_999"
				setup()
				out, raw := validate(connect(), true)
				Expect(out.Valid).To(BeFalse())
				Expect(out.Diagnostics).To(ContainElement(HaveField("Field", ContainSubstring(wantField))))
				Expect(raw).NotTo(ContainSubstring(dummyValue))
			},
			Entry("custom YAML tag in packages", userApp("tagged", "  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [!custom DUMMY_CONFIG_VALUE_999]\n"), ""),
			Entry("inline plugin uninstall_command with bad @minVersion and flag value", inlinePlugin("uninstall_command: package-manager-docker@badver remove-engine --flag=DUMMY_CONFIG_VALUE_999"), "install[0].plugin.options.uninstall_command"),
			Entry("inline plugin upgrade_command with bad @minVersion and flag value", inlinePlugin("upgrade_command: package-manager-docker@badver upgrade-engine --flag=DUMMY_CONFIG_VALUE_999"), "install[0].plugin.options.upgrade_command"),
			Entry("plugin command with a value as its minimum version", userApp("bad-version", "  - provider: plugin\n    platforms: [linux]\n    plugin:\n      packages: [package-manager-docker, ensure-installed]\n      options:\n        uninstall_command: package-manager-docker@DUMMY_CONFIG_VALUE_999 remove-engine\n"), "install[0].plugin.options.uninstall_command"),
			Entry("invalid platform version constraint", userApp("bad-constraint", "  - provider: apt\n    platforms: ['ubuntu@DUMMY_CONFIG_VALUE_999']\n    apt:\n      packages: [bad-constraint]\n"), "install[0].platforms[0]"),
			Entry("plugin command with invalid --scope value", userApp("bad-scope-flag", "  - provider: plugin\n    platforms: [linux]\n    plugin:\n      packages: [package-manager-docker, ensure-installed]\n      options:\n        uninstall_command: package-manager-docker remove-engine --scope=DUMMY_CONFIG_VALUE_999\n"), "install[0].plugin.options.uninstall_command"),
			Entry("invalid install option scope", userApp("bad-scope", "  - provider: apt\n    platforms: [linux]\n    scope: DUMMY_CONFIG_VALUE_999\n    apt:\n      packages: [bad-scope]\n"), "install[0].scope"),
			Entry("invalid platform specification", userApp("bad-platform", "  - provider: apt\n    platforms: [linux/DUMMY_CONFIG_VALUE_999]\n    apt:\n      packages: [bad-platform]\n"), "install[0].platforms[0]"),
			Entry("invalid package identifier", userApp("bad-pkg", "  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [\"pkg;DUMMY_CONFIG_VALUE_999\"]\n"), "install[0]"),
			Entry("invalid option flag value with no option", userApp("bad-optval", "  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [demo]\n      options:\n        flags: [DUMMY_CONFIG_VALUE_999]\n"), "install[0]"),
			Entry("disallowed shell hook containing a value", userApp("bad-hook", "  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [demo]\n    hooks:\n      post_install:\n        - shell: echo DUMMY_CONFIG_VALUE_999 >> ~/.bashrc\n"), "install[0].hooks"),
		)

		It("reflects files added, changed, and removed during an MCP session over startup catalog and overrides", func() {
			testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
			session := connect()

			// Fresh session with only bundled catalog is valid under strict.
			initialOut, _ := validate(session, true)
			Expect(initialOut.Valid).To(BeTrue())
			Expect(initialOut.Diagnostics).To(BeEmpty())

			// Adding a user override for a catalog app (git) during the session is detected.
			overridePath := writeUserFile("applications/tools/git.yaml", "name: git\ndescription: custom\ncategory: tools\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [git]\n      custom_field: true\n")
			addedOut, _ := validate(session, true)
			Expect(addedOut.Valid).To(BeFalse())
			Expect(addedOut.Diagnostics).To(ContainElement(And(
				HaveField("Severity", agentapi.SeverityError),
				HaveField("Category", agentapi.CategoryPluginUnvalidated),
				HaveField("Field", "git install[0].apt"),
			)))

			// Changing the override during the session updates the diagnostics.
			Expect(os.WriteFile(overridePath, []byte("name: git\ndescription: custom\ncategory: tools\ninstall:\n  - provider: brew\n    platforms: [macos]\n    brew:\n      packages: [git]\n      custom_brew: true\n"), 0o600)).To(Succeed())
			changedOut, _ := validate(session, true)
			Expect(changedOut.Valid).To(BeFalse())
			Expect(changedOut.Diagnostics).To(ContainElement(HaveField("Field", "git install[0].brew")))
			Expect(changedOut.Diagnostics).NotTo(ContainElement(HaveField("Field", "git install[0].apt")))

			// Removing the override during the session restores strict validity.
			Expect(os.Remove(overridePath)).To(Succeed())
			removedOut, _ := validate(session, true)
			Expect(removedOut.Valid).To(BeTrue())
			Expect(removedOut.Diagnostics).To(BeEmpty())
		})

		It("reports unchecked plugin sections for later inline entries and entries failing app.Validate", func() {
			testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
			cfgFile := filepath.Join(settings.HomeDir, "config.yaml")
			Expect(os.WriteFile(cfgFile, []byte("applications:\n  - name: bad-entry\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [bad-entry]\n  - name: valid-second\n    install:\n      - provider: apt\n        platforms: [linux]\n        apt:\n          packages: [valid-second]\n  - name: win-only\n    install:\n      - provider: winget\n        platforms: [windows]\n        winget:\n          packages: [Win.Only]\n"), 0o600)).To(Succeed())
			viper.SetConfigFile(cfgFile)
			Expect(viper.ReadInConfig()).To(Succeed())

			out, _ := validate(connect(), true)
			Expect(out.Valid).To(BeFalse())
			Expect(out.Diagnostics).To(ContainElements(
				HaveField("Field", "applications[0].install[0].nonsense"),
				And(HaveField("Category", agentapi.CategoryPluginUnvalidated), HaveField("Field", "valid-second install[0].apt")),
				And(HaveField("Category", agentapi.CategoryPluginUnvalidated), HaveField("Field", "win-only install[0].winget")),
			))
		})
	})

	It("plans an install without executing anything", func() {
		result, err := call(connect(), "plan_install", map[string]any{"apps": []string{"git"}})
		Expect(err).NotTo(HaveOccurred())
		var plan struct {
			Apps []struct {
				Name   string `json:"name"`
				Method string `json:"method"`
			} `json:"apps"`
			DependencyOrder []string `json:"dependency_order"`
		}
		structured(result, &plan)
		Expect(plan.Apps).To(HaveLen(1))
		Expect(plan.Apps[0].Name).To(Equal("git"))
		Expect(plan.DependencyOrder).To(Equal([]string{"git"}))
	})

	It("serves the effective configuration without scripts, commands or secrets", func() {
		viper.Set("applications", []any{map[string]any{
			"name":        "canary-app",
			"description": "A test application",
			"category":    "Testing",
			"default":     true,
			"install": []any{map[string]any{
				"provider":  "curlpipe",
				"platforms": []any{"linux"},
				"curlpipe": map[string]any{
					"url": "https://example.invalid/install.sh?token=SECRET_CANARY_VALUE",
					"options": map[string]any{
						"uninstall_command": "rm -rf SECRET_CANARY_VALUE",
					},
				},
			}},
		}})
		session := connect()

		resource, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpserver.EffectiveConfigURI})
		Expect(err).NotTo(HaveOccurred())
		Expect(resource.Contents).To(HaveLen(1))
		Expect(resource.Contents[0].MIMEType).To(Equal("application/json"))
		Expect(resource.Contents[0].Text).To(ContainSubstring("canary-app"))
		Expect(resource.Contents[0].Text).NotTo(ContainSubstring("SECRET_CANARY_VALUE"))

		result, err := call(session, "list_apps", map[string]any{"search": "canary"})
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(result)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("SECRET_CANARY_VALUE"))
	})

	It("refuses resources outside the effective configuration", func() {
		session := connect()
		for _, uri := range []string{"file:///etc/passwd", "devex://config/raw", "devex://config/effective/../raw"} {
			_, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
			Expect(err).To(HaveOccurred(), uri)
		}
	})

	It("ends a request at its deadline", func() {
		options.RequestTimeout = 20 * time.Millisecond
		options.DetectPlatform = func(ctx context.Context) (*platform.Platform, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}

		result, err := call(connect(), "detect_platform", map[string]any{})

		Expect(err).NotTo(HaveOccurred())
		Expect(toolErrorText(result)).To(HavePrefix("timeout:"))
	})

	It("ends the first provider index fetch at the request's deadline (#930)", func(spec SpecContext) {
		testhelper.SetProfileEnv(GinkgoT(), GinkgoT().TempDir())
		DeferCleanup(providers.UnpinForTesting())
		// Expire the request only once its first lookup reaches the registry.
		deadlines := make(chan context.CancelCauseFunc, 1)
		options.RequestTimeout = time.Minute
		options.SetRequestTimer(func(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
			deadline, cancel := context.WithTimeout(parent, timeout)
			request, expire := context.WithCancelCause(deadline)
			deadlines <- expire
			return requestDeadline{request}, cancel
		})
		cancelled := make(chan bool, 1)
		var fetches atomic.Int32
		registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fetches.Add(1)
			select {
			case expire := <-deadlines:
				expire(context.DeadlineExceeded)
			default:
				// An unexpected retry has no new request deadline.
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			select {
			case <-r.Context().Done():
				cancelled <- true
			case <-time.After(20 * time.Second): // below the fetch's own 30s timeout
				cancelled <- false
			}
		}))
		DeferCleanup(registry.Close)
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry.URL)
		bootstrap.ReloadProvidersForTesting()
		DeferCleanup(bootstrap.ReloadProvidersForTesting)
		session := connect()

		checkCancellation := func(name string) {
			GinkgoHelper()
			var stopped bool
			Eventually(spec, cancelled).Should(Receive(&stopped))
			Expect(stopped).To(BeTrue(), "%s must not wait out the fetch's own 30s timeout", name)
		}
		for i, tool := range []string{"validate_config", "plan_install", "list_apps", "get_status"} {
			result, err := call(session, tool, map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(HavePrefix("timeout:"), tool)
			checkCancellation(tool)
			// A timed-out fetch caches nothing, so each request reads the
			// index again instead of seeing no providers.
			Expect(fetches.Load()).To(Equal(int32(i+1)), tool)
		}
		_, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpserver.EffectiveConfigURI})
		Expect(err).To(MatchError(ContainSubstring("timeout")), "the effective configuration read")
		checkCancellation(mcpserver.EffectiveConfigURI)
	}, SpecTimeout(2*time.Minute))

	It("stops a request when the client cancels it", func() {
		started := make(chan struct{})
		options.DetectPlatform = func(ctx context.Context) (*platform.Platform, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		session := connect()
		callCtx, cancel := context.WithCancel(ctx)
		go func() {
			<-started
			cancel()
		}()

		_, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: "detect_platform", Arguments: map[string]any{}})

		Expect(err).To(HaveOccurred())
	})

	Context("when a request is queued behind a slow request", func() {
		var (
			release                       chan struct{}
			started                       chan struct{}
			queuedStarted, queuedFinished chan struct{}
			calls                         atomic.Int32
		)

		BeforeEach(func() {
			release = make(chan struct{})
			started = make(chan struct{})
			calls.Store(0)
			queuedStarted, queuedFinished = make(chan struct{}), make(chan struct{})
			var requests atomic.Int32
			options.SetRequestTimer(func(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
				// Only the queued request needs the short deadline.
				if requests.Add(1) != 2 {
					return context.WithTimeout(parent, time.Minute)
				}
				request, cancel := context.WithTimeout(parent, timeout)
				close(queuedStarted)
				return request, func() {
					cancel()
					close(queuedFinished)
				}
			})
			options.DetectPlatform = func(context.Context) (*platform.Platform, error) {
				if calls.Add(1) == 1 {
					close(started)
					// Hold the slot until the spec releases it.
					<-release
				}
				return &platform.Platform{OS: "linux"}, nil
			}
		})

		holdFirst := func(spec SpecContext, session *mcp.ClientSession) {
			finished := make(chan struct{})
			go func() {
				defer GinkgoRecover()
				defer close(finished)
				_, _ = call(session, "detect_platform", map[string]any{})
			}()
			DeferCleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
				Eventually(finished, time.Minute).Should(BeClosed())
			})
			Eventually(spec, started).Should(BeClosed())
		}

		It("times out while queued instead of waiting for the slot", func(spec SpecContext) {
			options.RequestTimeout = 50 * time.Millisecond
			session := connect()
			holdFirst(spec, session)

			queued := make(chan *mcp.CallToolResult, 1)
			go func() {
				defer GinkgoRecover()
				result, err := call(session, "detect_platform", map[string]any{})
				Expect(err).NotTo(HaveOccurred())
				queued <- result
			}()

			var result *mcp.CallToolResult
			Eventually(spec, queued).Should(Receive(&result), "the queued request waited for the slow request")
			Expect(toolErrorText(result)).To(HavePrefix("timeout:"))
			Expect(calls.Load()).To(Equal(int32(1)), "the queued operation ran")
		}, SpecTimeout(time.Minute))

		It("does not run a request the client cancelled while it was queued", func(spec SpecContext) {
			options.RequestTimeout = time.Minute
			session := connect()
			holdFirst(spec, session)

			callCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			queued := make(chan error, 1)
			go func() {
				_, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: "detect_platform", Arguments: map[string]any{}})
				queued <- err
			}()
			Eventually(spec, queuedStarted).Should(BeClosed())
			cancel()
			Eventually(spec, queued).Should(Receive(HaveOccurred()))
			// The server must finish the cancelled request while the slot is still held.
			Eventually(spec, queuedFinished).Should(BeClosed())
			close(release)

			result, err := call(session, "detect_platform", map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsError).To(BeFalse())
			Expect(calls.Load()).To(Equal(int32(2)), "the cancelled request ran after the slot was freed")
		}, SpecTimeout(time.Minute))
	})

	It("serializes concurrent requests", func() {
		var active, peak atomic.Int32
		options.DetectPlatform = func(context.Context) (*platform.Platform, error) {
			now := active.Add(1)
			for {
				old := peak.Load()
				if now <= old || peak.CompareAndSwap(old, now) {
					break
				}
			}
			time.Sleep(10 * time.Millisecond)
			active.Add(-1)
			return &platform.Platform{OS: "linux"}, nil
		}
		session := connect()

		var wg sync.WaitGroup
		for range 5 {
			wg.Add(1)
			go func() {
				defer GinkgoRecover()
				defer wg.Done()
				result, err := call(session, "detect_platform", map[string]any{})
				Expect(err).NotTo(HaveOccurred())
				Expect(result.IsError).To(BeFalse())
			}()
		}
		wg.Wait()

		Expect(peak.Load()).To(Equal(int32(1)))
	})

	Describe("with a broken configuration", func() {
		It("names only the config file whose applications list is missing (#1219)", func() {
			// The space must not end the directory early.
			dir := filepath.Join(GinkgoT().TempDir(), "my configs")
			Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
			file := filepath.Join(dir, "null.yaml")
			Expect(os.WriteFile(file, []byte("applications:\n"), 0o600)).To(Succeed())
			viper.SetConfigFile(file)
			Expect(viper.ReadInConfig()).To(Succeed())

			// As config.yaml in the standard location.
			result, err := call(connect(), "plan_install", map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(HavePrefix(`invalid_config: config file "null.yaml" has an "applications:" key with no value`))

			// Through --config or DEVEX_CONFIG.
			viper.Set("config", file)
			result, err = call(connect(), "plan_install", map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(HavePrefix(`invalid_config: config file "null.yaml" has no applications list`))
		})

		It("names only the file of an invalid definition in a configuration directory", func() {
			// On Windows, APPDATA locates the configuration, not the home directory.
			testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
			file := filepath.Join(settings.GetUserConfigDir(), "agents.yaml")
			Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
			Expect(os.WriteFile(file, []byte("agents:\n  enabled: [nope]\n"), 0o600)).To(Succeed())

			result, err := call(connect(), "plan_install", map[string]any{"apps": []string{"git"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(And(
				HavePrefix("invalid_config: configuration validation failed: agents.yaml: agents.enabled[0]"),
				ContainSubstring(`unsupported agent "nope"`)))

			// Diagnostics keep the tier, which tells same-named files apart.
			result, err = call(connect(), "validate_config", map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			var validation agentapi.ValidationResult
			structured(result, &validation)
			Expect(validation.Diagnostics).To(ContainElement(HaveField("File", HavePrefix("~"))))
			data, err := json.Marshal(result)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).NotTo(ContainSubstring(filepath.Base(settings.HomeDir) + string(filepath.Separator)))
		})

		It("reports the load error from every tool that needs the configuration", func() {
			file := filepath.Join(settings.HomeDir, "config.yaml")
			options.ConfigError = fmt.Errorf("config file %q: yaml: line 1: did not find expected ','", file)
			session := connect()

			for _, tool := range []string{"plan_install", "list_apps", "get_status"} {
				result, err := call(session, tool, map[string]any{})
				Expect(err).NotTo(HaveOccurred())
				Expect(toolErrorText(result)).To(Equal(`invalid_config: config file "config.yaml": yaml: line 1: did not find expected ','; fix the configuration and restart the DevEx MCP server`), tool)
			}
			_, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpserver.EffectiveConfigURI})
			Expect(err).To(MatchError(And(ContainSubstring("invalid_config"), Not(ContainSubstring(settings.HomeDir)))))

			result, err := call(session, "detect_platform", map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsError).To(BeFalse())
			result, err = call(session, "validate_config", map[string]any{})
			Expect(err).NotTo(HaveOccurred())
			var validation agentapi.ValidationResult
			structured(result, &validation)
			Expect(validation.Valid).To(BeFalse())
			Expect(validation.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring("line 1"))))
		})

		absolute := filepath.Join(string(filepath.Separator), "srv", "hidden team")
		DescribeTable("names only a file in a configuration directory", func(dir, below, want string) {
			GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", dir)
			options.ConfigError = fmt.Errorf("decode %s: line 1", dir+below)
			result, err := call(connect(), "plan_install", map[string]any{"apps": []string{"git"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(HavePrefix("invalid_config: decode " + want + ": line 1"))
		},
			Entry("relative", filepath.Join("hidden", "team"), "/agents.yaml", "agents.yaml"),
			Entry("below a directory with a space", filepath.Join("hidden", "team"), "/applications/hidden category (macOS)/demo.yaml", "demo.yaml"),
			Entry("two files", absolute, "/a.yaml and "+absolute+"/b.yaml", "a.yaml and b.yaml"),
		)

		It("shortens the resolved path of a symlinked home directory", func() {
			if runtime.GOOS == "windows" {
				Skip("creating a symlink needs extra rights on Windows")
			}
			target, err := filepath.EvalSymlinks(GinkgoT().TempDir())
			Expect(err).NotTo(HaveOccurred())
			link := filepath.Join(GinkgoT().TempDir(), "home")
			Expect(os.Symlink(target, link)).To(Succeed())
			options.Settings.HomeDir = link
			options.ConfigError = fmt.Errorf("decode %s: line 1", filepath.Join(target, "x", "agents.yaml"))
			session := connect()

			result, err := call(session, "plan_install", map[string]any{"apps": []string{"git"}})
			Expect(err).NotTo(HaveOccurred())
			Expect(toolErrorText(result)).To(HavePrefix("invalid_config: decode agents.yaml: line 1"))
		})

		DescribeTable("names only a config file outside the home directory", func(file string) {
			viper.Set("config", file)
			DeferCleanup(viper.Set, "config", "")
			options.ConfigError = fmt.Errorf("config file %q: yaml: line 1: did not find expected ','; open %s", file, file)
			session := connect()
			for _, tool := range []string{"plan_install", "validate_config"} {
				result, err := call(session, tool, map[string]any{})
				Expect(err).NotTo(HaveOccurred())
				data, err := json.Marshal(result)
				Expect(err).NotTo(HaveOccurred())
				Expect(string(data)).To(ContainSubstring("fixture.yaml"), tool)
				Expect(string(data)).NotTo(ContainSubstring("hidden"), tool)
			}
		},
			Entry("absolute", filepath.Join(string(filepath.Separator), "srv", "hidden dir", "fixture.yaml")),
			Entry("relative", filepath.Join("..", "hidden dir", "fixture.yaml")),
			Entry("not cleaned", "../hidden/./dir/../fixture.yaml"),
			Entry("with a quote in its name", "hidden/fixture.yaml\"copy.yaml"),
			Entry("with quotes", filepath.Join(string(filepath.Separator), "srv", `hidden "dir"`, "fixture.yaml")),
		)
	})
})
