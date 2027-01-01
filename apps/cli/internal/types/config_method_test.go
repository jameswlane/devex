package types_test

import (
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("provider: config (#847)", func() {
	parse := func(text string) (types.CrossPlatformApp, error) {
		var app types.CrossPlatformApp
		err := yaml.Unmarshal([]byte("name: demo\ndescription: d\ncategory: Utilities\n"+text), &app)
		if err == nil {
			err = app.ValidateDefinition()
		}
		return app, err
	}

	DescribeTable("needs no package or command, only something to apply", func(text string) {
		app, err := parse(text)
		Expect(err).NotTo(HaveOccurred())
		legacy := app.ToLegacyAppConfig()
		Expect(legacy.InstallMethod).To(Equal(types.InstallMethodConfig))
		Expect(legacy.Validate()).To(Succeed())
		Expect(types.InstallPluginName(legacy.InstallMethod, legacy.InstallCommand)).To(BeEmpty())
	},
		Entry("config_files", "install: [{provider: config, config_files: [{source: a, destination: ~/b}]}]"),
		Entry("config_files of the application", "install: [{provider: config}]\nconfig_files: [{source: a, destination: ~/b}]"),
		Entry("hooks", "install: [{provider: config, hooks: {post_install: [{path: [~/bin]}]}}]"),
		Entry("hooks of the application", "install: [{provider: config}]\nhooks: {post_install: [{alias: {g: git}}]}"),
		Entry("an empty section", "install: [{provider: config, config: {}, hooks: {post_install: [{path: [~/bin]}]}}]"),
	)

	DescribeTable("refuses what it can't use", func(text, message string) {
		_, err := parse(text)
		Expect(err).To(MatchError(ContainSubstring(message)))
	},
		Entry("nothing to apply", "install: [{provider: config}]", "needs config_files or hooks"),
		Entry("only themes, which a plain install ignores", "install: [{provider: config}]\nthemes: [{name: Tokyo Night}]", "needs config_files or hooks"),
		Entry("a section", "install:\n  - provider: config\n    config: {packages: [git]}\n    config_files: [{source: a, destination: ~/b}]", "takes no section (line 6)"),
	)

	DescribeTable("refuses a flat definition with a package or command", func(app types.AppConfig) {
		app.Name, app.InstallMethod = "demo", types.InstallMethodConfig
		app.PostInstall = []types.InstallCommand{{Path: []string{"~/bin"}}}
		Expect(app.Validate()).To(MatchError(ContainSubstring("takes no command, packages or options")))
	},
		Entry("command", types.AppConfig{InstallCommand: "git"}),
		Entry("uninstall command", types.AppConfig{UninstallCommand: "git"}),
		Entry("packages", types.AppConfig{Packages: []string{"git"}}),
	)

	It("has no binary that shows it was applied", func() {
		opt := types.InstallOption{Provider: types.InstallMethodConfig, Verify: types.Verify{Binary: "ssh"}}
		Expect(opt.InstalledBinary()).To(BeEmpty())
		opt.Provider = "apt"
		Expect(opt.InstalledBinary()).To(Equal("ssh"))
	})
})
