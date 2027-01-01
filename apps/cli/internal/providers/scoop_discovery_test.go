package providers_test

import (
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
)

var _ = Describe("Scoop provider discovery (#113)", func() {
	It("discovers package-manager-scoop from metadata.yaml with lower priority than winget", func() {
		packagesDir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "packages"))
		Expect(err).NotTo(HaveOccurred())

		manifests, err := providers.ReadMetadataDir(packagesDir)
		Expect(err).NotTo(HaveOccurred())

		built := providers.Build(manifests, nil)
		scoop, ok := built["scoop"]
		Expect(ok).To(BeTrue(), "expected scoop provider to be discovered")
		winget, ok := built["winget"]
		Expect(ok).To(BeTrue(), "expected winget provider to be discovered")

		Expect(scoop.Plugin).To(Equal("package-manager-scoop"))
		Expect(scoop.Platforms).To(Equal([]string{providers.Windows}))
		Expect(scoop.Roles).To(Equal([]string{"system-packages"}))
		Expect(scoop.CatalogKnown).To(BeTrue())
		Expect(scoop.Catalog.Maintenance).To(Equal([]string{"update", "upgrade"}))
		Expect(scoop.Catalog.ScopeOption).To(BeEmpty())
		Expect(scoop.Catalog.SetupPlatforms).To(BeEmpty())
		Expect(scoop.Priority).To(BeNumerically(">", winget.Priority), "Scoop must not outrank winget")
	})
})
