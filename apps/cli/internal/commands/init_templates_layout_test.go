package commands

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Template initialization layout", func() {
	DescribeTable("writes loadable canonical application files",
		func(additive bool) {
			home := GinkgoT().TempDir()
			configDir := filepath.Join(home, ".local/share/devex/config")
			template := templates.Template{
				Metadata: templates.TemplateMetadata{Name: "layout", Additive: additive},
				Applications: []types.AppConfig{{
					BaseConfig:    types.BaseConfig{Name: "template-tool", Description: "Template tool", Category: "development"},
					InstallMethod: "apt", InstallCommand: "template-tool",
				}},
			}
			Expect(generateConfigFromTemplate(template, configDir, platform.DetectionResult{}, false)).To(Succeed())
			Expect(filepath.Join(configDir, "applications.yaml")).NotTo(BeAnExistingFile())
			Expect(filepath.Join(configDir, "applications/development/template-tool.yaml")).To(BeAnExistingFile())
			apps, err := (config.FileApplicationLoader{}).LoadApplications([]string{configDir})
			Expect(err).NotTo(HaveOccurred())
			Expect(apps).To(ContainElement(HaveField("Name", "template-tool")))
			if additive {
				var gitApp *types.CrossPlatformApp
				for i := range apps {
					if apps[i].Name == "git" {
						gitApp = &apps[i]
						break
					}
				}
				Expect(gitApp).NotTo(BeNil())
				opt, ok := gitApp.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
				Expect(ok).To(BeTrue())
				Expect(opt.InstallCommand()).To(Equal("git"))
			} else {
				Expect(apps).To(HaveLen(1))
			}
			result, err := config.ValidateConfigDirs(context.Background(), config.CrossPlatformSettings{HomeDir: home}, []string{configDir}, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).To(BeEmpty())
		},
		Entry("additive templates retain the shipped Git definition", true),
		Entry("replacement templates write only their own applications", false),
	)

	It("names an application it leaves out for an unknown platform", func() {
		var template templates.Template
		Expect(yaml.Unmarshal([]byte("metadata: {name: demo}\napplications:\n  - name: demo-tool\n    category: development\n    install: [{provider: apt, platforms: [ubunut], apt: {packages: [demo]}}]\n"), &template)).To(Succeed())
		plain := func(values ...any) string { return fmt.Sprint(values...) }
		home := GinkgoT().TempDir()
		read, write, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		defer func(previous *os.File) { os.Stdout = previous }(os.Stdout)
		os.Stdout = write
		err = applyTemplate(GinkgoT().Context(), template, config.CrossPlatformSettings{HomeDir: home}, platform.DetectionResult{}, false, false, plain, plain, plain)
		Expect(write.Close()).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		out, err := io.ReadAll(read)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(out)).To(And(ContainSubstring("skipped demo-tool"), ContainSubstring("ubunut")))
	})
})
