package types_test

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("AppConfig", func() {
	Context("Validate", func() {
		It("returns an error if the name is empty", func() {
			app := types.AppConfig{
				InstallMethod: "apt",
			}
			err := app.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("app name is required"))
		})

		It("returns an error if the install method is empty", func() {
			app := types.AppConfig{
				BaseConfig: types.BaseConfig{
					Name: "TestApp",
				},
			}
			err := app.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("install method is required"))
		})

		It("returns an error if APT sources are invalid", func() {
			app := types.AppConfig{
				BaseConfig: types.BaseConfig{
					Name: "TestApp",
				},
				InstallMethod: "apt",
				AptSources: []types.AptSource{
					{SourceRepo: "", SourceName: ""},
				},
			}
			err := app.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("APT source at index 0 must have repo and list_file defined"))
		})

		It("validates successfully with valid fields", func() {
			app := types.AppConfig{
				BaseConfig: types.BaseConfig{
					Name: "TestApp",
				},
				InstallMethod: "curlpipe",
				DownloadURL:   "https://example.com",
			}
			err := app.Validate()
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

var _ = Describe("DockerOptions", func() {
	Context("Validate", func() {
		It("returns an error if ContainerName is empty", func() {
			options := types.DockerOptions{}
			err := options.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("container name is required"))
		})

		It("validates successfully with a valid ContainerName", func() {
			options := types.DockerOptions{
				ContainerName: "test-container",
			}
			err := options.Validate()
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

var _ = Describe("Font", func() {
	Context("Validate", func() {
		It("returns an error if Name is empty", func() {
			font := types.Font{
				Method: "url",
			}
			err := font.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("font name is required"))
		})

		It("returns an error if Method is empty", func() {
			font := types.Font{
				Name: "TestFont",
			}
			err := font.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("install method is required"))
		})

		It("validates successfully with valid fields", func() {
			font := types.Font{
				Name:   "TestFont",
				Method: "url",
			}
			err := font.Validate()
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

var _ = Describe("AptSource", func() {
	It("allows creation with all fields", func() {
		source := types.AptSource{
			KeySource:      "https://example.com/key",
			KeyName:        "example-key",
			SourceRepo:     "http://example.com/repo",
			SourceName:     "example-repo",
			RequireDearmor: true,
		}

		Expect(source.KeySource).To(Equal("https://example.com/key"))
		Expect(source.KeyName).To(Equal("example-key"))
		Expect(source.SourceRepo).To(Equal("http://example.com/repo"))
		Expect(source.SourceName).To(Equal("example-repo"))
		Expect(source.RequireDearmor).To(BeTrue())
	})
})

var _ = Describe("Linux catalog selection", func() {
	It("prefers a matching distro-specific option over a generic linux option", func() {
		app := types.CrossPlatformApp{
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"linux"}},
				{Provider: "dnf", Platforms: []string{"fedora"}},
			},
		}
		fedora, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "fedora", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(fedora.Provider).To(Equal("dnf"))

		unmatched, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "unmatched", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(unmatched.Provider).To(Equal("apt"))
	})

	It("matches the exact ID before parent IDs, then parents in order, then generic fallback", func() {
		app := types.CrossPlatformApp{
			Install: []types.InstallOption{
				{Provider: "apk", Platforms: []string{"alpine"}},
				{ID: "ubuntu-apt", Provider: "apt", Platforms: []string{"ubuntu"}},
				{ID: "mint-apt", Provider: "apt", Platforms: []string{"linuxmint"}},
				{Provider: "snap", Platforms: []string{"linux"}},
			},
		}
		mint, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(mint.OptionID()).To(Equal("mint-apt"))

		pop, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "pop", DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(pop.OptionID()).To(Equal("ubuntu-apt"))

		other, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "unmatched", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(other.Provider).To(Equal("snap"))
	})

	It("prefers an exact distro match over an ID_LIKE parent match regardless of list order", func() {
		app := types.CrossPlatformApp{
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"debian"}},
				{Provider: "other", Platforms: []string{"linuxmint"}},
			},
		}
		mint, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(mint.Provider).To(Equal("other"))
	})

	DescribeTable("honors version and architecture requirements on options", func(version, arch, requirement string, parents []string, matches bool) {
		app := types.CrossPlatformApp{
			Install: []types.InstallOption{
				{Provider: "apk", Platforms: []string{"alpine"}},
				{Provider: "apt", Platforms: []string{"ubuntu@" + requirement + "/x86_64"}},
			},
		}
		distro := "ubuntu"
		if len(parents) > 0 {
			distro = "pop"
		}
		selected, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: distro, DistributionLike: parents, Version: version, Architecture: arch})
		if matches {
			Expect(ok).To(BeTrue())
			Expect(selected.Provider).To(Equal("apt"))
		} else {
			Expect(ok).To(BeFalse())
		}
	},
		Entry("too old", "24.04", "amd64", "25.10+", nil, false),
		Entry("minimum", "25.10", "amd64", "25.10+", nil, true),
		Entry("newer", "26.04", "x86_64", "25.10+", nil, true),
		Entry("wrong architecture", "25.10", "arm64", "25.10+", nil, false),
		Entry("unknown architecture", "25.10", "", "25.10+", nil, false),
		Entry("unknown version", "", "amd64", "25.10+", nil, false),
		Entry("invalid constraint", "25.10", "amd64", "invalid", nil, false),
		Entry("comparison constraint", "24.04", "amd64", ">=22.04", nil, true),
		Entry("exact version", "24.04", "amd64", "22.04", nil, false),
		Entry("parent match", "25.10", "amd64", "25.10+", []string{"ubuntu", "debian"}, true),
		Entry("parent too old", "24.04", "amd64", "25.10+", []string{"ubuntu", "debian"}, false),
	)

	It("falls back to the first matching linux option when a distro constraint fails", func() {
		app := types.CrossPlatformApp{
			Install: []types.InstallOption{
				{Provider: "apt", Platforms: []string{"ubuntu@24.04+/amd64"}},
				{Provider: "snap", Platforms: []string{"linux"}},
				{Provider: "flatpak", Platforms: []string{"linux"}},
			},
		}
		opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal("apt"))

		opt, ok = app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "ubuntu", Version: "22.04", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal("snap"))

		opt, ok = app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "ubuntu", Version: "24.04", Architecture: "arm64"})
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal("snap"))
	})
})
