package commands_test

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/stackdetect"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Build Essential application catalog", func() {
	var app types.CrossPlatformApp
	BeforeEach(func() {
		app = types.CrossPlatformApp{}
		data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "development", "build-essential.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
	})

	It("selects verifiable Visual Studio 2022 Build Tools for CMake on Windows", func() {
		opt, ok := app.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal("winget"))
		Expect(opt.Official).To(BeFalse(), "Microsoft names only the newest Build Tools")
		Expect(opt.Scope).To(Equal("system"))
		Expect(opt.SystemRequirements.MinDiskSpaceMB).To(BeNumerically(">=", 10240))
		Expect(opt.Packages()).To(Equal([]string{"Microsoft.VisualStudio.2022.BuildTools"}))
		Expect(opt.Config["visual_studio"]).To(Equal(map[string]any{
			"workloads":  []any{"Microsoft.VisualStudio.Workload.VCTools"},
			"components": []any{"Microsoft.VisualStudio.Component.VC.Tools.x86.x64", "Microsoft.VisualStudio.Component.Windows11SDK.26100", "Microsoft.VisualStudio.Component.VC.CMake.Project"},
		}))
		suggestions := stackdetect.Suggest([]stackdetect.Technology{{Name: "CMake"}}, []types.CrossPlatformApp{app}, nil)
		Expect(suggestions).To(HaveLen(1))
		Expect(suggestions[0].Technologies).To(ConsistOf("CMake"))
	})

	DescribeTable("uses the distribution's Development Tools group ID with dnf", func(distro string, like []string, version, group string) {

		selected, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
			OS: "linux", Distribution: distro, DistributionLike: like, Version: version, Architecture: "amd64",
		})
		Expect(ok).To(BeTrue())
		Expect(selected.Provider).To(Equal("dnf"))
		for _, command := range []string{selected.InstallCommand(), selected.UninstallCommand()} {
			Expect(strings.Fields(command)[0]).To(Equal(group))
		}
	},
		Entry("Fedora 44", "fedora", nil, "44", "@development-tools"),
		Entry("Amazon Linux 2023", "amzn", []string{"fedora"}, "2023", "@development"),
		Entry("CentOS Stream 9", "centos", []string{"rhel", "fedora"}, "9", "@development"),
		Entry("RHEL 9", "rhel", []string{"fedora"}, "9.4", "@development"),
		Entry("Rocky Linux 9", "rocky", []string{"rhel", "centos", "fedora"}, "9.4", "@development"),
		Entry("AlmaLinux 9", "almalinux", []string{"rhel", "centos", "fedora"}, "9.4", "@development"),
	)
})
