package configfiles_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func homeTreeSnapshot(root string) []string {
	var entries []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		entries = append(entries, path)
		return nil
	})
	sort.Strings(entries)
	return entries
}

func appWithConfigFiles(name string, files ...types.ConfigFile) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name: name,
		Install: []types.InstallOption{{
			Provider:    types.InstallMethodConfig,
			ConfigFiles: files,
		}},
	}
}

func dirIgnoresCase(dir string) bool {
	probe := filepath.Join(dir, "CaseProbeDir")
	if err := os.MkdirAll(probe, 0o750); err != nil {
		return false
	}
	defer func() { _ = os.Remove(probe) }()
	a, errA := os.Lstat(probe)
	b, errB := os.Lstat(filepath.Join(dir, "caseprobedir"))
	return errA == nil && errB == nil && os.SameFile(a, b)
}

const (
	testAppA       = "app-a"
	testAppB       = "app-b"
	testSharedConf = "~/.shared.conf"
	testCondConf   = "~/.conditional.conf"
	testLinuxOS    = "linux"
)

var _ = Describe("Shared config_files destinations", func() {
	var home string

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
	})

	It("treats ~/, $HOME, and absolute paths as the same file without writing anything", func() {
		const targetFile = ".toolrc"
		absDest := filepath.Join(home, targetFile)
		apps := []types.CrossPlatformApp{
			appWithConfigFiles("zeta", types.ConfigFile{Source: "a", Destination: "~/" + targetFile}),
			appWithConfigFiles("alpha", types.ConfigFile{Source: "b", Destination: "$HOME/" + targetFile}),
			appWithConfigFiles("mid", types.ConfigFile{Source: "c", Destination: absDest}),
		}
		if runtime.GOOS == "windows" {
			apps = append(apps, appWithConfigFiles("win", types.ConfigFile{Source: "d", Destination: `%USERPROFILE%\` + targetFile}))
		}

		before := homeTreeSnapshot(home)
		shared := configfiles.SharedDestinations(apps)
		Expect(homeTreeSnapshot(home)).To(Equal(before))

		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Destination).To(Equal(absDest))
		wantApps := []string{"alpha", "mid", "zeta"}
		wantSubject := "alpha, mid and zeta can all write " + absDest
		if runtime.GOOS == "windows" {
			wantApps = []string{"alpha", "mid", "win", "zeta"}
			wantSubject = "alpha, mid, win and zeta can all write " + absDest
		}
		Expect(shared[0].Apps).To(Equal(wantApps))
		warning := shared[0].Warning()
		Expect(warning).NotTo(ContainSubstring("\n"))
		Expect(warning).To(ContainSubstring(wantSubject))
		Expect(warning).NotTo(ContainSubstring("both"))
	})

	It("formats two conflicting applications cleanly on one line", func() {
		dest := filepath.Join(home, ".shared.conf")
		apps := []types.CrossPlatformApp{
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: dest}),
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: testSharedConf}),
		}

		shared := configfiles.SharedDestinations(apps)
		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Apps).To(Equal([]string{testAppA, testAppB}))
		warning := shared[0].Warning()
		Expect(warning).NotTo(ContainSubstring("\n"))
		Expect(warning).To(HavePrefix("app-a and app-b can both write " + dest + "."))
		Expect(warning).To(ContainSubstring("reverse install order"))
	})

	It("treats two symlinked parent directories pointing to the same folder as the same file", func() {
		realDir := filepath.Join(home, "real-cfg")
		Expect(os.MkdirAll(realDir, 0o750)).To(Succeed())
		Expect(testhelper.Symlink(realDir, filepath.Join(home, "link-one"))).To(Succeed())
		Expect(testhelper.Symlink(realDir, filepath.Join(home, "link-two"))).To(Succeed())

		apps := []types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: "~/link-one/sub/settings.conf"}),
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: "~/link-two/sub/settings.conf"}),
		}

		shared := configfiles.SharedDestinations(apps)
		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Destination).To(Equal(filepath.Join(realDir, "sub", "settings.conf")))
		Expect(shared[0].Apps).To(Equal([]string{testAppA, testAppB}))
	})

	It("respects filesystem case sensitivity for existing and missing path components", func() {
		existingDir := filepath.Join(home, "MixedFolder")
		Expect(os.MkdirAll(existingDir, 0o750)).To(Succeed())

		apps := []types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: "~/MixedFolder/SubDir/App.conf"}),
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: "~/mixedfolder/subdir/app.conf"}),
		}

		shared := configfiles.SharedDestinations(apps)
		if dirIgnoresCase(home) {
			Expect(shared).To(HaveLen(1))
			Expect(shared[0].Apps).To(Equal([]string{testAppA, testAppB}))

			reversed := configfiles.SharedDestinations([]types.CrossPlatformApp{apps[1], apps[0]})
			Expect(reversed).To(Equal(shared))
		} else {
			Expect(shared).To(BeEmpty())
		}
	})

	It("does not report two entries belonging to the same application", func() {
		apps := []types.CrossPlatformApp{
			appWithConfigFiles("solo",
				types.ConfigFile{Source: "a", Destination: "~/.solo.conf"},
				types.ConfigFile{Source: "b", Destination: filepath.Join(home, ".solo.conf")},
			),
		}

		Expect(configfiles.SharedDestinations(apps)).To(BeEmpty())
	})

	It("counts entries with requires_any even when marker files do not exist", func() {
		dest := filepath.Join(home, ".conditional.conf")
		apps := []types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{
				Source:      "a",
				Destination: testCondConf,
				RequiresAny: []string{"~/.missing-marker-a"},
			}),
			appWithConfigFiles(testAppB, types.ConfigFile{
				Source:      "b",
				Destination: testCondConf,
				RequiresAny: []string{"~/.missing-marker-b"},
			}),
		}

		shared := configfiles.SharedDestinations(apps)
		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Destination).To(Equal(dest))
		Expect(shared[0].Warning()).To(ContainSubstring("can both write"))
	})

	It("checks only the install option selected for the current platform", func() {
		DeferCleanup(types.PinCatalogOSForTesting(testLinuxOS))
		apps := []types.CrossPlatformApp{
			{
				Name: testAppA,
				Install: []types.InstallOption{
					{
						Provider:    types.InstallMethodConfig,
						Platforms:   []string{"windows"},
						ConfigFiles: []types.ConfigFile{{Source: "w", Destination: testSharedConf}},
					},
					{
						Provider:    types.InstallMethodConfig,
						Platforms:   []string{testLinuxOS},
						ConfigFiles: []types.ConfigFile{{Source: "l", Destination: "~/.linux-only.conf"}},
					},
				},
			},
			{
				Name: testAppB,
				Install: []types.InstallOption{{
					Provider:    types.InstallMethodConfig,
					Platforms:   []string{testLinuxOS},
					ConfigFiles: []types.ConfigFile{{Source: "b", Destination: testSharedConf}},
				}},
			},
		}

		Expect(configfiles.SharedDestinations(apps)).To(BeEmpty())
	})

	It("skips destinations that cannot be expanded", func() {
		apps := []types.CrossPlatformApp{
			appWithConfigFiles(testAppA,
				types.ConfigFile{Source: "a", Destination: "$DEVEX_UNSET_SHARED_DEST_VAR/app.conf"},
				types.ConfigFile{Source: "a2", Destination: "~otheruser/app.conf"},
			),
			appWithConfigFiles(testAppB,
				types.ConfigFile{Source: "b", Destination: "$DEVEX_UNSET_SHARED_DEST_VAR/app.conf"},
				types.ConfigFile{Source: "b2", Destination: "~otheruser/app.conf"},
			),
		}

		Expect(configfiles.SharedDestinations(apps)).To(BeEmpty())
	})

	It("keeps two hard links to one file apart, because DevEx replaces only the name", func() {
		first := filepath.Join(home, ".first.conf")
		Expect(os.WriteFile(first, []byte("same"), 0o600)).To(Succeed())
		Expect(os.Link(first, filepath.Join(home, ".second.conf"))).To(Succeed())

		Expect(configfiles.SharedDestinations([]types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: "~/.first.conf"}),
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: "~/.second.conf"}),
		})).To(BeEmpty())
	})

	It("keeps a linked file and its target apart, because a copy refuses the link", func() {
		target := filepath.Join(home, ".target.conf")
		Expect(os.WriteFile(target, []byte("original"), 0o600)).To(Succeed())
		Expect(testhelper.Symlink(target, filepath.Join(home, ".alias.conf"))).To(Succeed())

		Expect(configfiles.SharedDestinations([]types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: "~/.alias.conf"}),
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: "~/.target.conf"}),
		})).To(BeEmpty())
	})

	It("skips destinations outside HOME, which a copy refuses", func() {
		outside := GinkgoT().TempDir()
		direct := filepath.Join(outside, "app.conf")
		Expect(configfiles.SharedDestinations([]types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: direct}),
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: direct}),
		})).To(BeEmpty())

		Expect(testhelper.Symlink(outside, filepath.Join(home, "link"))).To(Succeed())
		Expect(configfiles.SharedDestinations([]types.CrossPlatformApp{
			appWithConfigFiles(testAppA, types.ConfigFile{Source: "a", Destination: "~/link/app.conf"}),
			appWithConfigFiles(testAppB, types.ConfigFile{Source: "b", Destination: "~/link/app.conf"}),
		})).To(BeEmpty())
	})

	It("compares planned and installed sets according to plan ownership rules", func() {
		const dest = "~/.overlap.conf"
		const oldDest = "~/.retired.conf"

		By("ignoring installed-only conflicts when neither app is planned")
		Expect(configfiles.SharedBetween(
			[]configfiles.AppDestinations{{Name: "unrelated", Destinations: []string{"~/.other.conf"}}},
			[]configfiles.AppDestinations{
				{Name: "inst-a", Destinations: []string{dest}},
				{Name: "inst-b", Destinations: []string{dest}},
			},
		)).To(BeEmpty())

		By("reporting planned vs installed conflicts")
		shared := configfiles.SharedBetween(
			[]configfiles.AppDestinations{{Name: "planned-a", Destinations: []string{dest}}},
			[]configfiles.AppDestinations{{Name: "inst-b", Destinations: []string{dest}}},
		)
		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Apps).To(Equal([]string{"inst-b", "planned-a"}))

		By("counting a copy that a planned app still has, next to its new destination")
		shared = configfiles.SharedBetween(
			[]configfiles.AppDestinations{
				{Name: testAppA, Destinations: []string{dest}},
				{Name: testAppB, Destinations: []string{oldDest}},
			},
			[]configfiles.AppDestinations{{Name: testAppA, Destinations: []string{oldDest}}},
		)
		Expect(shared).To(HaveLen(1))
		Expect(shared[0].Destination).To(Equal(filepath.Join(home, ".retired.conf")))
		Expect(shared[0].Apps).To(Equal([]string{testAppA, testAppB}))

		By("ignoring that copy when no planned app writes it")
		Expect(configfiles.SharedBetween(
			[]configfiles.AppDestinations{{Name: testAppA, Destinations: []string{dest}}},
			[]configfiles.AppDestinations{
				{Name: testAppA, Destinations: []string{oldDest}},
				{Name: "inst-b", Destinations: []string{oldDest}},
			},
		)).To(BeEmpty())
	})
})
