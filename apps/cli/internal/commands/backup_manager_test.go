package commands

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

func savedContent(path string) string {
	GinkgoHelper()
	b, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	Expect(err).NotTo(HaveOccurred())
	return string(b)
}

// lockedInstaller fails to remove any package.
type lockedInstaller struct{ *channelTestInstaller }

func (i lockedInstaller) Uninstall(command string, repo types.Repository) error {
	return errors.Join(i.channelTestInstaller.Uninstall(command, repo), errors.New("dpkg is locked"))
}

var _ = Describe("Complete uninstall backups", func() {
	var home, data string
	var app types.AppConfig
	var repo *mocks.MockRepository
	var installer *channelTestInstaller
	var bm *BackupManager
	var out bytes.Buffer
	ctx := context.Background()

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home = testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		out.Reset()
		repo = mocks.NewMockRepository()
		bm = NewBackupManager(repo)
		installer = &channelTestInstaller{}
		DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return installer }))
		data = filepath.Join(home, "data")
		Expect(os.WriteFile(data, []byte("mine"), 0600)).To(Succeed())
		app = types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "apt", UninstallCommand: "demo", CleanupFiles: []string{"~/data"}}
		Expect(repo.AddApp(app.Name)).To(Succeed())
	})
	run := func(apps ...types.AppConfig) error {
		return executeUninstall(ctx, apps, nil, uninstallExecution{force: true, backup: true}, repo, &out, &out)
	}
	block := func() {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(bm.backupDir), 0700)).To(Succeed())
		Expect(os.WriteFile(bm.backupDir, nil, 0600)).To(Succeed())
	}
	record := func() string {
		GinkgoHelper()
		dest := filepath.Join(home, "recorded")
		result := configfiles.Apply(ctx, app.Name, []types.ConfigFile{{Source: data, Destination: dest}}, false, nil)
		Expect(result.Warnings).To(BeEmpty())
		Expect(result.Files).To(HaveLen(1))
		return dest
	}

	It("keeps the package, startup lines, files and records when no backup can be created", func() {
		dest := record()
		init := map[string]string{"bash": "export DEMO=1"}
		app.PostInstall = []types.InstallCommand{{ShellInit: init}}
		_, err := shellrc.ApplyHook(ctx, types.InstallCommand{ShellInit: init})
		Expect(err).NotTo(HaveOccurred())
		block()
		Expect(run(app)).To(HaveOccurred())
		Expect(out.String()).To(And(ContainSubstring("Not uninstalled: the backup failed"), ContainSubstring(data), ContainSubstring(dest), ContainSubstring("leave out --backup")))
		Expect(installer.uninstalled).To(BeEmpty())
		Expect(repo.GetApp(app.Name)).NotTo(BeNil())
		Expect(savedContent(filepath.Join(home, ".bashrc"))).To(ContainSubstring("export DEMO=1"))
		Expect(savedContent(dest)).To(Equal("mine"))
		Expect(savedContent(data)).To(Equal("mine"))
		got, err := configfiles.ReadResult(app.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Files).To(HaveLen(1))
	})

	It("requires a backup before cleaning an absent package", func() {
		installer.installed = map[string]bool{}
		block()
		Expect(run(app)).To(HaveOccurred())
		Expect(savedContent(data)).To(Equal("mine"))
		Expect(repo.GetApp(app.Name)).NotTo(BeNil())
	})

	It("names every unreadable file, discards only the partial copy and continues", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			Skip("mode 000 cannot deny reads here")
		}
		dir := filepath.Join(home, "private")
		Expect(os.MkdirAll(filepath.Join(dir, "locked"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "locked", "ok"), nil, 0600)).To(Succeed())
		Expect(os.Chmod(filepath.Join(dir, "locked"), 0500)).To(Succeed())
		DeferCleanup(os.Chmod, filepath.Join(dir, "locked"), fs.FileMode(0700))
		a, b := filepath.Join(dir, "one"), filepath.Join(dir, "two")
		for _, path := range []string{a, b} {
			Expect(os.WriteFile(path, nil, 0000)).To(Succeed())
		}
		app.CleanupFiles = []string{dir}
		next := app
		next.Name, next.UninstallCommand, next.CleanupFiles = "next", "next", nil
		Expect(repo.AddApp(next.Name)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(bm.backupDir, "untouched"), 0700)).To(Succeed())
		Expect(run(app, next)).To(MatchError(And(ContainSubstring(a), ContainSubstring(b))))
		Expect(installer.uninstalled).To(Equal([]string{"next"}))
		Expect(a).To(BeAnExistingFile())
		dirs, err := os.ReadDir(bm.backupDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(dirs).To(HaveLen(2))
		Expect(dirs[0].Name()).To(HavePrefix("next_"))
		Expect(dirs[1].Name()).To(Equal("untouched"))
	})

	It("copies destinations known only to the config record", func() {
		dest := record()
		entry, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app))
		Expect(err).NotTo(HaveOccurred())
		Expect(entry.ConfigFiles).To(Equal([]string{dest}))
	})

	It("copies a config symlink itself", func() {
		link := filepath.Join(home, "link")
		testhost.Symlink(GinkgoT(), data, link)
		app.ConfigFiles = []types.ConfigFile{{Destination: link}}
		entry, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Readlink(filepath.Join(entry.BackupPath, "originals", "config", "1", "link"))).To(Equal(data))
	})

	It("names each file once, by its full path", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			Skip("mode 000 cannot deny reads here")
		}
		secret := filepath.Join(home, "folder", "secret")
		Expect(os.MkdirAll(filepath.Dir(secret), 0700)).To(Succeed())
		Expect(os.WriteFile(secret, nil, 0000)).To(Succeed())
		app.CleanupFiles = []string{"~/folder"}
		_, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app))
		Expect(err).To(MatchError(secret + ": permission denied"))
	})

	It("doesn't copy what a link that replaced a file points to", func() {
		if err := os.Symlink("data", filepath.Join(home, "swapped")); err != nil {
			Skip("this host cannot create links: " + err.Error())
		}
		root, err := os.OpenRoot(home)
		Expect(err).NotTo(HaveOccurred())
		defer root.Close()
		Expect(copyRegular(root, "swapped", root, "copy")).To(MatchError(ContainSubstring("changed")))
		Expect(filepath.Join(home, "copy")).NotTo(BeAnExistingFile())
	})

	It("names the unreadable files of every folder", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			Skip("mode 000 cannot deny reads here")
		}
		app.CleanupFiles = nil
		names := []string{"one", "two"}
		want := make([]OmegaMatcher, 0, len(names))
		for _, name := range names {
			secret := filepath.Join(home, name, "secret")
			Expect(os.MkdirAll(filepath.Dir(secret), 0700)).To(Succeed())
			Expect(os.WriteFile(secret, nil, 0000)).To(Succeed())
			app.CleanupFiles = append(app.CleanupFiles, "~/"+name)
			want = append(want, ContainSubstring(secret+": permission denied"))
		}
		_, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app))
		Expect(err).To(MatchError(And(want...)))
	})

	It("follows a link on the way to the backups folder", func() {
		disk := filepath.Join(testhost.TempDir(GinkgoT()), "disk")
		Expect(os.MkdirAll(disk, 0700)).To(Succeed())
		Expect(os.MkdirAll(filepath.Dir(filepath.Dir(bm.backupDir)), 0700)).To(Succeed())
		if err := os.Symlink(disk, filepath.Dir(bm.backupDir)); err != nil {
			Skip("this host cannot create links: " + err.Error())
		}
		entry, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app))
		Expect(err).NotTo(HaveOccurred())
		Expect(entry.DataFiles).To(Equal([]string{data}))
	})

	It("refuses to back up an ancestor of the backups folder", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		app.CleanupFiles = []string{filepath.Dir(bm.backupDir)}
		_, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app))
		Expect(err).To(MatchError(ContainSubstring("contains the backups folder")))
	})

	DescribeTable("stops active services before copying data", func(failure string) {
		if runtime.GOOS == "windows" {
			Skip("fake systemd uses shell scripts")
		}
		bin := GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", bin)
		app.Name = "redis"
		Expect(os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\nprintf 'Id=redis.service\\nLoadState=loaded\\nActiveState=active\\n'\n"), 0500)).To(Succeed())
		GinkgoT().Setenv("DENY", failure)
		Expect(os.WriteFile(filepath.Join(bin, "sudo"), []byte(`#!/bin/sh
echo "$*" >> "$HOME/calls"
if [ "$2" = stop ]; then
  [ "$DENY" = stop ] && exit 1
  echo flushed > "$HOME/data"
fi
`), 0500)).To(Succeed())
		switch failure {
		case "copy":
			block()
		case "removal":
			DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return lockedInstaller{installer} }))
		}
		err := run(app)
		want := "systemctl stop redis.service\n"
		if failure == "" {
			Expect(err).NotTo(HaveOccurred())
			backups, err := bm.ListBackups()
			Expect(err).NotTo(HaveOccurred())
			Expect(backups).To(HaveLen(1))
			Expect(savedContent(filepath.Join(backups[0].BackupPath, "originals", "data", "1", "data"))).To(Equal("flushed\n"))
		} else {
			Expect(err).To(HaveOccurred())
			Expect(installer.uninstalled).To(HaveLen(map[string]int{"removal": 1}[failure]))
			if failure != "stop" {
				want += "systemctl start redis.service\n"
			}
		}
		Expect(savedContent(filepath.Join(home, "calls"))).To(Equal(want))
	}, Entry("captures the last write", ""), Entry("restarts stopped units on failure", "copy"), Entry("restarts them when the package can't be removed", "removal"), Entry("keeps data when stopping fails", "stop"))
})
