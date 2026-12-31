package commands_test

import (
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("config backup create", func() {
	var (
		home string
		dirs devexpaths.Dirs
	)
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs = devexpaths.ForHome(home)
	})
	run := func(args ...string) (string, error) {
		cmd := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs(append([]string{"backup", "create"}, args...))
		return captureCmdStdout(cmd.Execute)
	}
	backups := func() []*backup.BackupMetadata {
		list, err := backup.NewBackupManager(dirs.Config).ListBackups("", 0)
		Expect(err).NotTo(HaveOccurred())
		return list
	}

	DescribeTable("says there is nothing to back up", func(emptyDir bool, args ...string) {
		if emptyDir {
			Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
		}
		output, err := run(args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(Equal("Nothing to back up: there are no configuration files in " + filepath.Join(dirs.Config, "config") + "\n"))
		Expect(dirs.Backups()).NotTo(BeADirectory())
	},
		Entry("on a new home", false),
		Entry("on a new home with --no-tui", false, "--no-tui"),
		Entry("when the configuration directory is empty", true),
	)

	It("backs up the configuration without --no-tui", func() {
		file := filepath.Join(dirs.Config, "config", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("git: {}\n"), 0o600)).To(Succeed())

		output, err := run("--description", "before")

		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Created backup"))
		Expect(backups()).To(ConsistOf(HaveField("Description", "before")))
	})

	It("fails and leaves nothing behind when a compressed backup exceeds the per-file limit", func() {
		file := filepath.Join(dirs.Config, "config", "big.yaml")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		f, err := os.Create(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.Truncate(backup.MaxFileSize + 1)).To(Succeed())
		Expect(f.Close()).To(Succeed())

		_, err = run()
		Expect(err).To(MatchError(And(
			ContainSubstring("big.yaml"),
			ContainSubstring("104857600 bytes"),
			ContainSubstring("--compress=false"),
		)))
		Expect(backups()).To(BeEmpty())
		Expect(filepath.Glob(filepath.Join(dirs.Backups(), "backup-*"))).To(BeEmpty())
	})

	It("does not stop a custom template from being created on a new home", func() {
		source := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(source, "applications.yaml"), []byte("applications: []\n"), 0o600)).To(Succeed())
		cmd := commands.NewTemplateCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs([]string{"custom", "create", "mine", "--name", "Mine", "--description", "d", "--source-dir", source})
		Expect(cmd.Execute()).To(Succeed())
	})
})

var _ = Describe("config backup delete", func() {
	It("refuses an ID with a path before it asks for confirmation", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		cmd := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs([]string{"backup", "delete", ".."})
		Expect(cmd.Execute()).To(MatchError(`invalid backup id ".."`))
	})
})

var _ = Describe("config backup restore", func() {
	var (
		home    string
		dirs    devexpaths.Dirs
		manager *backup.BackupManager
		id      string
	)
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs = devexpaths.ForHome(home)
		file := filepath.Join(dirs.Config, "config", "config.yaml")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("git: {}\n"), 0o600)).To(Succeed())
		manager = backup.NewBackupManager(dirs.Config)
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		id = saved.ID
	})
	runRestore := func(args ...string) (string, error) {
		cmd := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs(append([]string{"backup", "restore"}, args...))
		return captureCmdStdout(cmd.Execute)
	}

	It("prints the pre-restore backup message only when one was created", func() {
		Expect(os.RemoveAll(filepath.Join(dirs.Config, "config"))).To(Succeed())
		output, err := runRestore(id, "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Successfully restored backup: " + id))
		Expect(output).NotTo(ContainSubstring("A pre-restore backup was created automatically"))

		output, err = runRestore(id, "--force")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("A pre-restore backup was created automatically"))
	})
})

var _ = Describe("config backup compare (#1537)", func() {
	var (
		home string
		dirs devexpaths.Dirs
	)
	BeforeEach(func() {
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs = devexpaths.ForHome(home)
	})
	write := func(dir, name, content string) {
		GinkgoHelper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	user := func(name, content string) { write(filepath.Join(dirs.Config, "config"), name, content) }
	create := func(options backup.BackupOptions) string {
		GinkgoHelper()
		options.Type = "manual"
		saved, err := backup.NewBackupManager(dirs.Config).CreateBackup(options)
		Expect(err).NotTo(HaveOccurred())
		return saved.ID
	}
	compare := func(ids ...string) string {
		GinkgoHelper()
		cmd := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs(append([]string{"backup", "compare"}, ids...))
		output, err := captureCmdStdout(cmd.Execute)
		Expect(err).NotTo(HaveOccurred())
		return output
	}

	DescribeTable("names the files whose content differs", func(compress1, compress2 bool) {
		for _, name := range []string{"system/git.yaml", "system/ssh.yaml", "removed.yaml", "same.yaml"} {
			user(name, name+"\n")
		}
		first := create(backup.BackupOptions{Compress: compress1})
		later := time.Now().Add(time.Hour)
		Expect(os.Chtimes(filepath.Join(dirs.Config, "config", "same.yaml"), later, later)).To(Succeed())
		unchanged := create(backup.BackupOptions{Compress: compress2})

		output := compare(first, unchanged)
		Expect(output).To(ContainSubstring("No differences found"))
		Expect(output).NotTo(ContainSubstring("Not compared"))

		user("system/git.yaml", "edited\n")
		user("system/ssh.yaml", "edited\n")
		user("added.yaml", "added\n")
		Expect(os.Remove(filepath.Join(dirs.Config, "config", "removed.yaml"))).To(Succeed())
		second := create(backup.BackupOptions{Compress: compress2})

		output = compare(first, second)
		Expect(output).To(And(
			ContainSubstring("Added files:\n  + added.yaml\n\n"),
			ContainSubstring("Removed files:\n  - removed.yaml\n\n"),
			ContainSubstring("Modified files:\n  ~ "+filepath.Join("system", "git.yaml")+"\n  ~ "+filepath.Join("system", "ssh.yaml")+"\n"),
			Not(ContainSubstring("same.yaml")), Not(ContainSubstring("tar.gz")), Not(ContainSubstring("No differences"))))
	},
		Entry("in compressed backups", true, true),
		Entry("in uncompressed backups", false, false),
		Entry("in a compressed and an uncompressed one", true, false),
	)

	It("compares every place that both backups hold", func() {
		user("same.yaml", "same\n")
		write(dirs.Defaults(), "applications/a.yaml", "a\n")
		first := create(backup.BackupOptions{Compress: true, Parts: backup.EveryPart()})
		write(dirs.Defaults(), "applications/a.yaml", "edited\n")
		write(dirs.Config, "config.yaml", "verbose: true\n")
		second := create(backup.BackupOptions{Compress: true, Parts: backup.EveryPart()})

		Expect(compare(first, second)).To(And(
			ContainSubstring("~ "+filepath.Join(dirs.Defaults(), "applications", "a.yaml")),
			ContainSubstring("+ "+filepath.Join(dirs.Config, "config.yaml"))))
	})

	It("says what only one of the backups holds, and doesn't call its files added", func() {
		user("same.yaml", "same\n")
		write(dirs.Defaults(), "applications/a.yaml", "a\n")
		first := create(backup.BackupOptions{Compress: true})
		second := create(backup.BackupOptions{Compress: true, Parts: backup.EveryPart()})

		Expect(compare(first, second)).To(And(
			ContainSubstring("No differences found"),
			ContainSubstring("Not compared, because only one of the backups holds it: "+dirs.Defaults()),
			ContainSubstring("Not compared, because only one of the backups holds it: "+filepath.Join(dirs.Config, "config.yaml"))))
	})

	It("fails when a backup can't be read, instead of reporting differences", func() {
		user("same.yaml", "same\n")
		first, second := create(backup.BackupOptions{Compress: true}), create(backup.BackupOptions{Compress: true})
		dir, err := backup.NewBackupManager(dirs.Config).BackupDir(second)
		Expect(err).NotTo(HaveOccurred())
		write(dir, "config.tar.gz", "damaged")
		cmd := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, nil)
		cmd.SetArgs([]string{"backup", "compare", first, second})
		_, err = captureCmdStdout(cmd.Execute)
		Expect(err).To(MatchError(ContainSubstring("failed to read backup " + second)))
	})
})
