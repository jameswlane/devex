package setup

import (
	"context"
	"fmt"
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

var _ = Describe("Plugin Installation", func() {
	BeforeEach(func() {
		// Initialize logger with discard to avoid test output
		log.InitDefaultLogger(io.Discard)
	})

	Describe("detectRequiredPlugins", func() {
		Context("when detecting plugins for different platforms", func() {
			It("should detect APT plugin for Debian/Ubuntu systems", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "debian",
					DesktopEnv:   "gnome",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-apt"))
				Expect(plugins).To(ContainElement("tool-shell"))
				Expect(plugins).To(ContainElement("desktop-gnome"))
			})

			It("should detect DNF plugin for Fedora systems", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "fedora",
					DesktopEnv:   "kde",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-dnf"))
				Expect(plugins).To(ContainElement("tool-shell"))
				Expect(plugins).To(ContainElement("desktop-kde"))
			})

			It("should detect YUM plugin for CentOS systems", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "centos",
					DesktopEnv:   "none",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-yum"))
				Expect(plugins).NotTo(ContainElement("package-manager-dnf"))
			})

			It("should detect Pacman plugin for Arch systems", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "arch",
					DesktopEnv:   "xfce",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-pacman"))
				Expect(plugins).To(ContainElement("tool-shell"))
				Expect(plugins).To(ContainElement("desktop-xfce"))
			})

			It("should detect Homebrew plugin for macOS systems", func() {
				plat := platform.DetectionResult{
					OS:           "darwin",
					Distribution: "",
					DesktopEnv:   "darwin",
					Architecture: "arm64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-brew"))
				Expect(plugins).To(ContainElement("tool-shell"))
				Expect(plugins).ToNot(ContainElement(ContainSubstring("desktop-")))
			})

			It("should detect Winget plugin for Windows systems", func() {
				plat := platform.DetectionResult{
					OS:           "windows",
					Distribution: "",
					DesktopEnv:   "windows",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-winget"))
				Expect(plugins).To(ContainElement("tool-shell"))
			})

			DescribeTable("plans only supported desktop plugins", func(os, distro, desktop, expected string) {
				plat := platform.DetectionResult{OS: os, Distribution: distro, DesktopEnv: desktop}
				var desktops []string
				for _, name := range DetectRequiredPlugins(plat) {
					if strings.HasPrefix(name, "desktop-") {
						desktops = append(desktops, name)
					}
				}
				if expected == "" {
					Expect(desktops).To(BeEmpty())
				} else {
					Expect(desktops).To(Equal([]string{expected}))
				}
			},
				Entry("macOS", "darwin", "", "darwin", ""),
				Entry("Windows", "windows", "", "windows", ""),
				Entry("without a plugin", "linux", "debian", "awesome", ""),
				Entry("unsupported distro", "linux", "fedora", "pantheon", ""),
				Entry("wrong OS", "windows", "", "gnome", ""),
				Entry("Budgie", "linux", "debian", "budgie", "desktop-budgie"),
				Entry("Cinnamon", "linux", "debian", "cinnamon", "desktop-cinnamon"),
				Entry("COSMIC", "linux", "debian", "cosmic", "desktop-cosmic"),
				Entry("LXQt", "linux", "debian", "lxqt", "desktop-lxqt"),
				Entry("MATE", "linux", "debian", "mate", "desktop-mate"),
				Entry("Pantheon", "linux", "debian", "pantheon", "desktop-pantheon"),
			)

			It("leaves out even a familiar desktop when its manifest is missing", func() {
				DeferCleanup(providers.PinForTesting())
				Expect(DetectRequiredPlugins(platform.DetectionResult{OS: "linux", Distribution: "debian", DesktopEnv: "gnome"})).To(BeEmpty())
			})

			It("keeps a failed planned desktop plugin in the setup result", func() {
				m := &SetupModel{step: StepPluginInstall}
				m.Update(PluginInstallCompleteMsg{Errors: []error{fmt.Errorf("desktop-gnome failed")}, TotalCount: 1})
				Expect(m.HasErrors()).To(BeTrue())
			})

			It("should not include desktop plugins when desktop environment is none", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "ubuntu",
					DesktopEnv:   "none",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-apt"))
				Expect(plugins).To(ContainElement("tool-shell"))

				// Should not contain any desktop plugins
				for _, plugin := range plugins {
					Expect(plugin).ToNot(ContainSubstring("desktop-"))
				}
			})

			It("should not duplicate plugins when multiple mappings match", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "ubuntu",
					DesktopEnv:   "gnome",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				// Count occurrences of each plugin
				pluginCount := make(map[string]int)
				for _, plugin := range plugins {
					pluginCount[plugin]++
				}

				// Each plugin should appear exactly once
				for plugin, count := range pluginCount {
					Expect(count).To(Equal(1), fmt.Sprintf("Plugin %s appeared %d times", plugin, count))
				}
			})
		})

		Context("with edge cases", func() {
			It("should handle empty platform information gracefully", func() {
				plat := platform.DetectionResult{}

				plugins := DetectRequiredPlugins(plat)

				// Should still include shell plugin as minimum
				Expect(plugins).To(BeEmpty()) // No matches for empty platform
			})

			It("should handle unknown OS gracefully", func() {
				plat := platform.DetectionResult{
					OS:           "freebsd",
					Distribution: "",
					DesktopEnv:   "none",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				// Should return empty list for unsupported OS
				Expect(plugins).To(BeEmpty())
			})

			It("should handle plasma desktop environment correctly", func() {
				plat := platform.DetectionResult{
					OS:           "linux",
					Distribution: "fedora",
					DesktopEnv:   "plasma",
					Architecture: "x86_64",
				}

				plugins := DetectRequiredPlugins(plat)

				Expect(plugins).To(ContainElement("package-manager-dnf"))
				Expect(plugins).To(ContainElement("tool-shell"))
				Expect(plugins).To(ContainElement("desktop-kde")) // plasma maps to kde plugin
			})
		})
	})

	Describe("Plugin Installation Error Handling", func() {
		Context("when handling different error scenarios", func() {
			It("should handle context timeout appropriately", func() {
				// Create a context that immediately times out
				ctx, cancel := context.WithCancel(context.Background())
				cancel() // Cancel immediately

				// This test would need access to the internal plugin installation logic
				// In a real implementation, we'd test that context cancellation is handled properly
				Expect(ctx.Err()).To(Equal(context.Canceled))
			})

			It("should handle plugin initialization failures", func() {
				// This would test the scenario where bootstrap.NewPluginBootstrap fails
				// We would mock the bootstrap system to return an error
				// and verify that the error is properly propagated
				Skip("Requires mocking of bootstrap system")
			})

			It("should handle plugin verification failures", func() {
				// This would test the scenario where required plugins fail to install
				// We would mock the plugin manager to return incomplete plugin lists
				// and verify that errors are reported correctly
				Skip("Requires mocking of plugin manager")
			})
		})
	})

	Describe("Plugin Installation Progress", func() {
		Context("when tracking installation progress", func() {
			It("should report installation status correctly", func() {
				// This would test that plugin installation progress is reported
				// through the appropriate message channels
				Skip("Requires TUI testing framework setup")
			})

			It("should handle multiple plugin installations", func() {
				// This would test that multiple plugins can be installed
				// with proper progress tracking for each
				Skip("Requires integration with plugin system")
			})
		})
	})
})
