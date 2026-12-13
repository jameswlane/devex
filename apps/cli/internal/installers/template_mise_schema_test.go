package installers

import (
	"context"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Bundled template mise sections", func() {
	It("match the item schema the real Mise plugin publishes", func() {
		files, err := filepath.Glob("../../assets/templates/*/applications.yaml")
		Expect(err).NotTo(HaveOccurred())
		Expect(files).NotTo(BeEmpty())

		path := buildPluginBinary(context.Background(), "../../../../packages/package-manager-mise", "mise-plugin")
		exec := newRealPluginSchemaExecutor(GinkgoT().TempDir(), "package-manager-mise", path)

		checked := 0
		for _, file := range files {
			data, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			var doc struct {
				Applications []struct {
					Name    string           `yaml:"name"`
					Install []map[string]any `yaml:"install"`
				} `yaml:"applications"`
			}
			Expect(yaml.Unmarshal(data, &doc)).To(Succeed(), file)
			for _, app := range doc.Applications {
				for _, option := range app.Install {
					if option["provider"] != "mise" {
						continue
					}
					section, ok := option["mise"].(map[string]any)
					Expect(ok).To(BeTrue(), "%s: %s has no mise section", file, app.Name)
					raw, err := BuildProviderItem(app.Name, section)
					Expect(err).NotTo(HaveOccurred())

					req := sdk.Request{Command: sdk.CommandInstall}
					req.Items = append(req.Items, raw)
					_, _, failed, err := ValidateProviderRequest(context.Background(), exec, "package-manager-mise", req)
					Expect(err).NotTo(HaveOccurred())
					Expect(failed).To(BeEmpty(), "%s: %s", file, app.Name)
					checked++
				}
			}
		}
		Expect(checked).To(BeNumerically(">", 0), "no template mise sections were checked")
	})
})
