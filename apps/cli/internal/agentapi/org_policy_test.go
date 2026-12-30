package agentapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Organization policy installation plans", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var home, teamDir, policyPath string
	var settings config.CrossPlatformSettings

	writePolicy := func(contents string) {
		Expect(os.MkdirAll(filepath.Dir(policyPath), 0o750)).To(Succeed())
		Expect(os.WriteFile(policyPath, []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		viper.Reset()
		home = GinkgoT().TempDir()
		teamDir = filepath.Join(home, "team")
		policyPath = filepath.Join(teamDir, "policy.yaml")
		testhelper.SetProfileEnv(GinkgoT(), home)
		policytest.Use(policytest.Schemas{"package-manager-apt": policytest.APTSources()})
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		original := security.SystemOrgPolicyPath
		security.SystemOrgPolicyPath = filepath.Join(home, "system-policy.yaml")
		DeferCleanup(func() { security.SystemOrgPolicyPath = original; viper.Reset() })
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{
			{Name: "base", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"base"}, "options": map[string]any{"uninstall_command": "base"}}}}},
			{Name: "app", Default: true, DependsOn: []string{"base"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"app"}, "options": map[string]any{"uninstall_command": "app"}}}}},
		}}
	})

	DescribeTable("rejects denied applications and dependencies with policy_denied",
		func(policy string, mutate func(*config.CrossPlatformSettings), subject string) {
			writePolicy(policy)
			if mutate != nil {
				mutate(&settings)
			}
			_, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}})
			var apiErr *agentapi.Error
			Expect(errors.As(err, &apiErr)).To(BeTrue())
			Expect(apiErr.Category).To(Equal("policy_denied"))
			Expect(apiErr.Message).To(ContainSubstring(subject))
		},
		Entry("application", "version: '1'\napplications:\n  deny: [app]\n", nil, "app"),
		Entry("dependency", "version: '1'\napplications:\n  deny: [base]\n", nil, "base"),
		Entry("install method", "version: '1'\ninstall_methods:\n  deny: [apt]\n", nil, "apt"),
		Entry("download source", "version: '1'\nsources:\n  allow: ['https://allowed.example/']\n", func(s *config.CrossPlatformSettings) {
			s.ApplicationOverrides[1].Install[0].Config["sources"] = []any{map[string]any{"name": "app", "uri": "https://denied.example/apt", "key_url": "https://allowed.example/key.gpg"}}
		}, "https://denied.example/apt"),
		Entry("system hook under user scope", "version: '1'\nprivilege:\n  max_scope: user\n", func(s *config.CrossPlatformSettings) {
			s.ApplicationOverrides[1].Install[0].Hooks.PreInstall = []types.InstallCommand{{Scope: "system", Shell: "echo ok"}}
		}, "privilege.max_scope"),
	)

	It("lists every denied app instead of stopping at the first", func() {
		writePolicy("version: '1'\napplications:\n  deny: [app, base]\n")
		_, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}})
		Expect(err).To(MatchError(And(ContainSubstring(`"app"`), ContainSubstring(`"base"`))))
	})

	It("names each application an install method rule denies", func() {
		writePolicy("version: '1'\ninstall_methods:\n  deny: [apt]\n")
		apt := []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}}}
		_, err := agentapi.CheckOrgPolicy(context.Background(), agentapi.SelectionResult{
			Settings: settings,
			Apps:     []types.CrossPlatformApp{{Name: "bat", Install: apt}, {Name: "ripgrep", Install: apt}},
		})
		Expect(err).To(MatchError(And(
			ContainSubstring(`"apt" for application "bat" by install_methods.deny`),
			ContainSubstring(`"apt" for application "ripgrep" by install_methods.deny`),
		)))
	})

	Describe("a URL a plugin downloads only in some cases (#1540)", func() {
		tool := func(name string, needs ...string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: needs, Install: []types.InstallOption{{
				Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"id": name},
			}}}
		}
		check := func(downloads []sdk.PlannedDownload, apps ...types.CrossPlatformApp) error {
			policytest.Use(policytest.Describer{
				Schemas: policytest.Schemas{"package-manager-mise": policytest.Described("install")},
				Downloads: func(string, sdk.Request, sdk.PluginRunOptions) []sdk.PlannedDownload {
					return downloads
				},
			})
			_, err := agentapi.CheckOrgPolicy(context.Background(), agentapi.SelectionResult{Settings: settings, Apps: apps})
			return err
		}
		installer := []sdk.PlannedDownload{{URL: "https://mise.jdx.dev/install.sh"}}

		It("is denied before anything runs, and passes an allow list when nothing is downloaded", func() {
			writePolicy("version: '1'\nsources:\n  deny: ['https://mise.jdx.dev/']\n")
			Expect(check(installer, tool("node"))).To(MatchError(And(ContainSubstring("https://mise.jdx.dev/install.sh"), ContainSubstring("sources.deny"))))
			writePolicy("version: '1'\nsources:\n  allow: ['https://ok.example/']\n")
			Expect(check(installer, tool("node"))).To(MatchError(ContainSubstring("sources.allow")))
			Expect(check(nil, tool("node"))).To(Succeed())
		})

		It("waits until the app it depends on is installed", func() {
			writePolicy("version: '1'\nsources:\n  deny: ['https://mise.jdx.dev/']\n")
			base := types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{{Provider: "script", Platforms: []string{"linux"}}}}
			Expect(check(installer, base, tool("node", "mise"))).To(Succeed())
			Expect(check(installer, tool("node", "mise"))).To(MatchError(ContainSubstring("sources.deny")), "nothing in this plan installs mise")
		})
	})

	It("records an allowed policy reference in the plan", func() {
		writePolicy("version: '2026.11.1'\nname: acme\napplications:\n  allow: [app, base]\n")
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.OrganizationPolicy).NotTo(BeNil())
		Expect(plan.OrganizationPolicy.Name).To(Equal("acme"))
		Expect(plan.OrganizationPolicy.Version).To(Equal("2026.11.1"))
		Expect(plan.OrganizationPolicy.Source).To(Equal(policyPath))
		Expect(plan.OrganizationPolicy.SHA256).To(MatchRegexp(`^[0-9a-f]{64}$`))
		data, err := json.Marshal(plan)
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Valid(data)).To(BeTrue())
		Expect(string(data)).To(ContainSubstring(`"organization_policy":{"name":"acme","version":"2026.11.1"`))
	})

	It("changes a confirmed digest when the policy version changes", func() {
		writePolicy("version: '1'\nname: acme\n")
		first, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		writePolicy("version: '2'\nname: acme\n")
		second, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"app"}}, agentapi.ExecutionPolicy{}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(second.Digest).NotTo(Equal(first.Digest))
	})

	It("reports package_sources effect and enforces org policy for plugin-level sources", func() {
		settingsWithPluginSources := settings
		settingsWithPluginSources.Plugins = map[string]map[string]any{
			"package-manager-apt": {
				"sources": []map[string]any{{
					"name":            "corp",
					"uri":             "https://packages.corp.example/apt",
					"suites":          []string{"stable"},
					"components":      []string{"main"},
					"key_url":         "https://packages.corp.example/key.gpg",
					"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
				}},
			},
		}

		plan, err := agentapi.PlanInstall(context.Background(), settingsWithPluginSources, agentapi.PlanRequest{Names: []string{"app"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Apps).To(HaveLen(2))
		for _, planned := range plan.Apps {
			Expect(planned.Effects).To(ContainElement("package_sources"))
		}

		writePolicy("version: '1'\nname: acme\nsources:\n  allow:\n    - https://approved.example/\n")
		_, err = agentapi.PlanInstall(context.Background(), settingsWithPluginSources, agentapi.PlanRequest{Names: []string{"app"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("sources.allow"))
		Expect(err.Error()).To(ContainSubstring("https://packages.corp.example/"))
	})

	It("reports package_sources generically via x-devex-source annotations in item and settings schemas", func() {
		schemaDoc := json.RawMessage(`{
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"item": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"id": {"type": "string"},
						"packages": {"type": "array", "items": {"type": "string"}},
						"tap": {
							"type": "object",
							"additionalProperties": false,
							"properties": {
								"name": {"type": "string", "x-devex-source": "tap"},
								"url": {"type": "string", "x-devex-source": "url"}
							}
						}
					}
				},
				"settings": {
					"type": "object",
					"additionalProperties": false,
					"properties": {
						"taps": {
							"type": "array",
							"items": {
								"type": "object",
								"additionalProperties": false,
								"properties": {
									"name": {"type": "string", "x-devex-source": "tap"},
									"url": {"type": "string", "x-devex-source": "url"}
								}
							}
						}
					}
				}
			}
		}`)

		src := &staticSchemaSource{
			plugin: "package-manager-brew",
			schema: schemaDoc,
		}
		store := pluginschema.NewStore(home, src)
		checker := pluginschema.NewChecker(store)

		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		brewSettings := config.CrossPlatformSettings{
			HomeDir:       home,
			PluginSchemas: checker,
			ApplicationOverrides: []types.CrossPlatformApp{
				{
					Name: "tapped",
					Install: []types.InstallOption{{
						Provider:  "brew",
						Platforms: []string{"macos"},
						Config: map[string]any{
							"packages": []any{"acme/tap/tool"},
							"tap":      map[string]any{"name": "acme/tap"},
						},
					}},
				},
				{
					Name: "plain",
					Install: []types.InstallOption{{
						Provider:  "brew",
						Platforms: []string{"macos"},
						Config: map[string]any{
							"packages": []any{"git"},
						},
					}},
				},
			},
		}

		plan, err := agentapi.PlanInstall(context.Background(), brewSettings, agentapi.PlanRequest{Names: []string{"tapped", "plain"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Apps).To(HaveLen(2))
		Expect(plan.Apps[0].Effects).To(ContainElement("package_sources"))
		Expect(plan.Apps[1].Effects).NotTo(ContainElement("package_sources"))

		brewSettings.Plugins = map[string]map[string]any{
			"package-manager-brew": {
				"taps": []any{map[string]any{"name": "corp/tools"}},
			},
		}
		plan, err = agentapi.PlanInstall(context.Background(), brewSettings, agentapi.PlanRequest{Names: []string{"plain"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Apps).To(HaveLen(1))
		Expect(plan.Apps[0].Effects).To(ContainElement("package_sources"))
	})
})

type staticSchemaSource struct {
	plugin string
	schema json.RawMessage
}

func (s *staticSchemaSource) InstalledPlugins(_ context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{
		s.plugin: {
			PluginInfo: sdk.PluginInfo{Name: s.plugin, Version: "1.0.0"},
			Path:       "/fake/" + s.plugin,
		},
	}
}

func (s *staticSchemaSource) RunInstalledPlugin(_ context.Context, _ string, req sdk.Request, _ sdk.PluginRunOptions) (sdk.Response, error) {
	if req.Command == sdk.CommandSchema {
		return sdk.Response{Results: []sdk.Result{{Item: "schema", Status: sdk.StatusInstalled, Data: s.schema}}}, nil
	}
	return sdk.Response{}, nil
}
