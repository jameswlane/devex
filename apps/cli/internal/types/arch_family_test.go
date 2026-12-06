package types_test

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var (
	archLinux   = platform.DetectionResult{Distribution: "arch", Architecture: "amd64"}
	manjaro     = platform.DetectionResult{Distribution: "manjaro", DistributionLike: []string{"arch"}, Version: "25.0.10", Architecture: "amd64"}
	endeavourOS = platform.DetectionResult{Distribution: "endeavouros", DistributionLike: []string{"arch"}, Architecture: "amd64"}
	debian13    = platform.DetectionResult{Distribution: "debian", Version: "13", Architecture: "amd64"}
	ubuntu2404  = platform.DetectionResult{Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
	fedora44    = platform.DetectionResult{Distribution: "fedora", Version: "44", Architecture: "amd64"}
)

var _ = Describe("InstallOption.MatchesCurrentPlatform", func() {
	supported := func(detected platform.DetectionResult, platforms ...string) bool {
		defer types.PinCatalogOSForTesting("linux")()
		defer types.PinCatalogArchForTesting("amd64")()
		defer types.PinCatalogPlatformForTesting(detected)()
		opt := types.InstallOption{Provider: "pacman", Platforms: platforms}
		return opt.MatchesCurrentPlatform()
	}

	DescribeTable("matches an Arch rule only on Arch-based systems",
		func(detected platform.DetectionResult, want bool) {
			Expect(supported(detected, "arch")).To(Equal(want))
		},
		Entry("Arch", archLinux, true),
		Entry("Manjaro through ID_LIKE", manjaro, true),
		Entry("EndeavourOS through ID_LIKE", endeavourOS, true),
		Entry("Debian", debian13, false),
		Entry("Ubuntu", ubuntu2404, false),
		Entry("Fedora", fedora44, false),
	)

	It("checks the detected version", func() {
		Expect(supported(ubuntu2404, "ubuntu@>=24.04")).To(BeTrue())
		Expect(supported(platform.DetectionResult{Distribution: "ubuntu", Version: "22.04", Architecture: "amd64"}, "ubuntu@>=24.04")).To(BeFalse())
	})

	It("checks the detected architecture", func() {
		Expect(supported(archLinux, "arch/x86_64")).To(BeTrue())
		Expect(supported(archLinux, "arch/arm64")).To(BeFalse())
	})

	It("picks the Arch option only on Arch-based systems", func() {
		defer types.PinCatalogOSForTesting("linux")()
		app := types.CrossPlatformApp{Install: []types.InstallOption{
			{Provider: "apt", Platforms: []string{"debian"}},
			{Provider: "pacman", Platforms: []string{"arch"}},
		}}
		for detected, method := range map[*platform.DetectionResult]string{
			&archLinux: "pacman", &manjaro: "pacman", &endeavourOS: "pacman",
			&debian13: "apt", &ubuntu2404: "apt",
		} {
			restore := types.PinCatalogPlatformForTesting(*detected)
			Expect(app.SelectedOption().Provider).To(Equal(method), detected.Distribution)
			restore()
		}
	})
})

// Every shipped entry with Arch or Manjaro rules selects the same way on Arch,
// Manjaro and EndeavourOS, and never selects them on other distributions.
var _ = Describe("Shipped catalog Arch-family selection", func() {
	var apps map[string]types.CrossPlatformApp

	BeforeEach(func() {
		files, err := filepath.Glob("../../config/applications/*/*.yaml")
		Expect(err).NotTo(HaveOccurred())
		Expect(files).NotTo(BeEmpty())
		apps = map[string]types.CrossPlatformApp{}
		for _, file := range files {
			data, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed(), file)
			apps[file] = app
		}
	})

	archOnly := func(opt types.InstallOption) bool {
		if len(opt.Platforms) == 0 {
			return false
		}
		for _, raw := range opt.Platforms {
			spec, err := types.ParsePlatformSpec(raw)
			if err != nil {
				return false
			}
			if spec.Target != "arch" && spec.Target != "manjaro" && spec.Target != "endeavouros" {
				return false
			}
		}
		return true
	}

	selected := func(app types.CrossPlatformApp, detected platform.DetectionResult) types.InstallOption {
		defer types.PinCatalogOSForTesting("linux")()
		defer types.PinCatalogArchForTesting("amd64")()
		defer types.PinCatalogPlatformForTesting(detected)()
		return app.SelectedOption()
	}

	It("selects identically on Arch, Manjaro and EndeavourOS", func() {
		pacman := 0
		for file, app := range apps {
			onArch := selected(app, archLinux)
			Expect(selected(app, manjaro).Provider).To(Equal(onArch.Provider), file)
			Expect(selected(app, endeavourOS).Provider).To(Equal(onArch.Provider), file)
			if onArch.Provider == "pacman" {
				pacman++
			}
		}
		Expect(pacman).To(BeNumerically(">", 10))
	})

	It("never selects an Arch-only method on Debian, Ubuntu or Fedora", func() {
		for file, app := range apps {
			for _, detected := range []platform.DetectionResult{debian13, ubuntu2404, fedora44} {
				opt := selected(app, detected)
				Expect(archOnly(opt)).To(BeFalse(), "%s on %s", file, detected.Distribution)
				Expect(opt.Provider).NotTo(BeElementOf("pacman", "yay"), "%s on %s", file, detected.Distribution)
			}
		}
	})
})
