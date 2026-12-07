package security

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Organization policy", func() {
	var home, teamDir string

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
			Expect(policy.CheckApp(types.CrossPlatformApp{Name: "allowed", Install: []types.InstallOption{{Provider: "apt"}}})).To(Succeed())
			Expect(policy.CheckApp(types.CrossPlatformApp{Name: "blocked-app", Install: []types.InstallOption{{Provider: "apt"}}})).To(MatchError(And(ContainSubstring("acme 1"), ContainSubstring("applications.deny"), ContainSubstring("devex policy show"))))
			Expect(policy.CheckApp(types.CrossPlatformApp{Name: "allowed", Install: []types.InstallOption{{Provider: "curlpipe"}}})).To(MatchError(ContainSubstring("install_methods.deny")))
			Expect(policy.CheckPlugin("package-manager-apt")).To(Succeed())
			Expect(policy.CheckPlugin("unrelated")).To(MatchError(ContainSubstring("plugins.allow")))
		})

		It("matches names case-insensitively, like application lookup", func() {
			policy := &OrgPolicy{Version: "1", Applications: PolicyRules{Deny: []string{"lazygit"}}}
			Expect(policy.CheckApp(types.CrossPlatformApp{Name: "LazyGit", Install: []types.InstallOption{{Provider: "apt"}}})).To(MatchError(ContainSubstring("applications.deny")))
		})

		It("checks every http(s) URL inside a provider section recursively", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://keys.example/"}}}
			app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"tool"},
					"sources": []any{
						map[string]any{
							"name":            "tool",
							"uri":             "https://repo.untrusted/apt",
							"suites":          []string{"stable"},
							"components":      []string{"main"},
							"key_url":         "https://keys.example/x.gpg",
							"key_fingerprint": "7F38BBB59D064DBCB3D84D725612B36462313325",
						},
					},
				},
			}}}
			Expect(policy.CheckApp(app)).To(MatchError(ContainSubstring("https://repo.untrusted/apt")))

			// Disallowed key_url is also caught without knowing apt field names.
			policyRepoOnly := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://repo.untrusted/"}}}
			Expect(policyRepoOnly.CheckApp(app)).To(MatchError(ContainSubstring("https://keys.example/x.gpg")))
		})

		It("checks only the selected configuration, not unused options", func() {
			policy := &OrgPolicy{Version: "1", InstallMethods: PolicyRules{Allow: []string{"apt"}}}
			app := types.CrossPlatformApp{Name: "gh", Install: []types.InstallOption{{Provider: "apt"}, {Provider: "dnf"}}}
			Expect(policy.CheckApp(app)).To(Succeed())
		})

		It("checks URL prefixes and hook scope and command rules", func() {
			policy := &OrgPolicy{
				Version: "1", Name: "acme",
				Sources:   PolicyRules{Allow: []string{"https://packages.example/"}, Deny: []string{"https://packages.example/blocked/"}},
				Privilege: OrgPrivilegePolicy{MaxScope: "user"},
				Security:  OrgSecurityPolicy{DenyCommands: []string{`forbidden`}},
			}
			app := types.CrossPlatformApp{Name: "app", Install: []types.InstallOption{{
				Provider: "curlpipe",
				Hooks:    types.Hooks{PreInstall: []types.InstallCommand{{Shell: "echo allowed"}}},
				Config:   map[string]any{"options": map[string]any{"url": "https://packages.example/app/install.sh"}},
			}}}
			Expect(policy.CheckApp(app)).To(Succeed())
			app.Install[0].Config = map[string]any{"options": map[string]any{"url": "https://packages.example/blocked/install.sh"}}
			Expect(policy.CheckApp(app)).To(MatchError(ContainSubstring("sources.deny")))
			app.Install[0].Config = map[string]any{"options": map[string]any{"url": "https://evil.example/install.sh"}}
			Expect(policy.CheckApp(app)).To(MatchError(ContainSubstring("sources.allow")))
			Expect(policy.CheckHook("echo forbidden", sdk.ScopeUser)).To(MatchError(ContainSubstring("security.deny_commands")))
			Expect(policy.CheckHook("echo ok", sdk.ScopeSystem)).To(MatchError(ContainSubstring("privilege.max_scope")))
		})

		It("matches URL schemes and hosts case-insensitively in both app sources and plugin settings", func() {
			policy := &OrgPolicy{
				Version: "1",
				Sources: PolicyRules{Deny: []string{"https://evil.example"}},
			}
			app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{"tool"},
					"sources": []any{
						map[string]any{
							"name":    "tool",
							"uri":     "HTTPS://EVIL.EXAMPLE/apt",
							"key_url": "HTTPS://evil.example/key",
						},
					},
				},
			}}}
			Expect(policy.CheckApp(app)).To(MatchError(ContainSubstring("sources.deny")))

			// Same case-insensitive check for plugin settings (plugins.package-manager-apt.sources).
			Expect(policy.CheckPluginSettings(map[string]any{
				"sources": []any{
					map[string]any{
						"name":    "corp",
						"uri":     "https://ok.example/apt",
						"key_url": "HTTPS://evil.example/key",
					},
				},
			})).To(MatchError(ContainSubstring("sources.deny")))
		})

		It("keeps the closing bracket of an IPv6 host when trimming URL tokens (round 4 item 7)", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Deny: []string{"https://[2001:db8::1]"}}}
			appWith := func(values map[string]any) types.CrossPlatformApp {
				return types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "apt", Config: values}}}
			}

			for _, value := range []string{
				"https://[2001:db8::1]",
				"https://[2001:db8::1]/repo",
				"https://[2001:db8::1]:8443/repo",
				`"https://[2001:db8::1]"`,
				"[https://[2001:db8::1]]",
				"(https://[2001:db8::1]),",
				"deb [arch=amd64] https://[2001:db8::1] stable main",
			} {
				err := policy.CheckApp(appWith(map[string]any{"sources": []any{map[string]any{"uri": value}}}))
				Expect(err).To(MatchError(ContainSubstring("sources.deny")), value)
				Expect(err).To(MatchError(ContainSubstring("https://[2001:db8::1]")), value)
			}

			Expect(policy.CheckPluginSettings(map[string]any{
				"sources": []any{map[string]any{"uri": "https://[2001:db8::1]"}},
			})).To(MatchError(ContainSubstring("sources.deny")))

			// Other hosts and a trailing bracket after a non-IPv6 URL still behave.
			Expect(policy.CheckApp(appWith(map[string]any{"uri": "https://[2001:db8::2]"}))).To(Succeed())
			allow := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://packages.example/apt"}}}
			Expect(allow.CheckApp(appWith(map[string]any{"uri": "[https://packages.example/apt]"}))).To(Succeed())
			Expect(allow.CheckApp(appWith(map[string]any{"uri": "https://[2001:db8::1]]"}))).To(MatchError(ContainSubstring("https://[2001:db8::1]")))
		})

		It("blocks disallowed custom tap URLs in brew item config and plugin settings", func() {
			policy := &OrgPolicy{Version: "1", Sources: PolicyRules{Allow: []string{"https://git.corp.example/"}}}
			deniedApp := types.CrossPlatformApp{
				Name: "tapped-tool",
				Install: []types.InstallOption{{
					Provider: "brew",
					Config: map[string]any{
						"packages": []string{"evil/tap/tool"},
						"tap": map[string]any{
							"name": "evil/tap",
							"url":  "https://untrusted.example/homebrew-tap.git",
						},
					},
				}},
			}
			Expect(policy.CheckApp(deniedApp)).To(MatchError(And(
				ContainSubstring("sources.allow"),
				ContainSubstring("https://untrusted.example/homebrew-tap.git"),
			)))

			allowedApp := types.CrossPlatformApp{
				Name: "corp-tool",
				Install: []types.InstallOption{{
					Provider: "brew",
					Config: map[string]any{
						"packages": []string{"corp/tools/tool"},
						"tap": map[string]any{
							"name": "corp/tools",
							"url":  "https://git.corp.example/homebrew-tools.git",
						},
					},
				}},
			}
			Expect(policy.CheckApp(allowedApp)).To(Succeed())

			Expect(policy.CheckPluginSettings(map[string]any{
				"taps": []any{
					map[string]any{
						"name": "evil/tap",
						"url":  "https://untrusted.example/homebrew-tap.git",
					},
				},
			})).To(MatchError(ContainSubstring("sources.allow")))
		})
	})
})
