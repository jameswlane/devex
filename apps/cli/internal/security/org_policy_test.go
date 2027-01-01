package security

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Organization policy", func() {
	var home, teamDir string
	ctx := context.Background()

	writePolicy := func(path, contents string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
	}

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		teamDir = filepath.Join(home, "team")
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		SystemOrgPolicyPath = filepath.Join(home, "system", "policy.yaml")
		DeferCleanup(func() { SystemOrgPolicyPath = "/etc/devex/policy.yaml" })
	})

	It("returns no policy when neither location has a file", func() {
		policy, err := LoadOrgPolicy(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(policy).To(BeNil())
	})

	It("loads the team policy and records its path and content digest", func() {
		path := filepath.Join(teamDir, "policy.yaml")
		writePolicy(path, "version: '2026.11.1'\nname: acme\n")
		policy, err := LoadOrgPolicy(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(policy.Name).To(Equal("acme"))
		Expect(policy.Version).To(Equal("2026.11.1"))
		Expect(policy.Source).To(Equal(path))
		Expect(policy.SHA256).To(MatchRegexp(`^[0-9a-f]{64}$`))
		Expect(policy.Privilege.MaxScope).To(Equal("system"))
		Expect(policy.Security.AllowUserOverrides).To(BeTrue())
	})

	It("prefers the system policy over the team policy", func() {
		writePolicy(filepath.Join(teamDir, "policy.yaml"), "version: team\nname: team\n")
		writePolicy(SystemOrgPolicyPath, "version: system\nname: system\n")
		policy, err := LoadOrgPolicy(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(policy.Name).To(Equal("system"))
		Expect(policy.Source).To(Equal(SystemOrgPolicyPath))
	})

	DescribeTable("fails closed for an invalid policy",
		func(contents string) {
			writePolicy(SystemOrgPolicyPath, contents)
			policy, err := LoadOrgPolicy(home)
			Expect(policy).To(BeNil())
			Expect(err).To(MatchError(ContainSubstring(SystemOrgPolicyPath)))
		},
		Entry("invalid YAML", "version: [\n"),
		Entry("unknown fields", "version: '1'\nunknown: true\n"),
		Entry("missing version", "name: acme\n"),
		Entry("invalid deny command regex", "version: '1'\nsecurity:\n  deny_commands: ['[']\n"),
		Entry("invalid privilege scope", "version: '1'\nprivilege:\n  max_scope: root\n"),
		Entry("invalid security level", "version: '1'\nsecurity:\n  minimum_level: unsafe\n"),
	)

	It("fails closed when the selected policy cannot be read", func() {
		Expect(os.MkdirAll(SystemOrgPolicyPath, 0o750)).To(Succeed())
		policy, err := LoadOrgPolicy(home)
		Expect(policy).To(BeNil())
		Expect(err).To(MatchError(ContainSubstring(SystemOrgPolicyPath)))
	})

	It("uses the default team directory beneath the DevEx config directory", func() {
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		path := filepath.Join(devexpaths.ForHome(home).Config, "team", "policy.yaml")
		writePolicy(path, "version: '1'\n")
		policy, err := LoadOrgPolicy(home)
		Expect(err).NotTo(HaveOccurred())
		Expect(policy.Source).To(Equal(path))
	})

	Describe("rule precedence", func() {
		It("applies deny before allow and treats an empty allow list as allowing all", func() {
			policy := &OrgPolicy{
				Version: "1", Name: "acme",
				Applications:   PolicyRules{Allow: []string{"*"}, Deny: []string{"blocked-*"}},
				InstallMethods: PolicyRules{Deny: []string{"curlpipe"}},
				Plugins:        PolicyRules{Allow: []string{"package-manager-*"}},
			}
			Expect(policy.CheckApp(ctx, types.CrossPlatformApp{Name: "allowed", Install: []types.InstallOption{{Provider: "apt"}}})).To(Succeed())
			Expect(policy.CheckApp(ctx, types.CrossPlatformApp{Name: "blocked-app", Install: []types.InstallOption{{Provider: "apt"}}})).To(MatchError(And(ContainSubstring("acme 1"), ContainSubstring("applications.deny"), ContainSubstring("devex policy show"))))
			Expect(policy.CheckApp(ctx, types.CrossPlatformApp{Name: "allowed", Install: []types.InstallOption{{Provider: "curlpipe"}}})).To(MatchError(ContainSubstring("install_methods.deny")))
			Expect(policy.CheckPlugin("package-manager-apt")).To(Succeed())
			Expect(policy.CheckPlugin("unrelated")).To(MatchError(ContainSubstring("plugins.allow")))
		})

		It("names the application whose install method, plugin or source is denied", func() {
			app := types.CrossPlatformApp{Name: "bat", Install: []types.InstallOption{{Provider: "apt", ConfigFiles: []types.ConfigFile{{Source: "https://evil.example/batrc", Destination: "~/.batrc"}}}}}
			for rule, policy := range map[string]*OrgPolicy{
				`"apt" for application "bat" by install_methods.deny`:                {Version: "1", InstallMethods: PolicyRules{Deny: []string{"apt"}}},
				`"package-manager-apt" for application "bat" by plugins.deny`:        {Version: "1", Plugins: PolicyRules{Deny: []string{"package-manager-apt"}}},
				`"https://evil.example/batrc" for application "bat" by sources.deny`: {Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}},
			} {
				Expect(policy.CheckApp(ctx, app)).To(MatchError(ContainSubstring(rule)))
			}

			denied := &OrgPolicy{Version: "1", Applications: PolicyRules{Deny: []string{"bat"}}}
			Expect(denied.CheckApp(ctx, app)).To(MatchError(And(ContainSubstring(`"bat" by applications.deny`), Not(ContainSubstring("for application")))))
		})

		It("matches names case-insensitively, like application lookup", func() {
			policy := &OrgPolicy{Version: "1", Applications: PolicyRules{Deny: []string{"lazygit"}}}
			Expect(policy.CheckApp(ctx, types.CrossPlatformApp{Name: "LazyGit", Install: []types.InstallOption{{Provider: "apt"}}})).To(MatchError(ContainSubstring("applications.deny")))
		})

		It("checks only the selected configuration, not unused options", func() {
			policy := &OrgPolicy{Version: "1", InstallMethods: PolicyRules{Allow: []string{"apt"}}}
			app := types.CrossPlatformApp{Name: "gh", Install: []types.InstallOption{{Provider: "apt"}, {Provider: "dnf"}}}
			Expect(policy.CheckApp(ctx, app)).To(Succeed())
		})

		It("checks hook scope and command rules", func() {
			policy := &OrgPolicy{
				Version: "1", Name: "acme",
				Privilege: OrgPrivilegePolicy{MaxScope: "user"},
				Security:  OrgSecurityPolicy{DenyCommands: []string{`forbidden`}},
			}
			Expect(policy.CheckHook("echo forbidden", sdk.ScopeUser)).To(MatchError(ContainSubstring("security.deny_commands")))
			Expect(policy.CheckHook("echo ok", sdk.ScopeSystem)).To(MatchError(ContainSubstring("privilege.max_scope")))
		})

		It("checks a script app with the hook rules, not the source rules (#1281)", func() {
			SetSchemaLoader(nil)
			policy := &OrgPolicy{
				Version: "1", Name: "acme",
				Sources:   PolicyRules{Allow: []string{"https://example.com/"}},
				Privilege: OrgPrivilegePolicy{MaxScope: "user"},
				Security:  OrgSecurityPolicy{DenyCommands: []string{`forbidden$`}},
			}
			script := func(scope string, config map[string]any) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "script", Scope: scope, Config: config}}}
			}
			command := func(shell string) map[string]any {
				return map[string]any{"options": map[string]any{"command": shell}}
			}
			Expect(policy.CheckApp(ctx, script("", command("echo ok")))).To(Succeed())
			Expect(policy.CheckApp(ctx, script("", command("echo forbidden\n")))).To(MatchError(And(ContainSubstring(`denied "script command" for application "tool" by security.deny_commands`), Not(ContainSubstring("echo")))))
			Expect(policy.CheckApp(ctx, script("", map[string]any{"packages": []string{"echo", "forbidden"}}))).To(MatchError(ContainSubstring("security.deny_commands")))
			Expect(policy.CheckApp(ctx, script("system", command("echo ok")))).To(MatchError(ContainSubstring("privilege.max_scope")))

			// Template steps carry the flat shape, with or without a section.
			for _, section := range []map[string]any{nil, command("echo ok")} {
				step := func(shell string) types.AppConfig {
					app := types.AppConfig{InstallMethod: "script", InstallCommand: shell, ProviderConfig: section}
					app.Name = "tool"
					return app
				}
				request := PlannedRequest{Command: sdk.CommandInstall, Args: []string{"echo", "ok"}, SendsSection: true}
				Expect(policy.CheckAppConfig(ctx, step("echo ok"))).To(Succeed())
				Expect(policy.CheckPlannedApp(ctx, step("echo ok"), request)).To(Succeed())
				Expect(policy.CheckAppConfig(ctx, step("echo forbidden"))).To(MatchError(ContainSubstring("security.deny_commands")))
				Expect(policy.CheckPlannedApp(ctx, step("echo forbidden"), request)).To(MatchError(ContainSubstring("security.deny_commands")))
			}

			policy.InstallMethods.Deny = []string{"script"}
			Expect(policy.CheckApp(ctx, script("", command("echo ok")))).To(MatchError(ContainSubstring("install_methods.deny")))
		})

		It("checks an app that installs no package with the method and hook rules, not the plugin rules (#847)", func() {
			policy := &OrgPolicy{Version: "1", Plugins: PolicyRules{Allow: []string{"package-manager-apt"}}, Security: OrgSecurityPolicy{DenyCommands: []string{`forbidden`}}}
			app := func(shell string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider: types.InstallMethodConfig, Hooks: types.Hooks{PostInstall: []types.InstallCommand{{Shell: shell}}},
				}}}
			}
			allowed := app("echo ok")
			step := allowed.ToLegacyAppConfig()
			Expect(policy.CheckApp(ctx, app("echo ok"))).To(Succeed())
			Expect(policy.CheckPlannedApp(ctx, step, PlannedRequest{Command: sdk.CommandInstall})).To(Succeed())
			Expect(policy.CheckApp(ctx, app("echo forbidden"))).To(MatchError(ContainSubstring("security.deny_commands")))
			policy.InstallMethods.Deny = []string{types.InstallMethodConfig}
			Expect(policy.CheckApp(ctx, app("echo ok"))).To(MatchError(ContainSubstring("install_methods.deny")))
		})

		It("applies command rules to what an alias stands for", func() {
			policy := &OrgPolicy{Version: "1", Security: OrgSecurityPolicy{DenyCommands: []string{`^forbidden`}}}
			appWith := func(value string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider: "apt",
					Hooks:    types.Hooks{PostInstall: []types.InstallCommand{{Alias: map[string]string{"x": value}}}},
				}}}
			}
			Expect(policy.CheckApp(ctx, appWith(" forbidden --now"))).To(MatchError(ContainSubstring("security.deny_commands")))
			Expect(policy.CheckApp(ctx, appWith("git status"))).To(Succeed())
		})

		It("applies command rules to the shell_init lines of a hook", func() {
			policy := &OrgPolicy{Version: "1", Security: OrgSecurityPolicy{DenyCommands: []string{`forbidden`}}}
			appWith := func(line string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider: "apt",
					Hooks:    types.Hooks{PostInstall: []types.InstallCommand{{ShellInit: map[string]string{"bash": line}}}},
				}}}
			}
			Expect(policy.CheckApp(ctx, appWith("forbidden --init"))).To(MatchError(And(ContainSubstring("security.deny_commands"), ContainSubstring(`"tool"`))))
			Expect(policy.CheckApp(ctx, appWith("tool init bash"))).To(Succeed())
			policy.Security.DenyCommands = []string{`^forbidden$`}
			Expect(policy.CheckApp(ctx, appWith(" forbidden\n"))).To(MatchError(ContainSubstring("security.deny_commands")))
		})
	})

	Describe("sources a plugin's schema marks", func() {
		var schemas *fakeSchemas

		str := func(source string) map[string]any {
			node := map[string]any{"type": "string"}
			if source != "" {
				node["x-devex-source"] = source
			}
			return node
		}
		object := func(properties map[string]any) map[string]any {
			return map[string]any{"type": "object", "properties": properties}
		}
		list := func(items map[string]any) map[string]any {
			return map[string]any{"type": "array", "items": items}
		}
		aptSource := object(map[string]any{"name": str(""), "uri": str("repository"), "key_url": str("key")})
		brewTap := object(map[string]any{"name": str("tap"), "url": str("url")})

		BeforeEach(func() {
			brewItem := object(map[string]any{"packages": list(str("")), "tap": brewTap})
			brewItem["x-devex-operand-sources"] = map[string]any{"install": "tap"}
			miseTool := str("tool")
			miseTool["x-devex-source-parts"] = map[string]any{"prefix": "backend", "options": "backend_options"}
			miseItem := object(map[string]any{
				"id": str(""),
				"tools": list(object(map[string]any{
					"tool": miseTool, "backend": str(""), "backend_options": object(nil), "backend_url": str("url"),
				})),
				"comment": str(""),
			})
			miseItem["x-devex-operand-sources"] = map[string]any{"install": "tool", "ensure-installed": "tool", "upgrade": "tool"}
			schemas = &fakeSchemas{docs: map[string]*pluginschema.Doc{
				"package-manager-apt": {
					Item:     object(map[string]any{"packages": list(str("")), "sources": list(aptSource)}),
					Settings: object(map[string]any{"sources": list(aptSource)}),
				},
				"package-manager-brew": {
					Item:     brewItem,
					Settings: object(map[string]any{"taps": list(brewTap)}),
				},
				"package-manager-mise": {
					Item:     miseItem,
					Settings: object(map[string]any{"settings": map[string]any{"type": "object", "x-devex-source": "url"}}),
				},
				"package-manager-curlpipe": {
					Item: object(map[string]any{"id": str("url"), "packages": list(str("url")), "url": str("url")}),
				},
				"package-manager-appimage": {
					Item:     object(map[string]any{"url": str("url")}),
					Settings: object(map[string]any{"url": str("url")}),
				},
			}}
			SetSchemaLoader(schemas)
			DeferCleanup(func() { SetSchemaLoader(nil) })
		})

		aptApp := func(uri, keyURL string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"tool"},
					"sources":  []any{map[string]any{"name": "tool", "uri": uri, "key_url": keyURL}},
				},
			}}}
		}

		It("refuses a blocked apt source URI", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://repo.untrusted/"}}}
			Expect(policy.CheckApp(ctx, aptApp("https://repo.untrusted/apt", "https://keys.example/x.gpg"))).To(MatchError(And(
				ContainSubstring("sources.deny"), ContainSubstring("https://repo.untrusted/apt"))))
			Expect(policy.CheckApp(ctx, aptApp("https://repo.example/apt", "https://keys.example/x.gpg"))).To(Succeed())

			// Every annotated kind is checked, the signing key too.
			keysOnly := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://repo.example/"}}}
			Expect(keysOnly.CheckApp(ctx, aptApp("https://repo.example/apt", "https://keys.example/x.gpg"))).To(MatchError(And(
				ContainSubstring("sources.allow"), ContainSubstring("https://keys.example/x.gpg"))))
		})

		It("refuses a blocked brew tap in user settings", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"evil/"}}}
			Expect(policy.CheckPluginSettings(ctx, "package-manager-brew", map[string]any{
				"taps": []any{map[string]any{"name": "evil/tap"}},
			})).To(MatchError(And(ContainSubstring("sources.deny"), ContainSubstring("evil/tap"))))
			Expect(policy.CheckPluginSettings(ctx, "package-manager-brew", map[string]any{
				"taps": []any{map[string]any{"name": "corp/tools"}},
			})).To(Succeed())

			// Settings arrive as the encoded request payload, too.
			Expect(policy.CheckPluginSettings(ctx, "package-manager-brew", json.RawMessage(`{"taps":[{"name":"evil/tap"}]}`))).To(MatchError(ContainSubstring("sources.deny")))
		})

		It("refuses a blocked brew tap URL in an item", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://git.corp.example/", "corp/"}}}
			tapped := func(name, url string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tapped", Install: []types.InstallOption{{
					Provider: "brew",
					Config:   map[string]any{"packages": []string{name + "/tool"}, "tap": map[string]any{"name": name, "url": url}},
				}}}
			}
			Expect(policy.CheckApp(ctx, tapped("corp/tools", "https://untrusted.example/homebrew-tap.git"))).To(MatchError(And(
				ContainSubstring("sources.allow"), ContainSubstring("https://untrusted.example/homebrew-tap.git"))))
			Expect(policy.CheckApp(ctx, tapped("corp/tools", "https://git.corp.example/homebrew-tools.git"))).To(Succeed())
		})

		It("refuses a blocked mise backend URL", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "mise",
				Config: map[string]any{"tools": []any{
					map[string]any{"tool": "ok"},
					map[string]any{"tool": "tool", "backend_url": "HTTPS://EVIL.EXAMPLE/releases"},
				}},
			}}}
			Expect(policy.CheckApp(ctx, app)).To(MatchError(And(
				ContainSubstring("sources.deny"), ContainSubstring("https://evil.example/releases"))))
		})

		It("checks a download provider's packages and id as URLs, but not package names", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://ok.example/"}}}
			appWith := func(config map[string]any) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "curlpipe", Config: config}}}
			}
			Expect(policy.CheckApp(ctx, appWith(map[string]any{"packages": []string{"https://evil.example/install.sh"}}))).To(MatchError(And(
				ContainSubstring("sources.allow"), ContainSubstring("https://evil.example/install.sh"))))
			Expect(policy.CheckApp(ctx, appWith(map[string]any{"url": "https://ok.example/install.sh", "packages": []string{"tool"}}))).To(Succeed())

			// A plugin install method command's operand is the item's id and packages.
			command := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "plugin",
				Config:   map[string]any{"packages": []string{"package-manager-curlpipe", "install", "https://evil.example/install.sh"}},
			}}}
			Expect(policy.CheckApp(ctx, command)).To(MatchError(ContainSubstring("https://evil.example/install.sh")))
		})

		Describe("the repository a mise tool comes from (#1470)", func() {
			step := func(rules PolicyRules, tool string) error {
				req, err := sdk.RequestFromArgs("install", []string{"node", tool})
				Expect(err).NotTo(HaveOccurred())
				return (&OrgPolicy{Version: "1", Sources: rules}).CheckPluginItems(ctx, "package-manager-mise", "install", req.Items)
			}
			app := func(rules PolicyRules, tool map[string]any) error {
				return (&OrgPolicy{Version: "1", Sources: rules}).CheckApp(ctx, types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "node"}, tool}},
				}}})
			}
			// structured returns the tools entry that says what an operand says.
			structured := func(tool string) map[string]any {
				backend, id, options := pluginschema.SplitTool(tool)
				entry := map[string]any{"tool": id}
				if backend != "" {
					entry["backend"] = backend
				}
				if len(options) > 0 {
					entry["backend_options"] = options
				}
				return entry
			}

			DescribeTable("checks it as a prefix and as a backend field", func(rule, tool string) {
				denied := MatchError(And(ContainSubstring("sources.deny"), ContainSubstring("vil/")))
				Expect(step(PolicyRules{Deny: []string{rule}}, tool)).To(denied)
				Expect(app(PolicyRules{Deny: []string{rule}}, structured(tool))).To(denied)

				Expect(step(PolicyRules{Allow: []string{rule}}, tool)).To(Succeed())
				Expect(app(PolicyRules{Allow: []string{rule}}, structured(tool))).To(Succeed())

				refused := MatchError(ContainSubstring("sources.allow"))
				other := PolicyRules{Allow: []string{"github:corp/", "https://github.com/corp/"}}
				Expect(step(other, tool)).To(refused)
				Expect(app(other, structured(tool))).To(refused)
			},
				Entry("github", "github:evil/", "github:evil/x"),
				Entry("github with a version", "github:evil/", "github:evil/x@1.2"),
				Entry("github in capitals", "github:evil/", "github:Evil/x"),
				Entry("a rule in capitals", "GitHub:Evil/", "github:evil/x"),
				Entry("github by URL", "https://github.com/evil/", "github:evil/x"),
				Entry("github by a URL in capitals", "https://GitHub.com/Evil/X", "github:evil/x"),
				Entry("ubi", "github:evil/", "ubi:evil/x"),
				Entry("ubi by its own name", "ubi:evil/", "ubi:evil/x"),
				Entry("ubi from GitLab", "gitlab:evil/", "ubi:evil/x[provider=gitlab]"),
				Entry("ubi from GitLab by URL", "https://gitlab.com/evil/", "ubi:evil/x[provider=gitlab]"),
				Entry("aqua", "github:evil/", "aqua:evil/x"),
				Entry("go", "github:evil/", "go:github.com/evil/x/cmd/x"),
				Entry("go elsewhere", "https://git.example/evil/", "go:git.example/evil/x"),
				Entry("pipx from GitHub", "github:evil/", "pipx:evil/x"),
				Entry("npm from GitHub", "github:evil/", "npm:evil/x"),
			)

			It("doesn't take a GitLab repository for the GitHub one of that name", func() {
				rules := PolicyRules{Allow: []string{"github:corp/"}}
				Expect(step(rules, "ubi:corp/x")).To(Succeed())
				Expect(step(rules, "ubi:corp/x[provider=gitlab]")).To(MatchError(ContainSubstring("sources.allow")))
				Expect(app(rules, structured("ubi:corp/x[provider=gitlab]"))).To(MatchError(ContainSubstring("sources.allow")))
			})

			DescribeTable("lets a name pass any allow list", func(tool string) {
				rules := PolicyRules{Allow: []string{"https://ok.example/"}}
				Expect(step(rules, tool)).To(Succeed())
				Expect(app(rules, structured(tool))).To(Succeed())
			},
				Entry("plain", "node"),
				Entry("plain with a version", "node@24"),
				Entry("npm", "npm:prettier"),
				Entry("scoped npm", "npm:@moonshot-ai/kimi-code@latest"),
				Entry("pipx", "pipx:aider-chat[python=3.12]@latest"),
				Entry("cargo", "cargo:eza"),
			)

			It("checks a URL in the mise settings DevEx passes on", func() {
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://mirror.corp.example/"}}}
				check := func(settings map[string]any) error {
					return policy.CheckPluginSettings(ctx, "package-manager-mise", map[string]any{"settings": settings})
				}
				Expect(check(map[string]any{"jobs": 4, "node.mirror_url": "https://mirror.corp.example/node/"})).To(Succeed())
				Expect(check(map[string]any{"node.mirror_url": "https://evil.example/node/"})).To(MatchError(And(
					ContainSubstring("sources.allow"), ContainSubstring("https://evil.example/node/"))))
			})

			It("refuses a plugin too old to mark its tools, except to remove or look up", func() {
				delete(schemas.docs["package-manager-mise"].Item, "x-devex-operand-sources")
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"github:evil/"}}}
				items := []json.RawMessage{json.RawMessage(`{"id":"github:evil/x"}`)}
				Expect(policy.CheckPluginItems(ctx, "package-manager-mise", "install", items)).To(MatchError(ContainSubstring("devex plugin update package-manager-mise")))
				Expect(policy.CheckPluginItems(ctx, "package-manager-mise", "uninstall", items)).To(Succeed())
			})
		})

		Describe("the URLs a command fetches by itself (#1471)", func() {
			const flathub = "https://dl.flathub.org/repo/flathub.flatpakrepo"

			BeforeEach(func() {
				item := object(map[string]any{"id": str(""), "packages": list(str("")), "url": str("url")})
				item["x-devex-operand-sources"] = map[string]any{"remote-add": "url"}
				item["x-devex-command-sources"] = map[string]any{"add-flathub": []any{flathub}}
				schemas.docs["package-manager-flatpak"] = &pluginschema.Doc{Item: item}
			})
			run := func(rules PolicyRules, command string, args ...string) error {
				req, err := sdk.RequestFromArgs(command, args)
				Expect(err).NotTo(HaveOccurred())
				return (&OrgPolicy{Version: "1", Sources: rules}).CheckPluginItems(ctx, "package-manager-flatpak", command, req.Items)
			}

			It("checks them although the request names none", func() {
				Expect(run(PolicyRules{Deny: []string{"https://dl.flathub.org/"}}, "add-flathub")).To(MatchError(And(
					ContainSubstring("sources.deny"), ContainSubstring(flathub))))
				Expect(run(PolicyRules{Allow: []string{"https://ok.example/"}}, "add-flathub")).To(MatchError(And(
					ContainSubstring("sources.allow"), ContainSubstring(flathub))))
				Expect(run(PolicyRules{Allow: []string{"https://dl.flathub.org/"}}, "add-flathub")).To(Succeed())
				Expect(run(PolicyRules{Deny: []string{"https://ok.example/"}}, "add-flathub")).To(Succeed())
			})

			It("leaves the plugin's other commands alone", func() {
				rules := PolicyRules{Allow: []string{"https://ok.example/"}}
				Expect(run(rules, "ensure-installed")).To(Succeed())
				Expect(run(rules, "install", "org.example.Tool")).To(Succeed())
			})

			It("checks them for an application, however it runs the command", func() {
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://dl.flathub.org/"}}}
				Expect(policy.CheckApp(ctx, types.CrossPlatformApp{Name: "flathub", Install: []types.InstallOption{{
					Provider: "plugin", Config: map[string]any{"packages": []string{"package-manager-flatpak", "add-flathub"}},
				}}})).To(MatchError(ContainSubstring("sources.deny")))
				step := types.AppConfig{InstallMethod: "flatpak", ProviderConfig: map[string]any{"packages": []string{"org.example.Tool"}}}
				step.Name = "tool"
				planned := PlannedRequest{Plugin: "package-manager-flatpak", Command: "add-flathub"}
				Expect(policy.CheckPlannedApp(ctx, step, planned)).To(MatchError(ContainSubstring("sources.deny")))
				planned.SendsSection, planned.CatalogArgs = true, true
				Expect(policy.CheckPlannedApp(ctx, step, planned)).To(MatchError(ContainSubstring("sources.deny")))
			})

			DescribeTable("checks the plugin's other known remotes, which only remote-add can add", func(name, url string) {
				host := url[:strings.LastIndex(url, "/")+1]
				Expect(run(PolicyRules{Deny: []string{host}}, "remote-add", name, url)).To(MatchError(ContainSubstring("sources.deny")))
				Expect(run(PolicyRules{Allow: []string{"https://dl.flathub.org/"}}, "remote-add", name, url)).To(MatchError(ContainSubstring("sources.allow")))
				Expect(run(PolicyRules{Allow: []string{host}}, "remote-add", name, url)).To(Succeed())
			},
				Entry("KDE", "kdeapps", "https://distribute.kde.org/kdeapps.flatpakrepo"),
				Entry("GNOME Nightly", "gnome-nightly", "https://nightly.gnome.org/gnome-nightly.flatpakrepo"),
			)

			It("refuses add-flathub when the plugin can't say what it fetches", func() {
				rules := PolicyRules{Allow: []string{"https://dl.flathub.org/"}}
				delete(schemas.docs["package-manager-flatpak"].Item, "x-devex-command-sources")
				Expect(run(rules, "add-flathub")).To(MatchError(ContainSubstring("devex plugin update package-manager-flatpak")))
				Expect(run(rules, "ensure-installed")).To(Succeed())
				delete(schemas.docs, "package-manager-flatpak")
				Expect(run(rules, "add-flathub")).To(MatchError(ContainSubstring("devex plugin install package-manager-flatpak")))
				Expect(run(rules, "ensure-installed")).To(Succeed(), "it names nothing to check")
				Expect(run(PolicyRules{}, "add-flathub")).To(Succeed(), "without source rules")
			})
		})

		Describe("operands that are sources for some commands only (#1256)", func() {
			items := func(names ...string) []json.RawMessage {
				raw := make([]json.RawMessage, 0, len(names))
				for _, name := range names {
					encoded, err := json.Marshal(map[string]any{"id": name, "packages": []string{name}})
					Expect(err).NotTo(HaveOccurred())
					raw = append(raw, encoded)
				}
				return raw
			}
			mark := func(plugin string, operands map[string]any) {
				item := object(map[string]any{"id": str(""), "packages": list(str("")), "image": str("image")})
				item["x-devex-operand-sources"] = operands
				schemas.docs[plugin] = &pluginschema.Doc{Item: item}
			}

			BeforeEach(func() {
				mark("package-manager-docker", map[string]any{"install": "image", "pull": "image"})
			})

			DescribeTable("refuses a denied image however it is written", func(rule, image string) {
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{rule}}}
				Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "pull", items("ghcr.io/ok/img:1", image))).To(MatchError(And(
					ContainSubstring("sources.deny"), ContainSubstring(image))))
			},
				Entry("registry", "evil.example/", "evil.example/img:1"),
				Entry("registry in capitals", "evil.example/", "EVIL.example/img:1"),
				Entry("Docker Hub owner", "evil/", "evil/img:1"),
				Entry("Docker Hub owner by full rule", "docker.io/evil/", "evil/img:1"),
				Entry("Docker Hub owner by full image", "evil/", "docker.io/evil/img:1"),
				Entry("official image by full rule", "docker.io/library/postgres", "postgres:16"),
				Entry("official image by short rule", "postgres", "index.docker.io/library/postgres:16"),
				Entry("official image by the rule's other registry name", "index.docker.io/library/", "postgres:16"),
				Entry("official image without its tag", "docker.io/library/postgres:latest", "postgres"),
				Entry("Docker Hub image without its tag", "evil/img:latest", "evil/img"),
				Entry("registry image without its tag", "evil.example:5000/img:latest", "evil.example:5000/img"),
				Entry("a rule in capitals", "Evil.Example/", "evil.example/img:1"),
			)

			It("refuses a denied image an application installs", func() {
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"evil.example/"}}}
				app := func(config map[string]any) types.CrossPlatformApp {
					return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "docker", Config: config}}}
				}
				Expect(policy.CheckApp(ctx, app(map[string]any{"packages": []string{"evil.example/img:1"}}))).To(MatchError(ContainSubstring("sources.deny")))
				Expect(policy.CheckApp(ctx, app(map[string]any{"Packages": "evil.example/img:1"}))).To(MatchError(ContainSubstring("sources.deny")), "the plugin's decoder ignores case")
				Expect(policy.CheckApp(ctx, app(map[string]any{"packages": []string{"postgres:16"}}))).To(Succeed())
			})

			It("checks the application name Docker runs when its section names no image", func() {
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"docker.io/library/postgres:"}}}
				app := func(name string, config map[string]any) types.CrossPlatformApp {
					return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: "docker", Config: config}}}
				}
				Expect(policy.CheckApp(ctx, app("alpine", map[string]any{"detach": true}))).To(MatchError(And(
					ContainSubstring("sources.allow"), ContainSubstring(`"alpine"`))))
				Expect(policy.CheckApp(ctx, app("PostgreSQL", map[string]any{"image": "postgres:16"}))).To(Succeed())
				Expect(policy.CheckApp(ctx, app("PostgreSQL", map[string]any{"packages": []string{"postgres:16"}}))).To(Succeed())
			})

			It("checks the image a docker run command names", func() {
				DeferCleanup(providers.PinForTesting(providers.Provider{Name: "docker", Plugin: "package-manager-docker", CatalogKnown: true, Catalog: sdk.CatalogPolicy{Verb: "run"}}))
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"ghcr.io/corp/"}}}
				section := func(command string) types.CrossPlatformApp {
					return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
						Provider: "docker", Config: map[string]any{"options": map[string]any{"command": command}},
					}}}
				}
				flat := func(command string) types.AppConfig {
					app := types.AppConfig{InstallMethod: "docker", InstallCommand: command}
					app.Name = "tool"
					return app
				}
				Expect(policy.CheckApp(ctx, section("docker run ghcr.io/blocked/app:1"))).To(MatchError(And(
					ContainSubstring("sources.allow"), ContainSubstring("ghcr.io/blocked/app:1"))))
				Expect(policy.CheckApp(ctx, section("docker run ghcr.io/corp/app:1"))).To(Succeed())
				both := section("docker run ghcr.io/blocked/app:1")
				both.Install[0].Config["packages"] = []string{"ghcr.io/corp/app:1"}
				Expect(policy.CheckApp(ctx, both)).To(MatchError(ContainSubstring("ghcr.io/blocked/app:1")), "the command wins")
				Expect(policy.CheckAppConfig(ctx, flat("docker run ghcr.io/blocked/app:1"))).To(MatchError(ContainSubstring("ghcr.io/blocked/app:1")))
				Expect(policy.CheckAppConfig(ctx, flat("docker run ghcr.io/corp/app:1"))).To(Succeed())
				By("checking the image that runs, not the container's command (#1476)")
				for _, command := range []string{"docker run ghcr.io/corp/app:1 true", "docker run ghcr.io/corp/app:1 ghcr.io/blocked/app:1"} {
					Expect(policy.CheckApp(ctx, section(command))).To(Succeed(), command)
					Expect(policy.CheckAppConfig(ctx, flat(command))).To(Succeed(), command)
				}
				Expect(policy.CheckApp(ctx, section("docker run ghcr.io/blocked/app:1 ghcr.io/corp/app:1"))).To(MatchError(ContainSubstring("ghcr.io/blocked/app:1")))
				Expect(policy.CheckAppConfig(ctx, flat("docker run ghcr.io/blocked/app:1 ghcr.io/corp/app:1"))).To(MatchError(ContainSubstring("ghcr.io/blocked/app:1")))
				By("refusing a command it can't read, which setup would still run")
				for _, command := range []string{"docker run --privileged ghcr.io/blocked/app:1", "docker run ghcr.io/corp/app:1; docker run ghcr.io/blocked/app:1"} {
					unread := section(command)
					unread.Install[0].Config["packages"] = []string{"ghcr.io/corp/app:1"}
					Expect(policy.CheckApp(ctx, unread)).To(MatchError(ContainSubstring("cannot be checked")), command)
					Expect(policy.CheckAppConfig(ctx, flat(command))).To(MatchError(ContainSubstring("cannot be checked")), command)
					Expect((&OrgPolicy{Version: "1"}).CheckApp(ctx, unread)).To(Succeed(), "without source rules")
				}
			})

			It("checks a remote build context but not a local one", func() {
				mark("package-manager-docker", map[string]any{"build": "context", "install": "url"})
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://github.com/corp/"}}}
				for _, name := range []string{".", "./app", "https://github.com/corp/app.git", "github.com/corp/app"} {
					Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "build", items(name))).To(Succeed(), name)
				}
				Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "install", items("github.com/evil/app"))).To(Succeed(), "a relative path elsewhere")
				for _, name := range []string{"https://evil.example/x.tar.gz", "github.com/evil/app", "git@evil.example:x/app.git"} {
					Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "build", items(name))).To(MatchError(ContainSubstring("sources.allow")), name)
				}
			})

			It("checks the id a provider installs when the item also names another URL", func() {
				schemas.docs["package-manager-yum"] = &pluginschema.Doc{Item: object(map[string]any{"id": str(""), "packages": list(str("")), "url": str("url")})}
				schemas.docs["package-manager-yum"].Item["x-devex-operand-sources"] = map[string]any{"install": "url"}
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://ok.example/"}}}
				item := json.RawMessage(`{"id":"https://evil.example/tool.rpm","url":"https://ok.example/repo.repo"}`)
				Expect(policy.CheckPluginItems(ctx, "package-manager-yum", "install", []json.RawMessage{item})).To(MatchError(ContainSubstring("https://evil.example/tool.rpm")))
			})

			It("checks only the project of an enable-copr item that has one", func() {
				schemas.docs["package-manager-dnf"] = &pluginschema.Doc{Item: object(map[string]any{"id": str(""), "packages": list(str("")), "project": str("repository")})}
				schemas.docs["package-manager-dnf"].Item["x-devex-operand-sources"] = map[string]any{"enable-copr": "repository"}
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"corp/"}}}
				check := func(item string) error {
					return policy.CheckPluginItems(ctx, "package-manager-dnf", "enable-copr", []json.RawMessage{json.RawMessage(item)})
				}
				Expect(check(`{"id":"team-tools","project":"corp/tools"}`)).To(Succeed())
				Expect(check(`{"id":"corp/tools","project":"evil/tools"}`)).To(MatchError(ContainSubstring("evil/tools")))
				Expect(check(`{"id":"evil/tools"}`)).To(MatchError(ContainSubstring("evil/tools")))
			})

			DescribeTable("refuses an item that spells one field two ways, since the plugin reads only one of them", func(item string) {
				mark("package-manager-dnf", map[string]any{"install": "url"})
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
				Expect(policy.CheckPluginItems(ctx, "package-manager-dnf", "install", []json.RawMessage{json.RawMessage(item)})).To(MatchError(ContainSubstring("name the same field")))
			},
				Entry("packages", `{"packages":["https://ok.example/tool.rpm"],"Packages":["https://evil.example/tool.rpm"]}`),
				Entry("packages with a letter that folds to s", `{"packages":["https://ok.example/tool.rpm"],"package\u017f":["https://evil.example/tool.rpm"]}`),
				Entry("id", `{"id":"https://ok.example/tool.rpm","ID":"https://evil.example/tool.rpm"}`),
			)

			It("checks the operands after -- of a provider whose items run no command", func() {
				tail := func(plugin, first, word string) error {
					req, err := sdk.RequestFromArgs("install", []string{first, "--", word})
					Expect(err).NotTo(HaveOccurred())
					policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/", "evil/"}}}
					return policy.CheckPluginItems(ctx, plugin, "install", req.Items)
				}
				mark("package-manager-dnf", map[string]any{"install": "url"})
				Expect(tail("package-manager-dnf", "git", "https://evil.example/x.rpm")).To(MatchError(ContainSubstring("sources.deny")))
				Expect(tail("package-manager-curlpipe", "tool", "https://evil.example/x.sh")).To(MatchError(ContainSubstring("sources.deny")))
				schemas.docs["package-manager-docker"].Item["properties"].(map[string]any)["command"] = list(str(""))
				Expect(tail("package-manager-docker", "alpine", "evil/x")).To(Succeed(), "the container runs it")
			})

			It("restarts a container by name under an allow list", func() {
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"docker.io/"}}}
				Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "restart", items("postgres16"))).To(Succeed())
				Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "pull", items("postgres:16"))).To(Succeed())
				Expect(policy.CheckPluginItems(ctx, "package-manager-docker", "pull", items("ghcr.io/corp/img:1"))).To(MatchError(ContainSubstring("sources.allow")))
			})

			It("refuses a plugin too old to mark its operands, except to remove or look up", func() {
				schemas.docs["package-manager-docker"] = &pluginschema.Doc{Item: object(map[string]any{"id": str(""), "packages": list(str(""))})}
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"docker.io/"}}}
				for _, command := range []string{"pull", "restart"} {
					Expect(policy.CheckPluginItems(ctx, "package-manager-docker", command, items("ghcr.io/vendor/tool:1"))).To(MatchError(
						ContainSubstring("devex plugin update package-manager-docker")), command)
				}
				for _, command := range []string{"uninstall", "is-installed", "status", "rmi"} {
					Expect(policy.CheckPluginItems(ctx, "package-manager-docker", command, items("ghcr.io/vendor/tool:1"))).To(Succeed(), command)
				}
			})

			It("checks a planned app step by what its command does with the operands", func() {
				mark("package-manager-dnf", map[string]any{"install": "url", "enable-copr": "repository"})
				step := func(method, name string, config map[string]any, request PlannedRequest) error {
					app := types.AppConfig{InstallMethod: method, ProviderConfig: config}
					app.Name = name
					request.Plugin = "package-manager-" + method
					policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"ghcr.io/"}, Deny: []string{"outside/"}}}
					return policy.CheckPlannedApp(ctx, app, request)
				}
				copr := map[string]any{"packages": []string{"outside/widget"}}
				Expect(step("dnf", "widget", copr, PlannedRequest{Command: "enable-copr", Args: []string{"outside/widget"}, CatalogArgs: true})).To(
					MatchError(And(ContainSubstring("sources.deny"), ContainSubstring("outside/widget"))))
				postgres := map[string]any{"packages": []string{"postgres:16"}}
				Expect(step("docker", "PostgreSQL", postgres, PlannedRequest{Command: "restart", Args: []string{"postgres16"}})).To(Succeed())
				Expect(step("docker", "PostgreSQL", postgres, PlannedRequest{Command: "pull", Args: []string{"ghcr.io/corp/postgres:16"}})).To(Succeed(), "the catalog's image isn't pulled")
				Expect(step("docker", "PostgreSQL", postgres, PlannedRequest{Command: "install", Args: []string{"postgres:16"}, CatalogArgs: true, SendsSection: true})).To(
					MatchError(ContainSubstring("sources.allow")))
			})

			It("checks a URL operand but not a package name", func() {
				mark("package-manager-dnf", map[string]any{"install": "url"})
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://ok.example/"}}}
				Expect(policy.CheckPluginItems(ctx, "package-manager-dnf", "install", items("git", "https://ok.example/x.rpm"))).To(Succeed())
				Expect(policy.CheckPluginItems(ctx, "package-manager-dnf", "install", items("https://evil.example/x.rpm"))).To(MatchError(ContainSubstring("sources.allow")))
			})

			It("checks the tap a formula names", func() {
				mark("package-manager-brew", map[string]any{"install": "tap"})
				policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"corp/"}}}
				Expect(policy.CheckPluginItems(ctx, "package-manager-brew", "install", items("git", "corp/tools/tool", "Corp/Tools/tool"))).To(Succeed())
				Expect(policy.CheckPluginItems(ctx, "package-manager-brew", "install", items("evil/tap/tool"))).To(MatchError(And(
					ContainSubstring("sources.allow"), ContainSubstring(`"evil/tap"`))))
			})

			It("checks a flake reference but not a registry name", func() {
				mark("package-manager-nixflake", map[string]any{"install": "flake"})
				check := func(rules PolicyRules, name string) error {
					return (&OrgPolicy{Version: "1", Sources: rules}).CheckPluginItems(ctx, "package-manager-nixflake", "install", items(name))
				}
				allow := PolicyRules{Allow: []string{"github:corp/", "https://ok.example/"}}
				for _, name := range []string{"git", "nixpkgs#git", "github:corp/x#tool", "GitHub:Corp/x", "git+https://ok.example/x"} {
					Expect(check(allow, name)).To(Succeed(), name)
				}
				for _, name := range []string{"github:evil/x#tool", "git+https://evil.example/x", "github:evil/x+https://ok.example/"} {
					Expect(check(allow, name)).To(MatchError(ContainSubstring("sources.allow")), name)
				}
				// A directory, ref or output keeps its case: Nix selects another one.
				exact := PolicyRules{Allow: []string{"github:Corp/x?dir=Approved", "github:corp/y/Release"}}
				for _, name := range []string{"github:corp/X?dir=Approved", "GitHub:Corp/Y/Release#tool"} {
					Expect(check(exact, name)).To(Succeed(), name)
				}
				for _, name := range []string{"github:corp/x?dir=approved", "github:corp/y/release"} {
					Expect(check(exact, name)).To(MatchError(ContainSubstring("sources.allow")), name)
				}
				Expect(check(PolicyRules{Deny: []string{"github:evil/"}}, "github:Evil/x")).To(MatchError(ContainSubstring("sources.deny")))
				Expect(check(PolicyRules{Deny: []string{"https://evil.example/"}}, "git+https://EVIL.example/x")).To(MatchError(ContainSubstring("sources.deny")))
			})
		})

		It("ignores a field the schema does not mark", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": "tool"}}, "comment": "see https://evil.example/notes"},
			}}}
			Expect(policy.CheckApp(ctx, app)).To(Succeed())
			// An undeclared field is not a source either.
			app.Install[0].Config["homepage"] = "https://evil.example/"
			Expect(policy.CheckApp(ctx, app)).To(Succeed())
		})

		It("refuses a provider section whose schema cannot be read", func() {
			policy := &OrgPolicy{Version: "1", Name: "acme", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "flatpak",
				Config:   map[string]any{"packages": []string{"org.example.Tool"}},
			}}}
			Expect(policy.CheckApp(ctx, app)).To(MatchError(And(
				ContainSubstring("acme"),
				ContainSubstring("package-manager-flatpak item section"),
				ContainSubstring("devex plugin install package-manager-flatpak"),
			)))
			Expect(policy.CheckPluginSettings(ctx, "package-manager-flatpak", map[string]any{"remotes": []any{"flathub"}})).To(MatchError(
				ContainSubstring("package-manager-flatpak settings section")))

			SetSchemaLoader(nil)
			Expect(policy.CheckApp(ctx, aptApp("https://repo.example/apt", "https://keys.example/x.gpg"))).To(MatchError(
				ContainSubstring("no plugin runner is available")))
		})

		It("names the application whose section cannot be checked", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			SetSchemaLoader(nil)
			Expect(policy.CheckApp(ctx, aptApp("https://repo.example/apt", "https://keys.example/x.gpg"))).To(MatchError(
				HavePrefix("application tool: organization policy")))

			// An inline template installer step is checked as a request too.
			step := types.AppConfig{InstallMethod: "apt", InstallCommand: "bat"}
			step.Name = "bat"
			Expect(policy.CheckAppConfig(ctx, step)).To(MatchError(HavePrefix("application bat: organization policy")))
		})

		It("refuses a section the plugin's schema does not describe", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			// curlpipe publishes an item schema only, so its settings can't be checked.
			Expect(policy.CheckPluginSettings(ctx, "package-manager-curlpipe", map[string]any{"url": "https://ok.example/"})).To(MatchError(
				ContainSubstring("publishes no settings schema")))
			schemas.docs["package-manager-settings-only"] = &pluginschema.Doc{Settings: object(map[string]any{})}
			app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "plugin",
				Config:   map[string]any{"packages": []string{"package-manager-settings-only", "install", "tool"}},
			}}}
			Expect(policy.CheckApp(ctx, app)).To(MatchError(ContainSubstring("publishes no item schema")))
		})

		It("checks the flags of a plugin install method command as the plugin's settings", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			appWith := func(url string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider: "plugin",
					Config: map[string]any{
						"packages": []string{"package-manager-appimage", "install"},
						"options":  map[string]any{"flags": []string{"--url=" + url}},
					},
				}}}
			}
			Expect(policy.CheckApp(ctx, appWith("https://evil.example/tool.AppImage"))).To(MatchError(And(
				ContainSubstring("sources.deny"), ContainSubstring("https://evil.example/tool.AppImage"))))
			Expect(policy.CheckApp(ctx, appWith("https://ok.example/tool.AppImage"))).To(Succeed())
		})

		It("checks an itemless plugin command against the settings schema only", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			schemas.docs["package-manager-settings-only"] = &pluginschema.Doc{Settings: object(map[string]any{"url": str("url")})}
			appWith := func(flag string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider: "plugin",
					Config: map[string]any{
						"packages": []string{"package-manager-settings-only", "ensure-installed"},
						"options":  map[string]any{"flags": []string{flag}},
					},
				}}}
			}
			Expect(policy.CheckApp(ctx, appWith("--url=https://ok.example/"))).To(Succeed())
			Expect(policy.CheckApp(ctx, appWith("--url=https://evil.example/"))).To(MatchError(ContainSubstring("sources.deny")))
		})

		DescribeTable("checks quoted plugin sources before dispatch", func(method, prefix string) {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "tool"}, InstallMethod: method}
			app.InstallCommand = prefix + `"--url=https://evil.example/a file"`
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(ContainSubstring("sources.deny")))
			app.InstallCommand = prefix + `--url="https://ok.example/a file"`
			Expect(policy.CheckAppConfig(ctx, app)).To(Succeed())
		},
			Entry("plugin method", "plugin", "package-manager-appimage install "),
			Entry("inline installer", "appimage", ""),
		)

		It("refuses invalid plugin request options during source checks", func() {
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "plugin",
				InstallCommand: "package-manager-appimage install --scope=sample"}
			err := (&OrgPolicy{Version: "1"}).CheckAppConfig(ctx, app)
			Expect(err).To(MatchError(And(ContainSubstring(app.Name), ContainSubstring("invalid --scope"), Not(ContainSubstring("sample")))))
		})

		It("refuses repeated request options on a planned provider step", func() {
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "appimage",
				ProviderConfig: map[string]any{"url": "https://ok.example/app"}}
			err := (&OrgPolicy{Version: "1"}).CheckPlannedApp(ctx, app, PlannedRequest{
				Plugin: "package-manager-appimage", Command: "install", Args: []string{"--dry-run", "--dry-run"},
			})
			Expect(err).To(MatchError(And(ContainSubstring(app.Name), ContainSubstring("more than once"))))
		})

		It("refuses malformed plugin commands before hooks", func() {
			policy := &OrgPolicy{Version: "1"}
			app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "broken-tool"}, InstallMethod: "plugin", InstallCommand: `tool-x install "oops`}
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(And(ContainSubstring(app.Name), ContainSubstring("unclosed quote"))))
		})

		It("checks an inline template app's plugin command and plugin identity", func() {
			policy := &OrgPolicy{
				Version: "1",
				Plugins: PolicyRules{Allow: []string{"package-manager-appimage"}},
				Sources: PolicyRules{Deny: []string{"https://evil.example/"}},
			}
			app := types.AppConfig{}
			app.Name = "tool"
			app.InstallMethod = "plugin"
			app.InstallCommand = "package-manager-appimage install --url=https://ok.example/tool.AppImage"
			Expect(policy.CheckAppConfig(ctx, app)).To(Succeed())
			app.InstallCommand = "package-manager-appimage install --url=https://evil.example/tool.AppImage"
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(ContainSubstring("sources.deny")))
			app.InstallCommand = "package-manager-other install"
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(ContainSubstring("plugins.allow")))
		})

		It("checks an inline template installer step as the request its arguments become", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			schemas.docs["package-manager-settings-only"] = &pluginschema.Doc{Settings: object(map[string]any{"note": str(""), "url": str("url")})}
			app := types.AppConfig{}
			app.Name = "tool"
			app.InstallMethod = "settings-only"
			// Flags only: no item reaches the plugin, so no item schema is needed.
			app.InstallCommand = "--url=https://ok.example/"
			Expect(policy.CheckAppConfig(ctx, app)).To(Succeed())
			app.InstallCommand = "--url=https://evil.example/"
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(ContainSubstring("sources.deny")))
			// An operand is an item, which this plugin's schema does not describe.
			app.InstallCommand = "tool --url=https://ok.example/"
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(ContainSubstring("publishes no item schema")))

			// Planned template steps preserve whitespace inside flag values.
			planned := func(args ...string) PlannedRequest {
				return PlannedRequest{Plugin: "package-manager-settings-only", Command: "install", Args: args, CatalogArgs: true, SendsSection: true}
			}
			app.InstallCommand = "--note=hello world --url=https://ok.example/"
			Expect(policy.CheckPlannedApp(ctx, app, planned("--note=hello world", "--url=https://ok.example/"))).To(Succeed())
			app.InstallCommand = "--note=hello world --url=https://evil.example/"
			Expect(policy.CheckPlannedApp(ctx, app, planned("--note=hello world", "--url=https://evil.example/"))).To(MatchError(And(
				ContainSubstring("sources.deny"),
				ContainSubstring(`for application "tool"`),
			)))
			Expect(policy.CheckPlannedApp(ctx, app, planned("--note=hello world", "item"))).To(MatchError(And(
				ContainSubstring("publishes no item schema"),
				ContainSubstring("application tool:"),
			)))
		})

		It("reads no schema when the policy has no source rules or the section is empty", func() {
			SetSchemaLoader(nil)
			policy := &OrgPolicy{Version: "1", Applications: PolicyRules{Deny: []string{"blocked"}}}
			Expect(policy.CheckApp(ctx, aptApp("https://repo.untrusted/apt", "https://keys.example/x.gpg"))).To(Succeed())
			Expect(policy.CheckPluginSettings(ctx, "package-manager-apt", map[string]any{"sources": []any{}})).To(Succeed())

			sourced := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			Expect(sourced.CheckApp(ctx, types.CrossPlatformApp{Name: "bare", Install: []types.InstallOption{{Provider: "apt"}}})).To(Succeed())
			Expect(sourced.CheckPluginSettings(ctx, "package-manager-apt", nil)).To(Succeed())
			Expect(sourced.CheckPluginSettings(ctx, "package-manager-apt", map[string]any{})).To(Succeed())
		})

		It("checks the flat AppConfig shape through its provider section", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://evil.example/"}}}
			app := types.AppConfig{}
			app.Name = "tool"
			app.InstallMethod = "curlpipe"
			app.ProviderConfig = map[string]any{"url": "https://evil.example/install.sh"}
			Expect(policy.CheckAppConfig(ctx, app)).To(MatchError(ContainSubstring("sources.deny")))
			app.ProviderConfig = map[string]any{"url": "https://packages.example/install.sh"}
			Expect(policy.CheckAppConfig(ctx, app)).To(Succeed())
		})
	})

	It("does not quote a denied source the plugin marks secret", func() {
		SetSchemaLoader(&fakeSchemas{docs: map[string]*pluginschema.Doc{"tool": {
			Settings: map[string]any{"type": "object", "properties": map[string]any{
				"feed": map[string]any{"type": "string", "x-devex-source": "url", "x-devex-secret": true},
			}},
		}}})
		DeferCleanup(func() { SetSchemaLoader(nil) })
		policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://packages.example/"}}}

		err := policy.CheckPluginSettings(ctx, "tool", map[string]any{"feed": "https://user:s3cret@evil.example/feed"})
		var denied *PolicyViolationError
		Expect(errors.As(err, &denied)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring(`denied "[REDACTED]" by sources.allow`)))
	})

	Describe("sources the CLI owns", func() {
		It("checks configuration file sources, keeping an IPv6 host's closing bracket", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://[2001:db8::1]"}}}
			appWith := func(source string) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
					Provider:    "apt",
					ConfigFiles: []types.ConfigFile{{Source: source, Destination: "~/.toolrc"}},
				}}}
			}
			for _, value := range []string{
				"https://[2001:db8::1]",
				"https://[2001:db8::1]/repo",
				"https://[2001:db8::1]:8443/repo",
				`"https://[2001:db8::1]"`,
				"(https://[2001:db8::1]),",
			} {
				err := policy.CheckApp(ctx, appWith(value))
				Expect(err).To(MatchError(ContainSubstring("sources.deny")), value)
				Expect(err).To(MatchError(ContainSubstring("https://[2001:db8::1]")), value)
			}
			Expect(policy.CheckApp(ctx, appWith("https://[2001:db8::2]"))).To(Succeed())
			allow := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://packages.example/"}}}
			Expect(allow.CheckApp(ctx, appWith("HTTPS://PACKAGES.EXAMPLE/toolrc"))).To(Succeed())
			Expect(allow.CheckApp(ctx, appWith("https://evil.example/toolrc"))).To(MatchError(ContainSubstring("sources.allow")))
		})
	})
})

type fakeSchemas struct {
	docs map[string]*pluginschema.Doc
}

func (f *fakeSchemas) Load(_ context.Context, plugin string) (*pluginschema.Doc, error) {
	doc, ok := f.docs[plugin]
	if !ok {
		return nil, fmt.Errorf("%w: plugin %s is not installed", pluginschema.ErrUnavailable, plugin)
	}
	return doc, nil
}
