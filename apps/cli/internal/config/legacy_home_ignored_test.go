package config_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Legacy ~/.devex tree ignored (#1180)", func() {
	snapshotTree := func(root string) map[string][]byte {
		files := map[string][]byte{}
		Expect(filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			files[filepath.ToSlash(rel)] = data
			return nil
		})).To(Succeed())
		return files
	}

	DescribeTable("ignores customized application files under ~/.devex and leaves the tree byte-for-byte unchanged",
		func(createNewConfigDir bool) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
			GinkgoT().Setenv("DEVEX_ENV", "test")

			dirs := devexpaths.ForHome(home)
			writeConfigFile(filepath.Join(dirs.Defaults(), "applications/development/git.yaml"), `
name: git
description: Default Git
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [git]
`)
			if createNewConfigDir {
				Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
			}

			legacyRoot := filepath.Join(home, ".devex")
			writeConfigFile(filepath.Join(legacyRoot, "config/applications/development/git.yaml"), `
name: git
description: Legacy Custom Git
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [git-legacy]
`)
			before := snapshotTree(legacyRoot)

			settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), home)
			Expect(err).NotTo(HaveOccurred())
			Expect(settings.GetAllApps()).To(ConsistOf(SatisfyAll(
				HaveField("Name", "git"),
				HaveField("Description", "Default Git"),
				WithTransform(func(a types.CrossPlatformApp) string { return a.Install[0].InstallCommand() }, Equal("git")),
			)))
			Expect(snapshotTree(legacyRoot)).To(Equal(before))
		},
		Entry("when the new config directory exists", true),
		Entry("when the new config directory does not exist", false),
	)
})
