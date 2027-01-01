package config_test

import (
	"context"
	"fmt"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("The folder an apt key_file is relative to", func() {
	var homeDir, defaultDir, teamDir, userDir string

	BeforeEach(func() {
		homeDir = GinkgoT().TempDir()
		paths := devexpaths.ForHome(homeDir)
		defaultDir, teamDir, userDir = paths.Defaults(), filepath.Join(paths.Config, "team"), filepath.Join(paths.Config, "config")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "work")
	})

	aptApp := func(name, key string) string {
		return fmt.Sprintf(`
name: %s
description: An app
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [%s]
      sources:
        - name: vendor
          uri: https://vendor.example/apt
          suites: [stable]
          components: [main]
          key_fingerprint: 31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE
          %s
`, name, name, key)
	}
	source := func(settings config.CrossPlatformSettings, name string) map[string]any {
		for _, app := range settings.GetAllApps() {
			if app.Name == name {
				return app.Install[0].Config["sources"].([]any)[0].(map[string]any)
			}
		}
		Fail("no application " + name)
		return nil
	}
	load := func() config.CrossPlatformSettings {
		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		ExpectWithOffset(1, err).NotTo(HaveOccurred())
		return settings
	}

	It("is the configuration that defines the application", func() {
		for dir, name := range map[string]string{
			defaultDir: "shipped", teamDir: "team", userDir: "user",
			filepath.Join(defaultDir, "environments", "work"): "shipped-profile",
			filepath.Join(userDir, "environments", "work"):    "user-profile",
		} {
			writeConfigFile(filepath.Join(dir, "applications/development", name+".yaml"), aptApp(name, "key_file: files/keys/vendor.asc"))
		}
		writeConfigFile(filepath.Join(defaultDir, "applications/development/replaced.yaml"), aptApp("replaced", "key_file: files/keys/vendor.asc"))
		writeConfigFile(filepath.Join(userDir, "applications/development/replaced.yaml"), aptApp("replaced", "key_file: files/keys/vendor.asc"))

		settings := load()
		for name, root := range map[string]string{
			"shipped": defaultDir, "team": teamDir, "user": userDir, "replaced": userDir,
			"shipped-profile": defaultDir, "user-profile": userDir,
		} {
			Expect(source(settings, name)).To(HaveKeyWithValue(types.AptKeyFileRootField, root), name)
			Expect(source(settings, name)).To(HaveKeyWithValue("key_file", "files/keys/vendor.asc"))
		}
	})

	It("is absolute for a relative team folder", func() {
		GinkgoT().Chdir(homeDir)
		relative, err := filepath.Rel(homeDir, teamDir)
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", relative)
		writeConfigFile(filepath.Join(teamDir, "applications/development/team.yaml"), aptApp("team", "key_file: vendor.asc"))
		Expect(source(load(), "team")).To(HaveKeyWithValue(types.AptKeyFileRootField, teamDir))
	})

	It("is the team folder itself when that is in a folder named environments", func() {
		teamDir = filepath.Join(homeDir, "environments", "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		writeConfigFile(filepath.Join(teamDir, "applications/development/team.yaml"), aptApp("team", "key_file: vendor.asc"))
		Expect(source(load(), "team")).To(HaveKeyWithValue(types.AptKeyFileRootField, teamDir))
	})

	It("is set for the plugin settings of each configuration", func() {
		block := "plugins:\n  package-manager-apt:\n    sources:\n      - name: vendor\n        key_file: vendor.asc\n        key_file_root: /\n"
		writeConfigFile(filepath.Join(teamDir, "plugins.yaml"), block)
		root := func() any {
			return load().Plugins["package-manager-apt"]["sources"].([]any)[0].(map[string]any)[types.AptKeyFileRootField]
		}
		Expect(root()).To(Equal(teamDir))
		writeConfigFile(filepath.Join(userDir, "plugins.yaml"), block)
		Expect(root()).To(Equal(userDir))
	})

	DescribeTable("can't be chosen by the configuration", func(key string, root any) {
		writeConfigFile(filepath.Join(userDir, "applications/development/user.yaml"), aptApp("user", key))
		src := source(load(), "user")
		for field, value := range src {
			Expect(value).NotTo(Equal("/etc"), field)
		}
		if root == nil {
			Expect(src).NotTo(HaveKey(types.AptKeyFileRootField))
		} else {
			Expect(src).To(HaveKeyWithValue(types.AptKeyFileRootField, userDir))
		}
	},
		Entry("with a key_file", "key_file: x.asc\n          key_file_root: /etc", "user"),
		Entry("in another case", "key_file: x.asc\n          KEY_File_Root: /etc", "user"),
		Entry("without a key_file", "key_url: https://vendor.example/key\n          key_file_root: /etc", nil))

	It("is never written to a configuration", func() {
		writeConfigFile(filepath.Join(userDir, "applications/development/user.yaml"), aptApp("user", "key_file: vendor.asc"))
		settings := load()
		for _, app := range settings.GetAllApps() {
			data, err := yaml.Marshal(app)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(ContainSubstring("key_file: vendor.asc"))
			Expect(string(data)).NotTo(ContainSubstring(types.AptKeyFileRootField))
		}
		Expect(source(settings, "user")).To(HaveKey(types.AptKeyFileRootField))
	})
})
