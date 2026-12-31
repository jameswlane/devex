package version_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/version"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

func writeFile(dir, name, content string) {
	GinkgoHelper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
}

func update(vm *version.VersionManager) *version.VersionInfo {
	GinkgoHelper()
	info, err := vm.UpdateVersion("update", nil)
	Expect(err).NotTo(HaveOccurred())
	return info
}

func failStateWrite(file string) {
	GinkgoHelper()
	DeferCleanup(version.ObserveState(func(name string, writing bool) error {
		if writing && name == file {
			return errors.New("disk full")
		}
		return nil
	}))
}

var _ = Describe("Version state", func() {
	var base, state string
	var vm *version.VersionManager
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		state = version.StateDir(base)
		vm = version.NewVersionManager(base)
	})
	It("keeps all twelve concurrent updates with distinct numbers", func() {
		var wg sync.WaitGroup
		var numbers [12]string
		var errs [12]error
		for i := range numbers {
			wg.Go(func() {
				info, err := version.NewVersionManager(base).UpdateVersion("concurrent", nil)
				errs[i] = err
				if err == nil {
					numbers[i] = info.Version
				}
			})
		}
		wg.Wait()
		Expect(errs).To(HaveEach(BeNil()))
		versions, err := vm.ListVersions()
		Expect(err).NotTo(HaveOccurred())
		Expect(versions).To(HaveLen(len(numbers)))
		recorded := make([]string, len(versions))
		for i, info := range versions {
			recorded[i] = info.Version
			Expect(info.Version).To(Equal(fmt.Sprintf("0.0.%d", len(numbers)-i)))
		}
		Expect(recorded).To(ConsistOf(numbers[:]))
	})
	It("holds the history lock during each read and replacement", func() {
		seen := map[bool][]string{}
		DeferCleanup(version.ObserveState(func(name string, writing bool) error {
			release, err := filelock.Try(filepath.Join(state, ".version-history.lock"))
			if release != nil {
				release()
			}
			Expect(errors.Is(err, filelock.ErrHeld)).To(BeTrue(), name)
			seen[writing] = append(seen[writing], name)
			return nil
		}))
		update(vm)
		for _, writing := range []bool{true, false} {
			Expect(seen[writing]).To(ContainElements(version.VersionFile, version.HistoryFile))
		}
	})
	DescribeTable("refuses concurrent changes", func(lock, reason string) {
		DeferCleanup(version.SetLockTimeout(0))
		Expect(os.MkdirAll(state, 0750)).To(Succeed())
		release, err := filelock.Try(filepath.Join(state, lock))
		Expect(err).NotTo(HaveOccurred())
		defer release()
		busy := MatchError(And(ContainSubstring(reason), ContainSubstring("nothing was changed")))
		if lock == ".version-history.lock" {
			_, err = vm.UpdateVersion("one", nil)
			Expect(err).To(busy)
		}
		Expect(vm.MigrateTo("1")).To(busy)
		_, err = vm.RollbackToVersion("1")
		Expect(err).To(busy)
	}, Entry("history", ".version-history.lock", "updating the version history"), Entry("configuration", ".configuration.lock", "changing the configuration"))
	DescribeTable("restores history and discards failed backups", func(name string) {
		update(vm)
		original, err := fs.ReadFile(os.DirFS(state), version.HistoryFile)
		Expect(err).NotTo(HaveOccurred())
		failStateWrite(name)
		_, err = vm.UpdateVersion("two", nil)
		Expect(err).To(MatchError(ContainSubstring("disk full")))
		Expect(fs.ReadFile(os.DirFS(state), version.HistoryFile)).To(Equal(original))
		Expect(vm.GetCurrentVersion()).To(HaveField("Version", "0.0.1"))
		Expect(backup.NewBackupManager(base).ListBackups("", 0)).To(HaveLen(1))
	}, Entry("version write", version.VersionFile), Entry("history write", version.HistoryFile))
	DescribeTable("keeps the backup of a version that stays in the history", func(change func() error) {
		update(vm)
		writeMigration(base, "a.json", `{"from_version":"0.0.1","to_version":"0.0.2"}`)
		saved := false
		DeferCleanup(version.ObserveState(func(name string, writing bool) error {
			if writing && (saved || name == version.VersionFile) {
				return errors.New("disk full")
			}
			saved = saved || writing
			return nil
		}))
		Expect(change()).To(MatchError(And(ContainSubstring("restoring history also failed"), Not(ContainSubstring("nothing was changed")))))
		history, err := vm.GetHistory()
		Expect(err).NotTo(HaveOccurred())
		Expect(history.Current.Version).To(Equal("0.0.2"))
		_, err = backup.NewBackupManager(base).GetBackup(history.Current.BackupID)
		Expect(err).NotTo(HaveOccurred())
	}, Entry("update", func() error { _, err := vm.UpdateVersion("two", nil); return err }),
		Entry("migrate", func() error { return vm.MigrateTo("0.0.2") }))
	It("keeps history order and skips a number already in use after a downgrade", func() {
		update(vm)
		writeFile(state, version.HistoryFile, `{"current":{"version":"0.0.1"},"previous":[{"version":"v0.0.2","timestamp":"2026-01-01T00:00:00Z"}]}`)
		Expect(vm.ListVersions()).To(HaveExactElements(HaveField("Version", "0.0.1"), HaveField("Version", "v0.0.2")))
		Expect(update(vm).Version).To(Equal("0.0.3"))
	})
	It("hashes YAML names and contents across all parts under a backups home", func() {
		home := filepath.Join(base, "backups", "migrations")
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs := devexpaths.ForHome(home)
		vm = version.NewVersionManager(dirs.Config)
		snapshots := map[string]bool{}
		check := func() {
			GinkgoHelper()
			hash := update(vm).Hash
			Expect(snapshots).NotTo(HaveKey(hash))
			snapshots[hash] = true
		}
		check()
		writeFile(dirs.Config, "config.yaml", "x: 1")
		check()
		writeFile(dirs.Defaults(), "a.yaml", "x: 1")
		check()
		Expect(os.Rename(filepath.Join(dirs.Defaults(), "a.yaml"), filepath.Join(dirs.Defaults(), "b.yaml"))).To(Succeed())
		check()
		writeFile(dirs.Config, "config/c.yaml", "x: 2")
		check()
		writeFile(dirs.Config, "config/migrations/ignored.yaml", "ignore: true")
		Expect(snapshots).To(HaveKey(update(vm).Hash))
	})
})
