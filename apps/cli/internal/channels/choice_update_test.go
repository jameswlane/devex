package channels_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Saving conflict choices (#179)", func() {
	const original = "# preserve\nstack: {default: [official]}\nchannels: {example: native}\n"
	var home, path string
	var backups []string
	var update channels.ChoiceUpdate
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		path = filepath.Join(home, "project.yaml")
		backups = nil
		update = channels.ChoiceUpdate{
			Conflicts: []channels.ConflictChoice{{Keep: "mine", LeaveOut: "other"}},
			Backup:    func(location string) { backups = append(backups, location) },
		}
	})
	read := func(file string) string {
		GinkgoHelper()
		b, err := fs.ReadFile(os.DirFS(filepath.Dir(file)), filepath.Base(file))
		Expect(err).NotTo(HaveOccurred())
		return string(b)
	}
	save := func() error { return channels.SaveChoices(home, path, nil, nil, update) }
	It("reparses the candidate and refuses a bad plan before backup or replacement", func() {
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		update.Validate = func(candidate channels.Candidate) error {
			Expect(candidate.Conflicts).To(Equal(update.Conflicts))
			Expect(candidate.Preferences.AppChannels).To(HaveKeyWithValue("example", "native"))
			Expect(candidate.Preferences.Stack.Default).To(Equal([]string{"official"}))
			return errors.New("still conflicts")
		}
		Expect(save()).To(MatchError(ContainSubstring("still conflicts")))
		Expect(read(path)).To(Equal(original))
		Expect(backups).To(BeEmpty())
	})
	It("keeps distinct private copies beside an external config", func() {
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		first := read(path)
		update.Conflicts = []channels.ConflictChoice{{Keep: "first", File: "~/.shared"}}
		Expect(save()).To(Succeed())
		Expect(backups).To(HaveLen(2))
		Expect(read(backups[0])).To(Equal(original))
		Expect(read(backups[1])).To(Equal(first))
		if runtime.GOOS != "windows" {
			info, err := os.Stat(backups[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(fs.FileMode(0o600)))
		}
	})
	It("can replace a file choice whose former owner is absent", func() {
		const file = "~/.sharedrc"
		update.Conflicts = []channels.ConflictChoice{{Keep: "absent", File: file}}
		Expect(save()).To(Succeed())
		update.Conflicts[0].Keep = "active"
		Expect(save()).To(Succeed())
		Expect(read(path)).To(SatisfyAll(ContainSubstring("active"), Not(ContainSubstring("absent"))))
	})
	It("restores the exact user file with undo", func() {
		path = channels.UserConfigPath(home)
		dir := filepath.Dir(path)
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		manager := undo.NewUndoManager(dir)
		last, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		Expect(last.Changes).To(HaveLen(1))
		_, err = manager.UndoOperation(last.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(read(path)).To(Equal(original))
	})
	It("keeps the user's link to a missing file when undo removes the choice", func() {
		path = channels.UserConfigPath(home)
		dir, target := filepath.Dir(path), filepath.Join(home, "dotfiles.yaml")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(testhelper.Symlink(target, path)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(read(target)).To(ContainSubstring("leave_out: other"))
		manager := undo.NewUndoManager(dir)
		last, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		_, err = manager.UndoOperation(last.ID, true)
		Expect(err).NotTo(HaveOccurred())
		info, err := os.Lstat(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
		Expect(read(target)).To(BeEmpty())
	})
	It("tracks the user config for undo when --config names it relative to the folder", func() {
		dir := filepath.Dir(channels.UserConfigPath(home))
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		GinkgoT().Chdir(dir)
		path = filepath.Base(channels.UserConfigPath(home))
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		Expect(save()).To(Succeed())
		Expect(backups).To(HaveExactElements(ContainSubstring("devex undo")))
	})
	It("leaves an external config as it was when adding the definition fails", func() {
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		update.AddDefinitions = func() error { return errors.New("incomplete definition") }
		Expect(save()).To(MatchError(ContainSubstring("incomplete definition")))
		Expect(read(path)).To(Equal(original))
	})
	It("refuses a list that was written since the plan was shown, even into a new file", func() {
		path = channels.UserConfigPath(home)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("applications: [git]\n"), 0o600)).To(Succeed())
		update.Validate = func(channels.Candidate) error { return nil }
		Expect(save()).To(MatchError(ContainSubstring("applications changed")))
	})
	It("rolls back a partially written definition under the same lock", func() {
		path = channels.UserConfigPath(home)
		dir := filepath.Dir(path)
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		file := filepath.Join(devexpaths.ForHome(home).Defaults(), "applications", "mine.yaml")
		update.AddDefinitions = func() error {
			Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
			Expect(os.WriteFile(file, []byte("name: mine\n"), 0o600)).To(Succeed())
			return errors.New("incomplete definition")
		}
		Expect(save()).To(MatchError(ContainSubstring("incomplete definition")))
		Expect(file).NotTo(BeAnExistingFile())
		Expect(read(path)).To(Equal(original))
	})
	It("does not replace a config when the undo backup cannot be made", func() {
		path = channels.UserConfigPath(home)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(original), 0o600)).To(Succeed())
		dirs := devexpaths.ForHome(home)
		Expect(os.MkdirAll(dirs.Data, 0o750)).To(Succeed())
		Expect(os.WriteFile(dirs.Backups(), nil, 0o600)).To(Succeed())
		Expect(save()).To(HaveOccurred())
		Expect(read(path)).To(Equal(original))
	})
})
