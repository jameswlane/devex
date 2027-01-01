package config

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.yaml.in/yaml/v4"
)

var _ = Describe("GNOME extension names (#846)", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
	})

	writeExtensions := func(content string) {
		settings := CrossPlatformSettings{HomeDir: home}
		path := filepath.Join(settings.GetUserConfigDir(), "desktop", "gnome", "extensions", "extensions.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}

	It("loads an optional name and passes strict validation", func() {
		writeExtensions("extensions:\n  - id: caffeine@patapon.info\n    name: Caffeine\n  - id: tactile@lundal.io\n")
		loaded, err := LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.DesktopEnvironments.GNOME.Extensions).To(Equal([]types.GnomeExtension{
			{ID: "caffeine@patapon.info", Name: "Caffeine"},
			{ID: "tactile@lundal.io"},
		}))

		result, err := ValidateConfig(context.Background(), loaded, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
		Expect(result.Warnings).To(BeZero())
	})

	It("still reports an unknown key", func() {
		writeExtensions("extensions:\n  - id: caffeine@patapon.info\n    label: Caffeine\n")
		result, err := ValidateConfig(context.Background(), CrossPlatformSettings{HomeDir: home}, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(HaveField("Field", "extensions[0].label")))
	})

	It("exports a name only when there is one", func() {
		data, err := yaml.Marshal([]types.GnomeExtension{{ID: "caffeine@patapon.info", Name: "Caffeine"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring("name: Caffeine"))
		data, err = yaml.Marshal([]types.GnomeExtension{{ID: "tactile@lundal.io"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("name"))
	})
})
