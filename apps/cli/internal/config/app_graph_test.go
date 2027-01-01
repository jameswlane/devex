package config_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func linuxApp(name, method, command string, deps ...string) types.CrossPlatformApp {
	cfg := map[string]any{}
	if command != "" {
		cfg["packages"] = []string{command}
	}
	return types.CrossPlatformApp{
		Name:      name,
		DependsOn: deps,
		Install: []types.InstallOption{{
			Provider:  method,
			Platforms: []string{"linux"},
			Config:    cfg,
		}},
	}
}

var _ = Describe("Application graph validation", func() {
	It("accepts providers plugin manifests declare and rejects the rest by name", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("git", "apt", "git"),
			{Name: "Terminal", Install: []types.InstallOption{{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"Microsoft.WindowsTerminal"}}}}},
		}
		Expect(config.ValidateApplicationGraph(apps)).To(BeEmpty())
		Expect(config.ClassifyInstallMethod("apt")).To(Equal(config.MethodSupported))
		Expect(config.ClassifyInstallMethod("winget")).To(Equal(config.MethodSupported))
		Expect(config.ClassifyInstallMethod("plugin")).To(Equal(config.MethodSupported))
		Expect(config.ClassifyInstallMethod("undeclaredpm")).To(Equal(config.MethodUnknown))
		Expect(config.ClassifyInstallMethod("aptt")).To(Equal(config.MethodUnknown))

		undeclared := types.CrossPlatformApp{Name: "Terminal", Install: []types.InstallOption{{Provider: "undeclaredpm", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"microsoft-windows-terminal"}}}}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{undeclared})).To(ContainElement(And(
			HaveField("Field", "install[0].provider"),
			HaveField("Message", ContainSubstring(`unknown provider "undeclaredpm": no plugin manifest declares it`)),
		)))
	})

	It("uses a provider a new plugin manifest declares, with its platforms, roles and requires (#865)", func() {
		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{
			Name: "fakepm", Plugin: "package-manager-fakepm", Platforms: []string{"linux"},
			Roles: []string{"system-packages"}, Requires: []string{"fakepm-cli"},
		}))
		app := linuxApp("tool", "fakepm", "tool")
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{app})).To(BeEmpty())
		Expect(config.SupportedInstallMethods("linux")).To(ContainElement("fakepm"))
		Expect(config.SupportedInstallMethods("macos")).NotTo(ContainElement("fakepm"))
		Expect(types.ProviderHasRole("fakepm", "system-packages")).To(BeTrue())
		Expect(app.ResolvedOption(app.Install[0]).DependsOn).To(Equal([]string{"fakepm-cli"}))

		onMac := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "fakepm", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"tool"}}}}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{onMac})).To(ContainElement(HaveField("Message", ContainSubstring(`install method "fakepm" is incompatible with macos`))))
	})

	It("does not restrict an installed provider whose manifest names no platforms", func() {
		// --plugin-info reports no platforms, so a plugin installed while its
		// registry entry is not cached declares none.
		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{Name: "localpm", Plugin: "package-manager-localpm"}))
		Expect(config.InstallMethodSupportsPlatform("localpm", "linux")).To(BeTrue())
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{linuxApp("tool", "localpm", "tool")})).To(BeEmpty())
	})

	It("rejects methods incompatible with the declared platform while accepting offline options", func() {
		bad := types.CrossPlatformApp{Name: "git", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"git"}}}}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{bad})).To(ContainElement(And(HaveField("Field", "install[0].provider"), HaveField("Message", ContainSubstring("incompatible")))))
		good := linuxApp("git", "apt", "git")
		good.Install = append(good.Install,
			types.InstallOption{Provider: "brew", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}},
			types.InstallOption{Provider: "pip", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"git"}}},
		)
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{good})).To(BeEmpty())
	})

	It("reports unknown install methods across all options with their location", func() {
		app := linuxApp("bat", "aptt", "bat")
		app.Install = append(app.Install, types.InstallOption{Provider: "dnff", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bat"}}})

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{app})

		Expect(errs).To(HaveLen(2))
		Expect(errs[0].Error()).To(And(ContainSubstring(`unknown provider "aptt"`), ContainSubstring("bat"), ContainSubstring("install[0].provider")))
		Expect(errs[1].Error()).To(ContainSubstring("install[1].provider"))
	})

	It("detects cycles spanning all-platform and OS-specific applications", func() {
		apps := []types.CrossPlatformApp{
			{Name: "A", DependsOn: []string{"B"}, Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "a"}}}}}},
			linuxApp("B", "apt", "b", "A"),
		}
		Expect(config.ValidateApplicationGraph(apps)).To(ContainElement(HaveField("Message", ContainSubstring("A -> B -> A"))))
	})

	It("reports conflicts by name and package alias only on overlapping platforms", func() {
		a := linuxApp("A", "apt", "a")
		a.Conflicts = []string{"b-package"}
		b := linuxApp("B", "apt", "b-package")
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).To(ContainElement(And(HaveField("Field", "conflicts[0]"), HaveField("Message", ContainSubstring("remove one application")))))
		b.Install = []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"b-package"}}}}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).To(BeEmpty())
		b.Install = append(b.Install, types.InstallOption{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "b-package"}}}})
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).NotTo(BeEmpty())
	})

	It("reports a conflict with any owner of a shared package, in either catalog order (#1174)", func() {
		linuxOwner := linuxApp("Linux Owner", "apt", "pkgx")
		macOwner := types.CrossPlatformApp{Name: "Mac Owner", Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"pkgx"}}}}}
		checker := linuxApp("Checker", "apt", "checker")
		checker.Conflicts = []string{"pkgx"}
		reported := ConsistOf(HaveField("Message", ContainSubstring(`"Checker" conflicts with "Linux Owner"`)))
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{linuxOwner, macOwner, checker})).To(reported)
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{macOwner, linuxOwner, checker})).To(reported)
	})

	DescribeTable("does not report a conflict when no single host can install both applications (#1213)",
		func(providerA, platformA, providerB, platformB string) {
			a := types.CrossPlatformApp{
				Name:      "App A",
				Conflicts: []string{"App B"},
				Install: []types.InstallOption{{
					Provider:  providerA,
					Platforms: []string{platformA},
					Config:    map[string]any{"packages": []string{"pkg-a"}},
				}},
			}
			b := types.CrossPlatformApp{
				Name: "App B",
				Install: []types.InstallOption{{
					Provider:  providerB,
					Platforms: []string{platformB},
					Config:    map[string]any{"packages": []string{"pkg-b"}},
				}},
			}
			Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).To(BeEmpty())
		},
		Entry("disjoint distributions (debian vs fedora)", "apt", "debian", "dnf", "fedora"),
		Entry("disjoint versions of one distribution", "apt", "ubuntu@<24.04", "apt", "ubuntu@>=24.04"),
		Entry("disjoint architectures (linux/amd64 vs linux/arm64)", "apt", "linux/amd64", "apt", "linux/arm64"),
	)

	DescribeTable("reports a conflict when some host can install both applications (#1213)",
		func(platformA, platformB string) {
			a := types.CrossPlatformApp{
				Name:      "App A",
				Conflicts: []string{"App B"},
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{platformA},
					Config:    map[string]any{"packages": []string{"pkg-a"}},
				}},
			}
			b := types.CrossPlatformApp{
				Name: "App B",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{platformB},
					Config:    map[string]any{"packages": []string{"pkg-b"}},
				}},
			}
			Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b})).To(ConsistOf(And(
				HaveField("File", "App A"),
				HaveField("Field", "conflicts[0]"),
				HaveField("Message", ContainSubstring(`"App A" conflicts with "App B"`)),
			)))
		},
		Entry("ubuntu and debian via ID_LIKE", "ubuntu", "debian"),
		Entry("overlapping versions of one distribution", "ubuntu@>=22.04", "ubuntu@<24.04"),
	)

	It("skips a non-overlapping package owner and reports a later overlapping owner (#1213)", func() {
		fedoraOwner := types.CrossPlatformApp{
			Name: "Fedora Owner",
			Install: []types.InstallOption{{
				Provider:  "dnf",
				Platforms: []string{"fedora"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		debianOwner := types.CrossPlatformApp{
			Name: "Debian Owner",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		checker := types.CrossPlatformApp{
			Name:      "Checker",
			Conflicts: []string{"pkgx"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian"},
				Config:    map[string]any{"packages": []string{"checker"}},
			}},
		}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{fedoraOwner, debianOwner, checker})).To(ConsistOf(And(
			HaveField("File", "Checker"),
			HaveField("Field", "conflicts[0]"),
			HaveField("Message", ContainSubstring(`"Checker" conflicts with "Debian Owner"`)),
		)))
	})

	It("reports a dependency cycle once, with its path", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("A", "apt", "a", "B"),
			linuxApp("B", "apt", "b", "C"),
			linuxApp("C", "apt", "c", "A"),
		}

		errs := config.ValidateApplicationGraph(apps)

		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Error()).To(ContainSubstring("dependency cycle: A -> B -> C -> A"))
	})

	It("resolves dependencies by single-word install command", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("GitHub CLI", "apt", "gh", "git"),
			linuxApp("Git", "apt", "git", "gh"),
		}
		Expect(config.ValidateApplicationGraph(apps)).To(ContainElement(
			HaveField("Message", ContainSubstring("dependency cycle")),
		))
	})

	It("treats dependencies that are not applications as native packages", func() {
		apps := []types.CrossPlatformApp{linuxApp("Neovim", "apt", "neovim", "curl", "apt")}
		Expect(config.ValidateApplicationGraph(apps)).To(BeEmpty())
	})

	It("doesn't treat a manager named in an app's own install command as a self-dependency", func() {
		apps := []types.CrossPlatformApp{
			linuxApp("Zen Browser", "flatpak", "app.zen_browser.zen", "flatpak"),
			linuxApp("flatpak", "apt", "flatpak"),
		}
		Expect(config.ValidateApplicationGraph(apps)).To(BeEmpty())
	})

	It("validates config file marker conditions, including theme files", func() {
		app := linuxApp("Neovim", "apt", "neovim")
		app.Install[0].ConfigFiles = []types.ConfigFile{{Source: "source", Destination: "destination", RequiresAny: []string{""}}}
		app.Install[0].Themes = []types.Theme{{Files: []types.ConfigFile{{Source: "source", Destination: "destination", RequiresAny: []string{"../outside"}}}}}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{app})

		Expect(errs).To(ContainElements(
			And(HaveField("Field", "install[0].config_files[0].requires_any[0]"), HaveField("Message", ContainSubstring("empty"))),
			And(HaveField("Field", "install[0].themes[0].files[0].requires_any[0]"), HaveField("Message", ContainSubstring("traversal"))),
		))
		app.Install[0].ConfigFiles[0].RequiresAny = []string{"~/.config/nvim/lazy-lock.json"}
		app.Install[0].Themes[0].Files[0].RequiresAny = []string{"~/.config/nvim/lua/config/lazy.lua"}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{app})).To(BeEmpty())
	})

	It("validates that sandbox_prerequisites resolve to catalog applications", func() {
		bwrap := linuxApp("Bubblewrap", "apt", "bubblewrap")
		agent := linuxApp("Claude Code", "curlpipe", "")
		agent.Install[0].Config = map[string]any{"url": "https://claude.ai/install.sh"}
		agent.Install[0].SandboxPrerequisites = []string{"Bubblewrap", "missing-prereq", "", "Claude Code"}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{bwrap, agent})

		Expect(errs).To(ContainElements(
			And(HaveField("Field", "install[0].sandbox_prerequisites[1]"), HaveField("Message", ContainSubstring(`unknown sandbox prerequisite "missing-prereq"`))),
			And(HaveField("Field", "install[0].sandbox_prerequisites[2]"), HaveField("Message", ContainSubstring("must not be empty"))),
			And(HaveField("Field", "install[0].sandbox_prerequisites[3]"), HaveField("Message", ContainSubstring("cannot list itself"))),
		))
		Expect(errs).To(HaveLen(3))

		agent.Install[0].SandboxPrerequisites = []string{"bubblewrap"}
		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{bwrap, agent})).To(BeEmpty())
	})

	It("does not report a false cycle when a shadowed option shares a package name (#1174)", func() {
		aaa := types.CrossPlatformApp{
			Name:      "Aaa Second",
			DependsOn: []string{"Zzz First"},
			Install: []types.InstallOption{
				{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bpkg"}}},
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"pkgx"}}},
			},
		}
		zzz := linuxApp("Zzz First", "apt", "pkgx", "pkgx")

		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{aaa, zzz})).To(BeEmpty())
	})

	It("reports a real cycle through a shared package owned by a later default option (#1174)", func() {
		aaa := types.CrossPlatformApp{
			Name: "Aaa Second",
			Install: []types.InstallOption{
				{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bpkg"}}},
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"pkgx"}}},
			},
		}
		zzz := linuxApp("Zzz First", "apt", "pkgx", "Mid App")
		mid := linuxApp("Mid App", "apt", "midpkg", "pkgx")

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{aaa, zzz, mid})
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Message).To(And(
			ContainSubstring("dependency cycle:"),
			ContainSubstring("Zzz First"),
			ContainSubstring("Mid App"),
		))
	})

	It("does not let an option for another platform claim a package name (#1174)", func() {
		aaa := types.CrossPlatformApp{
			Name:      "Aaa Second",
			DependsOn: []string{"Zzz First"},
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"aaapkg"}}},
				{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"pkgx"}}},
			},
		}
		zzz := linuxApp("Zzz First", "apt", "pkgx", "pkgx")

		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{aaa, zzz})).To(BeEmpty())
	})

	It("does not report a false cycle across disjoint distributions (#1205)", func() {
		aaa := types.CrossPlatformApp{
			Name:      "Aaa Fedora",
			DependsOn: []string{"Zzz Debian"},
			Install: []types.InstallOption{{
				Provider:  "dnf",
				Platforms: []string{"fedora"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		zzz := types.CrossPlatformApp{
			Name:      "Zzz Debian",
			DependsOn: []string{"pkgx"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}

		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{aaa, zzz})).To(BeEmpty())
	})

	It("reports a real debian cycle even when a fedora app sharing the package is listed first (#1205)", func() {
		fedoraFirst := types.CrossPlatformApp{
			Name: "Fedora First",
			Install: []types.InstallOption{{
				Provider:  "dnf",
				Platforms: []string{"fedora"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		debianA := types.CrossPlatformApp{
			Name:      "Debian A",
			DependsOn: []string{"Debian B"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		debianB := types.CrossPlatformApp{
			Name:      "Debian B",
			DependsOn: []string{"pkgx"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian"},
				Config:    map[string]any{"packages": []string{"pkgb"}},
			}},
		}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{fedoraFirst, debianA, debianB})
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Field).To(Equal("linux.depends_on"))
		Expect(errs[0].Message).To(And(
			ContainSubstring("dependency cycle:"),
			ContainSubstring("Debian A"),
			ContainSubstring("Debian B"),
		))
	})

	It("reports a real macos/arm64 cycle when an amd64 app claims the package on amd64 (#1205)", func() {
		a := types.CrossPlatformApp{
			Name:      "A",
			DependsOn: []string{"M"},
			Install: []types.InstallOption{
				{Provider: "brew", Platforms: []string{"macos/arm64"}, Config: map[string]any{"packages": []string{"a"}}},
				{ID: "alt", Provider: "brew", Platforms: []string{"macos/arm64"}, Config: map[string]any{"packages": []string{"pkgx"}}},
			},
		}
		b := types.CrossPlatformApp{
			Name: "B",
			Install: []types.InstallOption{{
				Provider:  "brew",
				Platforms: []string{"macos/amd64"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		m := types.CrossPlatformApp{
			Name:      "M",
			DependsOn: []string{"pkgx"},
			Install: []types.InstallOption{{
				Provider:  "brew",
				Platforms: []string{"macos"},
				Config:    map[string]any{"packages": []string{"m"}},
			}},
		}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{a, b, m})
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Field).To(Equal("macos.depends_on"))
		Expect(errs[0].Message).To(And(
			ContainSubstring("dependency cycle:"),
			ContainSubstring("A"),
			ContainSubstring("M"),
		))
	})

	It("does not treat debian@>=12 listed after debian@>=10 as the default for its package (#1205)", func() {
		early := types.CrossPlatformApp{
			Name: "Early",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"debian@>=10"}, Config: map[string]any{"packages": []string{"early-pkg"}}},
				{ID: "alt", Provider: "apt", Platforms: []string{"debian@>=12"}, Config: map[string]any{"packages": []string{"pkgx"}}},
			},
		}
		target := types.CrossPlatformApp{
			Name:      "Target",
			DependsOn: []string{"Mid"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian@>=12"},
				Config:    map[string]any{"packages": []string{"pkgx"}},
			}},
		}
		mid := types.CrossPlatformApp{
			Name:      "Mid",
			DependsOn: []string{"pkgx"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian@>=12"},
				Config:    map[string]any{"packages": []string{"mid-pkg"}},
			}},
		}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{early, target, mid})
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Field).To(Equal("linux.depends_on"))
		Expect(errs[0].Message).To(And(
			ContainSubstring("dependency cycle:"),
			ContainSubstring("Target"),
			ContainSubstring("Mid"),
		))
	})

	It("does not report a cycle across disjoint version ranges (#1205)", func() {
		oldApp := types.CrossPlatformApp{
			Name:      "Old Debian",
			DependsOn: []string{"New Debian"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian@<12"},
				Config:    map[string]any{"packages": []string{"old-pkg"}},
			}},
		}
		newApp := types.CrossPlatformApp{
			Name:      "New Debian",
			DependsOn: []string{"Old Debian"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian@>=12"},
				Config:    map[string]any{"packages": []string{"new-pkg"}},
			}},
		}

		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{oldApp, newApp})).To(BeEmpty())
	})

	It("reports a cycle between an ubuntu option and a debian option through ID_LIKE (#1205)", func() {
		ubuntuApp := types.CrossPlatformApp{
			Name:      "Ubuntu App",
			DependsOn: []string{"Debian App"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"ubuntu"},
				Config:    map[string]any{"packages": []string{"u-pkg"}},
			}},
		}
		debianApp := types.CrossPlatformApp{
			Name:      "Debian App",
			DependsOn: []string{"Ubuntu App"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"debian"},
				Config:    map[string]any{"packages": []string{"d-pkg"}},
			}},
		}

		errs := config.ValidateApplicationGraph([]types.CrossPlatformApp{ubuntuApp, debianApp})
		Expect(errs).To(HaveLen(1))
		Expect(errs[0].Field).To(Equal("linux.depends_on"))
		Expect(errs[0].Message).To(And(
			ContainSubstring("dependency cycle:"),
			ContainSubstring("Ubuntu App"),
			ContainSubstring("Debian App"),
		))
	})

	It("ignores edges from a debian option shadowed by the same app's same-id ubuntu option (#1205)", func() {
		shadowed := types.CrossPlatformApp{
			Name: "Shadowed",
			Install: []types.InstallOption{
				{
					Provider:  "apt",
					Platforms: []string{"debian"},
					DependsOn: []string{"Ubuntu Only"},
					Config:    map[string]any{"packages": []string{"s-pkg"}},
				},
				{
					Provider:  "apt",
					Platforms: []string{"ubuntu"},
					Config:    map[string]any{"packages": []string{"s-pkg"}},
				},
			},
		}
		ubuntuOnly := types.CrossPlatformApp{
			Name:      "Ubuntu Only",
			DependsOn: []string{"Shadowed"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"ubuntu"},
				Config:    map[string]any{"packages": []string{"u-pkg"}},
			}},
		}

		Expect(config.ValidateApplicationGraph([]types.CrossPlatformApp{shadowed, ubuntuOnly})).To(BeEmpty())
	})

	cyclePair := func(a, b string) []types.CrossPlatformApp {
		app := func(name, dependency, target string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, DependsOn: []string{dependency}, Install: []types.InstallOption{{
				Provider: "script", Platforms: []string{target}, Config: map[string]any{"command": "true"},
			}}}
		}
		return []types.CrossPlatformApp{app("A", "B", a), app("B", "A", b)}
	}

	It("uses the ID_LIKE of the matching release when it differs between releases (#1205)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"}))
		for _, shared := range [][2]string{{"linuxmint@>=21", "ubuntu"}, {"linuxmint@6", "debian"}, {"sles@>=16", "opensuse"}, {"amzn@2", "rhel"}, {"ubuntu@>=20.04,<21.10", "linuxmint"}} {
			Expect(config.ValidateApplicationGraph(cyclePair(shared[0], shared[1]))).To(HaveLen(1), "%v", shared)
		}
		for _, disjoint := range [][2]string{{"linuxmint@6", "ubuntu"}, {"sles@<16", "opensuse"}, {"amzn@>=2023", "rhel"}, {"amzn@>2018.03", "rhel"}} {
			Expect(config.ValidateApplicationGraph(cyclePair(disjoint[0], disjoint[1]))).To(BeEmpty(), "%v", disjoint)
		}
	})

	It("checks every OS, architecture, and published Linux release a platforms entry can name (#1230)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"}))
		for _, shared := range [][2]string{
			{"windows/386", "windows/386"},
			{"windows/arm", "windows"},
			{"macos/386", "macos/386"},
			{"freebsd", "freebsd"},
			{"ubuntu", "linux@>=24.10"},
			{"ubuntu", "linux@>=24.05,<24.11"},
			{"rocky", "linux@>=9.3,<9.5"},
			{"fedora", "linux@>=43,<44"},
			{"nixos", "linux@>=24.10"},
			{"sles", "linux@>=12,<13"},
			{"ubuntu", "linux@16.04"},
			{"alpine", "linux@3.22.1"},
		} {
			Expect(config.ValidateApplicationGraph(cyclePair(shared[0], shared[1]))).To(HaveLen(1), "%v", shared)
		}
		for _, disjoint := range [][2]string{
			{"windows/386", "windows/amd64"},
			{"ubuntu", "debian@>=24.10"},
			{"ubuntu", "debian@>=11,<14"},
			{"ubuntu", "linux@12"},
			{"fedora", "linux@24.04"},
			{"alpine", "linux@>=12"},
			{"sles@<15", "suse"}, // SLES 12 has no ID_LIKE
		} {
			Expect(config.ValidateApplicationGraph(cyclePair(disjoint[0], disjoint[1]))).To(BeEmpty(), "%v", disjoint)
		}
	})

	It("checks conflicts against published Linux releases without inventing impossible versions (#1230)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"}))
		conflictPair := func(a, b string) []types.CrossPlatformApp {
			return []types.CrossPlatformApp{
				{
					Name:      "A",
					Conflicts: []string{"B"},
					Install: []types.InstallOption{{
						Provider: "script", Platforms: []string{a}, Config: map[string]any{"command": "true"},
					}},
				},
				{
					Name: "B",
					Install: []types.InstallOption{{
						Provider: "script", Platforms: []string{b}, Config: map[string]any{"command": "true"},
					}},
				},
			}
		}
		Expect(config.ValidateApplicationGraph(conflictPair("ubuntu", "linux@>=24.10"))).To(ConsistOf(And(
			HaveField("File", "A"),
			HaveField("Field", "conflicts[0]"),
			HaveField("Message", ContainSubstring(`"A" conflicts with "B"`)),
		)))
		Expect(config.ValidateApplicationGraph(conflictPair("ubuntu", "linux@12"))).To(BeEmpty())
	})

	It("tests a distribution's version constraints on real releases only (#1238)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"}))
		for _, shared := range [][2]string{
			{"ubuntu@>=27.04", "ubuntu"},
			{"ubuntu@>26.10", "ubuntu@<27.10"},
			{"ubuntu@18446744073709551614", "ubuntu"}, // the largest major version must not loop forever
			{"fedora@>=50", "fedora"},
			{"rhel@>=9.10,<10", "rhel"},
			{"rocky@>=9.10,<10", "rocky"},
			{"linuxmint@>=28", "linuxmint"},
			{"ol@>=9.10,<10", "ol"},
			{"pop", "ubuntu@>26.04"},
			{"kali@>=2027.2,<2027.4", "kali"},
			{"kali@2016.2", "kali"},
			{"kali@2017.1", "kali"},
			{"kali@2017.3", "kali"},
			{"kali@2018.4", "kali"},
			{"opensuse-tumbleweed@>20240131", "opensuse-tumbleweed@<20240202"},
			{"opensuse-tumbleweed@>=20240200", "opensuse-tumbleweed@<20240300"},
			{"alpine@3.22.8", "alpine"},
			{"alpine@>=3.26", "alpine"},
			{"ubuntu@12.04", "ubuntu"},
			{"fedora@30", "fedora"},
			{"rocky@8.4", "rhel"},
		} {
			Expect(config.ValidateApplicationGraph(cyclePair(shared[0], shared[1]))).To(HaveLen(1), "%v", shared)
		}
		for _, disjoint := range [][2]string{
			{"ubuntu@>22.04", "ubuntu@<22.10"},
			{"ubuntu@>=22.04", "linux@22.05"},
			{"ubuntu@>27.10", "ubuntu@<28.04"},
			{"linuxmint@>22.3", "linuxmint@<27"},
			{"linuxmint@27.1", "linuxmint"},
			{"amzn@>2023", "amzn@<2027"},
			{"fedora@>=43.1", "fedora@<44"},
			{"centos", "rhel@>=8.1,<8.3"}, // isolates CentOS from Rocky (>=8.4), AlmaLinux (>=8.3), and RHEL (<10 has no centos ID_LIKE)
			{"pop", "ubuntu@27.04"},
			{"rocky@8.4", "centos"},
			{"opensuse-leap@>15.6", "opensuse-leap@<16"},
			{"sles@>12.5", "sles@<15"},
			{"sles@>16.6", "sles@<17"},
			{"gentoo@>2.15", "gentoo@<2.17"},
			{"opensuse-tumbleweed@>20240131", "opensuse-tumbleweed@<20240201"},
			{"kali@>2016.2", "kali@<2017.1"},
			{"kali@>2017.3", "kali@<2018.1"},
		} {
			Expect(config.ValidateApplicationGraph(cyclePair(disjoint[0], disjoint[1]))).To(BeEmpty(), "%v", disjoint)
		}
	})

	It("compares parent constraints with the parent release (#1245)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "arch", Architecture: "amd64"}))
		for _, shared := range [][2]string{
			{"linuxmint@>=22,<23", "ubuntu@24.04"},
			{"linuxmint@7", "debian@>=13"},
			{"linuxmint@27", "ubuntu@26.04"},
			{"linuxmint", "ubuntu@16.04"},
		} {
			Expect(config.ValidateApplicationGraph(cyclePair(shared[0], shared[1]))).To(HaveLen(1), "%v", shared)
		}
		for _, disjoint := range [][2]string{
			{"linuxmint@>=22", "debian@>=13"},
			{"ubuntu", "debian@>=13"},
			{"linuxmint@20", "debian"},
			{"rocky", "fedora@<45"},
		} {
			Expect(config.ValidateApplicationGraph(cyclePair(disjoint[0], disjoint[1]))).To(BeEmpty(), "%v", disjoint)
		}
	})

	It("detects dependency cycles through mise tool and npm package identifiers (#1400)", func() {
		apps := []types.CrossPlatformApp{
			{
				Name:      "Mise Tool",
				DependsOn: []string{"@scope/npm-tool"},
				Install: []types.InstallOption{{
					Provider:  "mise",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"tools": []any{
							map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
							map[string]any{"tool": "mise-cli", "version": "latest"},
						},
					},
				}},
			},
			{
				Name:      "NPM Tool",
				DependsOn: []string{"mise-cli"},
				Install: []types.InstallOption{{
					Provider:  "npm",
					Platforms: []string{"linux"},
					Config:    map[string]any{"package": "@scope/npm-tool"},
				}},
			},
		}
		Expect(config.ValidateApplicationGraph(apps)).To(ContainElement(HaveField("Message", ContainSubstring("Mise Tool -> NPM Tool -> Mise Tool"))))
	})
})
