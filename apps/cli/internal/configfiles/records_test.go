package configfiles_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("The folder of the managed-file records", func() {
	const app = "records-test"
	var home, outside, destination, source string

	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	content := func() string {
		GinkgoHelper()
		data, err := os.ReadFile(destination)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	apply := func(ctx SpecContext, destination string) configfiles.Result {
		return configfiles.Apply(ctx, app, []types.ConfigFile{{Source: source, Destination: destination}}, false, nil)
	}
	recordsIn := func(stateDir string) []string {
		GinkgoHelper()
		found, err := filepath.Glob(filepath.Join(stateDir, "config-files", "*.json"))
		Expect(err).NotTo(HaveOccurred())
		return found
	}
	earlier := func() string { return filepath.Join(home, ".local", "state", "devex") }
	files := func() []configfiles.File {
		GinkgoHelper()
		result, err := configfiles.ReadResult(app)
		Expect(err).NotTo(HaveOccurred())
		return result.Files
	}

	BeforeEach(func() {
		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		outside, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		source, destination = filepath.Join(GinkgoT().TempDir(), "source"), filepath.Join(home, "probe.conf")
		write(source, "managed\n")
		write(destination, "original\n")
	})

	DescribeTable("is in the state folder, so uninstall finds the original there", func(ctx SpecContext, choose func() string) {
		stateDir := choose()
		Expect(devexpaths.ForHome(home).State).To(Equal(stateDir))
		Expect(apply(ctx, destination).Warnings).To(BeEmpty())
		Expect(recordsIn(stateDir)).To(HaveLen(1))
		if stateDir != earlier() {
			Expect(filepath.Join(home, ".local")).NotTo(BeADirectory())
		}

		Expect(configfiles.Cleanup(app, false, nil)).To(Succeed())
		Expect(content()).To(Equal("original\n"))
		Expect(configfiles.Forget(app)).To(Succeed())
		Expect(recordsIn(stateDir)).To(BeEmpty())
	},
		Entry("by default", func() string {
			if runtime.GOOS == "windows" {
				return filepath.Join(home, "AppData", "Local", "DevEx")
			}
			return earlier()
		}),
		Entry("with DEVEX_STATE_DIR outside the home", func() string {
			dir := filepath.Join(outside, "nested", "state")
			GinkgoT().Setenv("DEVEX_STATE_DIR", dir)
			return dir
		}),
		Entry("with DEVEX_STATE_DIR inside the home", func() string {
			dir := filepath.Join(home, "custom-state")
			GinkgoT().Setenv("DEVEX_STATE_DIR", dir)
			return dir
		}),
		Entry("with XDG_STATE_HOME", func() string {
			if runtime.GOOS == "windows" {
				Skip("Windows does not use XDG variables")
			}
			GinkgoT().Setenv("XDG_STATE_HOME", filepath.Join(home, "xdg"))
			return filepath.Join(home, "xdg", "devex")
		}),
		Entry("with a state folder behind a symlink that leaves the home", func() string {
			dir := filepath.Join(home, "linked", "devex")
			Expect(testhelper.Symlink(outside, filepath.Join(home, "linked"))).To(Succeed())
			GinkgoT().Setenv("DEVEX_STATE_DIR", dir)
			return dir
		}),
	)

	Describe("under sudo", func() {
		var chowned []string

		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("Unix sudo elevation does not apply on Windows")
			}
			rootHome := GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), rootHome)
			DeferCleanup(testhelper.FakeSudo(rootHome, home, "alice", os.Geteuid()+100, os.Getegid()+100))
			chowned = nil
			DeferCleanup(homeowner.SetChownForTest(func(_ *os.File, path string, _, _ int) error {
				chowned = append(chowned, path)
				return nil
			}))
			DeferCleanup(func() { Expect(os.ReadDir(rootHome)).To(BeEmpty()) })
		})

		DescribeTable("follows the override and gives the record to the user", func(ctx SpecContext, choose func() string) {
			stateDir := choose()
			GinkgoT().Setenv("DEVEX_STATE_DIR", stateDir)
			Expect(apply(ctx, destination).Warnings).To(BeEmpty())
			Expect(recordsIn(stateDir)).To(HaveLen(1))
			Expect(chowned).To(ContainElements(filepath.Join(stateDir, "config-files"), HavePrefix(recordsIn(stateDir)[0])))
			Expect(configfiles.Cleanup(app, false, nil)).To(Succeed())
			Expect(content()).To(Equal("original\n"))
		},
			Entry("inside the user's home", func() string { return filepath.Join(home, "custom-state") }),
			Entry("outside it", func() string { return filepath.Join(outside, "state") }),
		)

		It("does not follow the user's symlink out of the home", func(ctx SpecContext) {
			Expect(testhelper.Symlink(outside, filepath.Join(home, "linked"))).To(Succeed())
			GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "linked", "devex"))
			Expect(apply(ctx, destination).Warnings).To(ConsistOf(ContainSubstring("managed-file record")))
			Expect(os.ReadDir(outside)).To(BeEmpty())
			Expect(content()).To(Equal("original\n"))
		})
	})

	Describe("with a record in ~/.local/state/devex from an earlier version", func() {
		var custom string

		BeforeEach(func(ctx SpecContext) {
			GinkgoT().Setenv("DEVEX_STATE_DIR", earlier())
			Expect(apply(ctx, destination).Warnings).To(BeEmpty())
			Expect(recordsIn(earlier())).To(HaveLen(1))
			custom = filepath.Join(home, "custom-state")
			GinkgoT().Setenv("DEVEX_STATE_DIR", custom)
		})

		It("still finds it, and forgets it with the application", func() {
			Expect(files()).To(HaveLen(1))
			Expect(configfiles.UserFiles(app)).To(HaveLen(2))
			Expect(configfiles.Cleanup(app, false, nil)).To(Succeed())
			Expect(content()).To(Equal("original\n"))
			Expect(configfiles.Forget(app)).To(Succeed())
			Expect(recordsIn(earlier())).To(BeEmpty())
			Expect(files()).To(BeEmpty())
		})

		It("still finds the original after a reinstall, and what only the earlier record has", func(ctx SpecContext) {
			second := filepath.Join(home, "second.conf")
			Expect(apply(ctx, second).Warnings).To(BeEmpty())
			write(source, "managed 2\n")
			Expect(apply(ctx, destination).Warnings).To(BeEmpty())
			Expect(content()).To(Equal("managed 2\n"))
			Expect(recordsIn(custom)).To(HaveLen(1))
			Expect(recordsIn(earlier())).To(HaveLen(1), "another state folder's installation may need it")
			Expect(files()).To(HaveLen(2))

			Expect(configfiles.Cleanup(app, false, nil)).To(Succeed())
			Expect(content()).To(Equal("original\n"))
			Expect(second).NotTo(BeAnExistingFile())
		})

		It("does not bring back copies that were already reverted", func(ctx SpecContext) {
			second := filepath.Join(home, "second.conf")
			Expect(apply(ctx, second).Warnings).To(BeEmpty())
			write(second, "my edits\n")
			Expect(configfiles.Revert(app, false, nil)).To(Succeed())
			Expect(content()).To(Equal("original\n"))
			Expect(files()).To(ConsistOf(HaveField("Destination", second)))

			Expect(os.Remove(second)).To(Succeed())
			Expect(configfiles.Revert(app, false, nil)).To(Succeed())
			Expect(append(recordsIn(custom), recordsIn(earlier())...)).To(BeEmpty())
		})

		It("is not replaced by a restored record", func() {
			Expect(configfiles.RestoreRecord(app, []configfiles.File{{Destination: filepath.Join(home, "other")}})).To(Succeed())
			Expect(recordsIn(custom)).To(BeEmpty())
			Expect(files()).To(ConsistOf(HaveField("Destination", destination)))
		})
	})

	ignoresCase := func() bool {
		_, err := os.Stat(filepath.Join(home, strings.ToUpper(filepath.Base(destination))))
		return err == nil
	}
	skipIfCaseSensitive := func() {
		if !ignoresCase() {
			Skip("this filesystem is case-sensitive")
		}
	}

	DescribeTable("is refused as a destination", func(ctx SpecContext, choose func() string) {
		inside := choose()
		result := apply(ctx, inside)
		Expect(result.Warnings).To(ConsistOf(ContainSubstring("DevEx managed-file records")))
		Expect(inside).NotTo(BeAnExistingFile())
	},
		Entry("inside the home", func() string {
			dir := filepath.Join(home, "custom-state")
			GinkgoT().Setenv("DEVEX_STATE_DIR", dir)
			return filepath.Join(dir, "config-files", "app.conf")
		}),
		Entry("where earlier versions kept them", func() string {
			GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(outside, "state"))
			return filepath.Join(earlier(), "config-files", "app.conf")
		}),
		Entry("inside a home that is a symlink, when the override has its real path", func() string {
			link := filepath.Join(outside, "home")
			Expect(testhelper.Symlink(home, link)).To(Succeed())
			testhelper.SetProfileEnv(GinkgoT(), link)
			GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "custom-state"))
			return filepath.Join(link, "custom-state", "config-files", "app.conf")
		}),
		Entry("when the override is a symlink into the home", func() string {
			target := filepath.Join(home, "real")
			Expect(os.Mkdir(target, 0o700)).To(Succeed())
			Expect(testhelper.Symlink(target, filepath.Join(outside, "link"))).To(Succeed())
			GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(outside, "link"))
			return filepath.Join(target, "config-files", "app.conf")
		}),
		Entry("spelled with other capitals before there are records", func() string {
			skipIfCaseSensitive()
			GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "custom-state"))
			return filepath.Join(home, "Custom-State", "Config-Files", "app.conf")
		}),
		Entry("spelled with other capitals when there are records", func() string {
			skipIfCaseSensitive()
			dir := filepath.Join(home, "custom-state")
			GinkgoT().Setenv("DEVEX_STATE_DIR", dir)
			Expect(os.MkdirAll(filepath.Join(dir, "config-files"), 0o700)).To(Succeed())
			return filepath.Join(home, "Custom-State", "Config-Files", "app.conf")
		}),
	)

	It("allows a destination that differs in capitals on a case-sensitive filesystem", func(ctx SpecContext) {
		if ignoresCase() {
			Skip("this filesystem ignores case")
		}
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(home, "custom-state"))
		Expect(apply(ctx, filepath.Join(home, "Custom-State", "Config-Files", "app.conf")).Warnings).To(BeEmpty())
	})

	It("still allows a destination next to it", func(ctx SpecContext) {
		dir := filepath.Join(home, "custom-state")
		GinkgoT().Setenv("DEVEX_STATE_DIR", dir)
		Expect(apply(ctx, filepath.Join(home, "custom-state-2", "app.conf")).Warnings).To(BeEmpty())
	})
})
