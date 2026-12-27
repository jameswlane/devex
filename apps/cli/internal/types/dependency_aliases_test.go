package types_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("DependencyAliases (#810)", func() {
	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
	})

	It("maps name, default command, and alternative command to the same app regardless of WithChannel (#810)", func() {
		app := types.CrossPlatformApp{
			Name: "GitHub CLI",
			Install: []types.InstallOption{
				{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"gh"}},
				},
				{
					ID:        "alt",
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"github-cli"}},
				},
			},
		}

		resolved, err := app.WithChannel("alt")
		Expect(err).NotTo(HaveOccurred())

		expected := map[string]string{
			"github cli": "GitHub CLI",
			"gh":         "GitHub CLI",
			"github-cli": "GitHub CLI",
		}
		Expect(types.DependencyAliases([]types.CrossPlatformApp{app})).To(Equal(expected))
		Expect(types.DependencyAliases([]types.CrossPlatformApp{resolved})).To(Equal(expected))
	})

	It("prefers an app name over a command and a default command over another app's alternative command (#810)", func() {
		altOwner := types.CrossPlatformApp{
			Name: "Alt Owner",
			Install: []types.InstallOption{
				{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"alt-default"}},
				},
				{
					ID:        "alt",
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"shared-cmd"}},
				},
			},
		}
		defaultOwner := types.CrossPlatformApp{
			Name: "Default Owner",
			Install: []types.InstallOption{
				{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"shared-cmd"}},
				},
				{
					ID:        "alt",
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"named-app"}},
				},
			},
		}
		namedApp := types.CrossPlatformApp{
			Name: "named-app",
			Install: []types.InstallOption{
				{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"named-pkg"}},
				},
			},
		}

		aliases := types.DependencyAliases([]types.CrossPlatformApp{altOwner, defaultOwner, namedApp})
		Expect(aliases["named-app"]).To(Equal("named-app"))
		Expect(aliases["shared-cmd"]).To(Equal("Default Owner"))
	})

	It("adds no alias from options for another platform (#810)", func() {
		app := types.CrossPlatformApp{
			Name: "Cross Tool",
			Install: []types.InstallOption{
				{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"cross-linux"}},
				},
				{
					Provider:  "brew",
					Platforms: []string{"macos"},
					Config:    map[string]any{"packages": []string{"cross-macos"}},
				},
			},
		}

		aliases := types.DependencyAliases([]types.CrossPlatformApp{app})
		Expect(aliases).To(Equal(map[string]string{
			"cross tool":  "Cross Tool",
			"cross-linux": "Cross Tool",
		}))
		Expect(aliases).NotTo(HaveKey("cross-macos"))
	})

	It("resolves mise tools, npm packages, and verb-provider packages while ignoring keep_on_uninstall runtimes (#1400)", func() {
		codex := types.CrossPlatformApp{
			Name: "Codex CLI",
			Install: []types.InstallOption{
				{
					Provider:  "mise",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"tools": []any{
							map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
							map[string]any{"tool": "codex", "version": "latest"},
						},
					},
				},
				{
					Provider:  "npm",
					Platforms: []string{"linux"},
					Config:    map[string]any{"package": "@openai/codex"},
				},
			},
		}
		postgres := types.CrossPlatformApp{
			Name: "PostgreSQL",
			Install: []types.InstallOption{{
				Provider:  "docker",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"postgres:16"}},
			}},
		}

		aliases := types.DependencyAliases([]types.CrossPlatformApp{codex, postgres})
		Expect(aliases).To(HaveKeyWithValue("codex", "Codex CLI"))
		Expect(aliases).To(HaveKeyWithValue("@openai/codex", "Codex CLI"))
		Expect(aliases).NotTo(HaveKey("node"))
		Expect(aliases).NotTo(HaveKey("codex@latest"))
		Expect(aliases).NotTo(HaveKey("npm:@openai/codex"))
		Expect(aliases).To(HaveKeyWithValue("postgres:16", "PostgreSQL"))
	})

	It("prefers an app installing a single package over an earlier app that bundles it (#1400)", func() {
		bundle := types.CrossPlatformApp{
			Name: "Docker Engine",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"docker-ce", "containerd.io"}},
			}},
		}
		sole := types.CrossPlatformApp{
			Name: "containerd",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"containerd.io"}},
			}},
		}

		aliases := types.DependencyAliases([]types.CrossPlatformApp{bundle, sole})
		Expect(aliases).To(HaveKeyWithValue("containerd.io", "containerd"))
		Expect(aliases).To(HaveKeyWithValue("docker-ce", "Docker Engine"))
		Expect(aliases).To(HaveKeyWithValue("docker-ce containerd.io", "Docker Engine"))
	})

	It("keeps a name an install command answers to, whatever an earlier app's package is called (#1400)", func() {
		npmApp := types.CrossPlatformApp{
			Name:    "Npm App",
			Install: []types.InstallOption{{Provider: "npm", Platforms: []string{"linux"}, Config: map[string]any{"package": "shared"}}},
		}
		aptApp := types.CrossPlatformApp{
			Name: "Apt App",
			Install: []types.InstallOption{
				{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": "apt-app"}}}},
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"shared"}}},
			},
		}

		Expect(types.DependencyAliases([]types.CrossPlatformApp{npmApp, aptApp})).To(HaveKeyWithValue("shared", "Apt App"))
	})

	It("returns trimmed, deduplicated DependencyIdentifiers in order without plugin command tokens (#1400)", func() {
		Expect(types.DependencyIdentifiers(types.InstallOption{
			Provider: "docker",
			Config:   map[string]any{"packages": []string{" postgres:16 ", "postgres:16"}},
		})).To(Equal([]string{"docker run  postgres:16  postgres:16", "postgres:16"}))

		Expect(types.DependencyIdentifiers(types.InstallOption{
			Provider: "npm",
			Config:   map[string]any{"package": " @openai/codex "},
		})).To(Equal([]string{"@openai/codex"}))

		Expect(types.DependencyIdentifiers(types.InstallOption{
			Provider: "mise",
			Config: map[string]any{
				"tools": []any{
					map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
					map[string]any{"tool": " codex ", "backend": "npm", "version": "latest"},
					map[string]any{"tool": "codex"},
				},
			},
		})).To(Equal([]string{"codex"}))

		Expect(types.DependencyIdentifiers(types.InstallOption{
			Provider: types.InstallMethodPlugin,
			Config:   map[string]any{"packages": []string{"package-manager-mise", "ensure-installed"}},
		})).To(Equal([]string{"package-manager-mise ensure-installed"}))
	})
})

var _ = Describe("DependencyAliasesForHost (#1205)", func() {
	It("prefers host-specific defaults over shadowed options and isolates OS, distro, arch, and version (#1205)", func() {
		shadowed := types.CrossPlatformApp{
			Name: "Early Shadowed",
			Install: []types.InstallOption{
				{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bpkg"}}},
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"pkgx"}}},
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"archpkg"}}},
			},
		}
		distroDefault := types.CrossPlatformApp{
			Name: "Distro Default",
			Install: []types.InstallOption{
				{Provider: "snap", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"other"}}},
				{Provider: "apt", Platforms: []string{"debian"}, Config: map[string]any{"packages": []string{"pkgx"}}},
			},
		}
		archDefault := types.CrossPlatformApp{
			Name: "Arch Default",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux/amd64"}, Config: map[string]any{"packages": []string{"a-amd64"}}},
				{Provider: "apt", Platforms: []string{"linux/arm64"}, Config: map[string]any{"packages": []string{"archpkg"}}},
				{Provider: "apt", Platforms: []string{"linux/arm64:glibc"}, Config: map[string]any{"packages": []string{"linux-pkg"}}},
			},
		}
		crossApp := types.CrossPlatformApp{
			Name: "Cross App",
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"linux-pkg"}}},
				{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"macos-pkg"}}},
			},
		}

		apps := []types.CrossPlatformApp{shadowed, distroDefault, archDefault, crossApp}

		debianArm64 := platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "arm64", Libc: platform.LibcGlibc}
		debianAliases := types.DependencyAliasesForHost(apps, "linux", debianArm64)
		Expect(debianAliases["pkgx"]).To(Equal("Distro Default"))
		Expect(debianAliases["archpkg"]).To(Equal("Arch Default"))
		Expect(debianAliases["linux-pkg"]).To(Equal("Cross App"))
		Expect(debianAliases).NotTo(HaveKey("a-amd64"))
		Expect(debianAliases).NotTo(HaveKey("macos-pkg"))

		fedoraAmd64 := platform.DetectionResult{OS: "linux", Distribution: "fedora", Version: "42", Architecture: "amd64", Libc: platform.LibcGlibc}
		fedoraAliases := types.DependencyAliasesForHost(apps, "linux", fedoraAmd64)
		Expect(fedoraAliases["pkgx"]).To(Equal("Early Shadowed"))
		Expect(fedoraAliases["a-amd64"]).To(Equal("Arch Default"))
		Expect(fedoraAliases["archpkg"]).To(Equal("Early Shadowed"))
		Expect(fedoraAliases["linux-pkg"]).To(Equal("Cross App"))
		Expect(fedoraAliases).NotTo(HaveKey("macos-pkg"))

		ubuntuArm64 := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "arm64", Libc: platform.LibcGlibc}
		ubuntuAliases := types.DependencyAliasesForHost(apps, "linux", ubuntuArm64)
		Expect(ubuntuAliases["pkgx"]).To(Equal("Distro Default"))

		macosArm64 := platform.DetectionResult{OS: "macos", Architecture: "arm64"}
		macosAliases := types.DependencyAliasesForHost(apps, "macos", macosArm64)
		Expect(macosAliases["macos-pkg"]).To(Equal("Cross App"))
		Expect(macosAliases).NotTo(HaveKey("linux-pkg"))
		Expect(macosAliases).NotTo(HaveKey("pkgx"))
	})

	It("returns selectable options per option id without shadowed options (#1205)", func() {
		app := types.CrossPlatformApp{
			Name:      "Tool",
			DependsOn: []string{"base-dep"},
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"debian"}, DependsOn: []string{"debian-dep"}, Config: map[string]any{"packages": []string{"tool-deb"}}},
				{Provider: "apt", Platforms: []string{"ubuntu"}, DependsOn: []string{"ubuntu-dep"}, Config: map[string]any{"packages": []string{"tool-ubu"}}},
				{ID: "alt", Provider: "snap", Platforms: []string{"linux"}, DependsOn: []string{"snap-dep"}, Config: map[string]any{"packages": []string{"tool-snap"}}},
				{ID: "mac", Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"tool-mac"}}},
			},
		}

		ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64", Libc: platform.LibcGlibc}
		ubuntuOpts := app.SelectableOptionsForHost("linux", ubuntu)
		Expect(ubuntuOpts).To(HaveLen(2))
		Expect(ubuntuOpts[0].InstallCommand()).To(Equal("tool-ubu"))
		Expect(ubuntuOpts[0].DependsOn).To(Equal([]string{"base-dep", "ubuntu-dep"}))
		Expect(ubuntuOpts[1].InstallCommand()).To(Equal("tool-snap"))
		Expect(ubuntuOpts[1].DependsOn).To(Equal([]string{"base-dep", "snap-dep"}))

		debian := platform.DetectionResult{OS: "linux", Distribution: "debian", Version: "12", Architecture: "amd64", Libc: platform.LibcGlibc}
		debianOpts := app.SelectableOptionsForHost("linux", debian)
		Expect(debianOpts).To(HaveLen(2))
		Expect(debianOpts[0].InstallCommand()).To(Equal("tool-deb"))
		Expect(debianOpts[0].DependsOn).To(Equal([]string{"base-dep", "debian-dep"}))
		Expect(debianOpts[1].InstallCommand()).To(Equal("tool-snap"))

		windows := platform.DetectionResult{OS: "windows", Architecture: "amd64"}
		Expect(app.SelectableOptionsForHost("windows", windows)).To(BeEmpty())
	})
})
