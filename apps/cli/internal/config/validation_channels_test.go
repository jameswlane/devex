package config_test

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Channel validation", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		settings = config.CrossPlatformSettings{HomeDir: home}
	})

	write := func(path, content string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
	}

	It("rejects duplicate option ids on overlapping platforms", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "dup.yaml")
		write(path, `name: dup-tool
description: Tool with duplicate option ids
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    official: true
    apt:
      packages: [dup-tool]
  - provider: apt
    platforms: [linux]
    apt:
      packages: [dup-tool-ppa]
`)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("File", path),
			HaveField("Field", "install[1].id"),
			HaveField("Message", ContainSubstring(`Duplicate option id "apt"`)),
		)))
	})

	It("accepts two options sharing a provider when distinguished with explicit id keys", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "distinct.yaml")
		write(path, `name: distinct-tool
description: Tool with explicit option ids
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    official: true
    apt:
      packages: [distinct-tool]
  - id: apt-ppa
    provider: apt
    platforms: [linux]
    apt:
      packages: [distinct-tool-ppa]
`)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})

	It("accepts platform variants of one provider that are disjoint by architecture", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "variants.yaml")
		write(path, `name: variant-tool
description: Tool with per-architecture archives
category: Development Tools
install:
  - provider: apt
    platforms: [linux/amd64]
    official: true
    apt:
      packages: [variant-tool]
  - provider: apt
    platforms: [linux/arm64]
    official: true
    apt:
      packages: [variant-tool-arm64]
`)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})

	It("accepts per-distribution variants of one provider sharing an id", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "distro-variants.yaml")
		write(path, `name: distro-variant-tool
description: Tool with per-distribution repositories
category: Development Tools
install:
  - provider: apt
    platforms: [ubuntu]
    official: true
    apt:
      packages: [distro-variant-tool]
  - provider: apt
    platforms: [debian]
    official: true
    apt:
      packages: [distro-variant-tool]
`)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})

	DescribeTable("rejects same-id entries that are not disjoint platform/arch builds of one provider",
		func(altProvider, extraYAML string) {
			path := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "shadow.yaml")
			write(path, `name: shadow-tool
description: Tool whose entries shadow each other
category: Development Tools
install:
  - provider: apt
    platforms: [linux/amd64]
    official: true
    apt:
      packages: [shadow-tool]
  - id: apt
    provider: `+altProvider+`
    `+extraYAML+`
`)
			result, err := config.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring(`Duplicate option id "apt"`))))
		},
		Entry("same architecture", "apt", "platforms: [linux/x86_64]\n    official: true\n    apt:\n      packages: [shadow-tool]"),
		Entry("an amd64 entry followed by two arm64 entries", "apt", "platforms: [linux/arm64]\n    official: true\n    apt:\n      packages: [shadow-tool]\n  - id: apt\n    provider: apt\n    platforms: [linux/arm64]\n    official: true\n    apt:\n      packages: [shadow-tool]"),
		Entry("different providers", "snap", "platforms: [linux/arm64]\n    official: true\n    snap:\n      packages: [shadow-tool]"),
		Entry("a distribution under the whole OS family", "apt", "platforms: [ubuntu/amd64]\n    official: true\n    apt:\n      packages: [shadow-tool]"),
	)

	It("rejects the reserved option id 'official'", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "reserved.yaml")
		write(path, `name: reserved-channel
description: Tool using reserved option id
category: Development Tools
install:
  - id: official
    provider: apt
    platforms: [linux]
    official: true
    apt:
      packages: [reserved-channel]
`)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("File", path),
			HaveField("Field", "install[0].id"),
			HaveField("Message", ContainSubstring("reserved")),
		)))
	})
})
