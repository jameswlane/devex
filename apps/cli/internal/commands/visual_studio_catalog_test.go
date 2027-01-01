package commands_test

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Visual Studio catalog", func() {
	It("offers six opt-in Windows channels with the desktop workload and SDK", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "visual-studio.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		Expect(app.Name).To(Equal("Visual Studio"))
		Expect(app.Default).To(BeFalse())
		Expect(app.Validate()).To(Succeed())
		Expect(app.Channels()).To(HaveLen(6))
		Expect(app.SelectedOption().Official).To(BeTrue())
		for name, suffix := range map[string]string{
			"official": "Community", "professional": "Professional", "enterprise": "Enterprise",
			"community-2022": "2022.Community", "professional-2022": "2022.Professional", "enterprise-2022": "2022.Enterprise",
		} {
			selected, _, err := channels.ResolveForInstall(app, channels.Preferences{Channel: name}, "")
			Expect(err).NotTo(HaveOccurred())
			configured, _, err := channels.ResolveForInstall(app, channels.Preferences{AppChannels: map[string]string{"visual-studio": name}}, "")
			Expect(err).NotTo(HaveOccurred())
			Expect(configured.SelectedOption()).To(Equal(selected.SelectedOption()))
			opt := selected.SelectedOption()
			Expect(opt.Provider).To(Equal("winget"))
			Expect(opt.Scope).To(Equal("system"))
			Expect(opt.Packages()).To(Equal([]string{"Microsoft.VisualStudio." + suffix}))
			Expect(opt.SystemRequirements.MinDiskSpaceMB).To(BeNumerically("==", 20480))
			Expect(opt.Config["visual_studio"]).To(Equal(map[string]any{
				"workloads": []any{"Microsoft.VisualStudio.Workload.ManagedDesktop"}, "windows_sdk": "10.0.26100",
			}))
		}
		for _, osName := range []string{"linux", "darwin"} {
			_, ok := app.SelectedOptionForPlatform(osName, platform.DetectionResult{OS: osName, Architecture: "amd64"})
			Expect(ok).To(BeFalse())
		}
	})
})
