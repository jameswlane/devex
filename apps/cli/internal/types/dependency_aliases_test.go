package types_test

import (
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
})

var _ = Describe("DependencyAliasesForOS (#1174)", func() {
	It("prefers distro-specific and architecture-specific defaults over shadowed options and isolates OS families", func() {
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

		linuxAliases := types.DependencyAliasesForOS(apps, "linux")
		Expect(linuxAliases["pkgx"]).To(Equal("Distro Default"))
		Expect(linuxAliases["a-amd64"]).To(Equal("Arch Default"))
		Expect(linuxAliases["archpkg"]).To(Equal("Arch Default"))
		// Arch Default lists linux-pkg too, but linux/arm64 always wins over it.
		Expect(linuxAliases["linux-pkg"]).To(Equal("Cross App"))
		Expect(linuxAliases).NotTo(HaveKey("macos-pkg"))

		macosAliases := types.DependencyAliasesForOS(apps, "macos")
		Expect(macosAliases["macos-pkg"]).To(Equal("Cross App"))
		Expect(macosAliases).NotTo(HaveKey("linux-pkg"))
		Expect(macosAliases).NotTo(HaveKey("pkgx"))
	})
})
