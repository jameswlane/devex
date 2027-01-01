package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

// brokenSource fails to read or write recorded configuration files.
type brokenSource struct {
	types.Repository
	read, write bool
}

func (r *brokenSource) Get(key string) (string, error) {
	if r.read && strings.HasPrefix(key, "installed-app-config:") {
		return "", errors.New("marker read failed")
	}
	return r.Repository.Get(key)
}

func (r *brokenSource) Set(key, value string) error {
	if r.write && value != "" && strings.HasPrefix(key, "installed-app-config:") {
		return errors.New("marker write failed")
	}
	return r.Repository.Set(key, value)
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

var _ = Describe("Uninstall backup round trip", func() {
	ctx := context.Background()
	var home, conf, data string
	var app types.CrossPlatformApp
	var repo types.Repository
	var settings config.CrossPlatformSettings
	var bm *BackupManager
	var out bytes.Buffer
	write := func(path, value string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(value), 0600)).To(Succeed())
	}
	configs := func(paths ...string) {
		app.ConfigFiles = nil
		for _, path := range paths {
			app.ConfigFiles = append(app.ConfigFiles, types.ConfigFile{Source: filepath.Join(home, "source"), Destination: path})
		}
	}
	cleanup := func(paths ...string) {
		app.Install[0].Config["options"] = map[string]any{"cleanup_files": paths}
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home = testhost.TempDir(GinkgoT())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		GinkgoT().Setenv("SHELL", "/bin/bash")
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return removableInstaller{} }))
		out.Reset()
		repo = mocks.NewMockRepository()
		bm = NewBackupManager(repo)
		settings = config.CrossPlatformSettings{HomeDir: home}
		app = types.CrossPlatformApp{Name: "Demo", Description: "demo", Category: "Utilities", Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"demo"}}}}}
		conf = filepath.Join(home, ".config", "demo", "app.conf")
		data = filepath.Join(home, "data")
		configs(conf)
		cleanup(data)
	})
	backup := func() string {
		GinkgoHelper()
		entry, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app.ToLegacyAppConfig()))
		Expect(err).NotTo(HaveOccurred())
		return entry.BackupPath
	}
	rollback := func(name string, c, d bool) error {
		out.Reset()
		return runRollback(ctx, name, true, c, d, repo, settings, &out)
	}
	run := func(c, d bool) error {
		settings.ApplicationOverrides = []types.CrossPlatformApp{app}
		return rollback(app.Name, c, d)
	}
	uninstall := func(backup bool) error {
		return executeUninstall(ctx, []types.AppConfig{app.ToLegacyAppConfig()}, nil, uninstallExecution{force: true, backup: backup}, repo, &out, &out)
	}
	info := func(path string) fs.FileInfo {
		GinkgoHelper()
		stat, err := os.Lstat(path)
		Expect(err).NotTo(HaveOccurred())
		return stat
	}
	It("does not invent a configuration source on restoring a tracked backup", func() {
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		backup()
		Expect(clearUninstallRecords(repo, app.Name)).To(Succeed())
		viper.SetConfigFile(filepath.Join(home, "another.yaml"))
		viper.Set("applications", []string{app.Name})
		Expect(run(false, false)).To(Succeed())
		Expect(repo.GetApp(app.Name)).NotTo(BeNil())
		Expect(inventory.ReadConfig(repo, app.Name)).To(BeEmpty())
	})
	It("restores the configuration source of an application that was uninstalled", func() {
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		Expect(repo.Set(inventory.ConfigKey(app.Name), "team.yaml")).To(Succeed())
		Expect(uninstall(true)).To(Succeed())
		Expect(inventory.ReadConfig(repo, app.Name)).To(BeEmpty())
		Expect(run(false, false)).To(Succeed())
		Expect(inventory.ReadConfig(repo, app.Name)).To(Equal("team.yaml"))
	})
	It("refuses a backup without the recorded source, and restores the source on a second rollback", func() {
		broken := &brokenSource{Repository: repo}
		repo, bm = broken, NewBackupManager(broken)
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		Expect(repo.Set(inventory.ConfigKey(app.Name), "team.yaml")).To(Succeed())
		broken.read = true
		_, err := bm.CreateBackup(ctx, newRemovalTarget(ctx, app.ToLegacyAppConfig()))
		Expect(err).To(MatchError(ContainSubstring("marker read failed")))
		broken.read = false
		Expect(uninstall(true)).To(Succeed())
		broken.write = true
		Expect(run(false, false)).To(MatchError(ContainSubstring("marker write failed")))
		broken.write = false
		Expect(run(false, false)).To(Succeed())
		Expect(inventory.ReadConfig(repo, app.Name)).To(Equal("team.yaml"))
		Expect(repo.Set(inventory.ConfigKey(app.Name), "newer.yaml")).To(Succeed())
		Expect(run(false, false)).To(Succeed())
		Expect(inventory.ReadConfig(repo, app.Name)).To(Equal("newer.yaml"))
	})
	It("clears a stale source when restoring an untracked backup", func() {
		backup()
		const marker = "installed-app-config:demo"
		Expect(repo.Set(marker, "earlier.yaml")).To(Succeed())
		Expect(run(false, false)).To(Succeed())
		Expect(repo.ListApps()).To(BeEmpty())
		Expect(repo.Get(marker)).To(BeEmpty())
	})
	It("restores separate files and folders with equal names without touching a home file", func() {
		other := filepath.Join(home, "other", "app.conf")
		second := filepath.Join(home, "second", "data")
		configs(conf, other)
		cleanup(data, second)
		for _, path := range []string{conf, other, filepath.Join(data, "notes"), filepath.Join(second, "notes")} {
			write(path, path)
		}
		backup()
		for _, path := range []string{filepath.Dir(conf), other, data, second} {
			Expect(os.RemoveAll(path)).To(Succeed())
		}
		unrelated := filepath.Join(home, "app.conf")
		write(unrelated, "unrelated")
		Expect(run(true, true)).To(Succeed())
		Expect(savedContent(unrelated)).To(Equal("unrelated"))
		for _, path := range []string{conf, other, filepath.Join(data, "notes"), filepath.Join(second, "notes")} {
			Expect(savedContent(path)).To(Equal(path))
		}
		Expect(repo.ListApps()).To(BeEmpty())
	})
	It("preserves permissions, timestamps and dangling links under a read-only folder", func() {
		note := filepath.Join(data, "notes")
		bin := filepath.Join(data, "bin")
		link := filepath.Join(data, "link")
		write(conf, "config")
		write(note, "contents")
		write(bin, "program")
		testhost.Symlink(GinkgoT(), "missing", link)
		stamp := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
		modes := map[string]fs.FileMode{conf: 0600, note: 0640, bin: 0755, data: 0500}
		for path, mode := range modes {
			Expect(os.Chmod(path, mode)).To(Succeed())
			Expect(os.Chtimes(path, stamp, stamp)).To(Succeed())
		}
		dir := backup()
		DeferCleanup(func() {
			_ = os.Chmod(data, info(home).Mode())
			_ = os.Chmod(filepath.Join(dir, "originals", "data", "1", "data"), info(home).Mode())
		})
		Expect(os.Chmod(data, info(home).Mode())).To(Succeed())
		Expect(os.RemoveAll(data)).To(Succeed())
		Expect(os.Remove(conf)).To(Succeed())
		Expect(run(true, true)).To(Succeed())
		Expect(os.Readlink(link)).To(Equal("missing"))
		for path, mode := range modes {
			stat := info(path)
			Expect(stat.ModTime()).To(BeTemporally("==", stamp))
			if runtime.GOOS != "windows" {
				Expect(stat.Mode().Perm()).To(Equal(mode))
			}
		}
	})
	DescribeTable("only restores the requested kind", func(restoreConfig bool) {
		write(conf, "config")
		write(data, "data")
		backup()
		Expect(os.Remove(conf)).To(Succeed())
		Expect(os.Remove(data)).To(Succeed())
		Expect(run(restoreConfig, !restoreConfig)).To(Succeed())
		if restoreConfig {
			Expect(savedContent(conf)).To(Equal("config"))
			Expect(data).NotTo(BeAnExistingFile())
		} else {
			Expect(savedContent(data)).To(Equal("data"))
			Expect(conf).NotTo(BeAnExistingFile())
		}
	}, Entry("config", true), Entry("data", false))

	It("saves different content beside the destination and leaves an identical file in place", func() {
		write(conf, "saved")
		write(data, "same")
		backup()
		write(conf, "new")
		before := info(data)
		Expect(run(true, true)).To(Succeed())
		Expect(savedContent(conf)).To(Equal("saved"))
		copies, err := filepath.Glob(conf + ".*.devex-bak")
		Expect(err).NotTo(HaveOccurred())
		Expect(copies).To(HaveLen(1))
		Expect(savedContent(copies[0])).To(Equal("new"))
		Expect(out.String()).To(ContainSubstring(copies[0]))
		Expect(os.SameFile(before, info(data))).To(BeTrue())
	})
	It("stops at Ctrl-C and names what is left", func() {
		second := filepath.Join(home, "second", "data")
		cleanup(data, second)
		write(data, "saved")
		write(second, "saved")
		backup()
		write(data, "live")
		write(second, "live")
		settings.ApplicationOverrides = []types.CrossPlatformApp{app}
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		err := runRollback(runCtx, app.Name, true, false, true, repo, settings, writerFunc(func(p []byte) (int, error) {
			if bytes.Contains(p, []byte("Kept the previous "+data)) {
				cancel()
			}
			return len(p), nil
		}))
		Expect(err).To(MatchError(And(ContainSubstring(second), ContainSubstring("not restored"))))
		Expect(savedContent(data)).To(Equal("saved"))
		Expect(savedContent(second)).To(Equal("live"))
	})
	It("names a missing copy while restoring the others and preserving the destination", func() {
		write(conf, "saved")
		write(data, "data")
		dir := backup()
		write(conf, "keep")
		Expect(os.RemoveAll(filepath.Join(dir, "originals", "config"))).To(Succeed())
		Expect(os.Remove(data)).To(Succeed())
		Expect(run(true, true)).To(MatchError(ContainSubstring(conf)))
		Expect(savedContent(conf)).To(Equal("keep"))
		Expect(savedContent(data)).To(Equal("data"))
	})
	It("returns the original to its recorded location for the next uninstall", func() {
		write(conf, "mine")
		write(filepath.Join(home, "source"), "installed")
		cleanup(filepath.Dir(conf))
		record := configfiles.Apply(ctx, app.Name, app.ConfigFiles, false, nil)
		Expect(record.Warnings).To(BeEmpty())
		Expect(record.Files).To(HaveLen(1))
		Expect(uninstall(true)).To(Succeed())
		Expect(savedContent(conf)).To(Equal("mine"))
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(conf)).To(Equal("installed"))
		Expect(savedContent(record.Files[0].Backup)).To(Equal("mine"))
		got, err := configfiles.ReadResult(app.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Files).To(Equal(record.Files))
		Expect(uninstall(false)).To(Succeed())
		Expect(savedContent(conf)).To(Equal("mine"))
	})
	It("rebuilds the record for matching copies only even without restoring config", func() {
		write(filepath.Join(home, "source"), "installed")
		configs(conf, filepath.Join(home, "changed"))
		record := configfiles.Apply(ctx, app.Name, app.ConfigFiles, false, nil)
		Expect(record.Files).To(HaveLen(2))
		backup()
		Expect(configfiles.Forget(app.Name)).To(Succeed())
		write(filepath.Join(home, "changed"), "mine")
		Expect(run(false, false)).To(Succeed())
		got, err := configfiles.ReadResult(app.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Files).To(Equal(record.Files[:1]))
	})
	It("previews a blocked PowerShell update and retries it without losing the other edition", func() {
		DeferCleanup(shellrc.PinWindowsForTesting(true))
		one, two := filepath.Join(home, "Core", shellrc.ProfileName), filepath.Join(home, "Desktop", shellrc.ProfileName)
		blocked := "Restricted"
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return []powershell.Edition{{Name: "Core", Core: true, Profile: one}, {Name: "Desktop", Profile: two, Blocked: blocked}}, nil
		}))
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		Expect(tui.RecordLifecycle(repo, app.Name, true)).To(Succeed())
		const line = "$env:DEMO = 'changed'"
		app.Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{shellrc.PowerShell: line}}}
		update := func(preview *tui.HookPreview) tui.InstalledUpdate {
			return tui.UpdateInstalled(shellrc.WithShell(ctx, shellrc.PowerShell), repo, settings, []types.CrossPlatformApp{app}, preview)[0]
		}
		plan := update(&tui.HookPreview{})
		Expect(strings.Join(plan.Lines, "\n")).To(And(ContainSubstring("would fail: Desktop"), ContainSubstring(one)))
		Expect(one).NotTo(BeAnExistingFile())
		partial := update(nil)
		Expect(partial.Err).To(MatchError(ContainSubstring("Restricted")))
		Expect(strings.Join(partial.Lines, "\n")).To(ContainSubstring(one))
		Expect(savedContent(one)).To(ContainSubstring(line))
		Expect(two).NotTo(BeAnExistingFile())
		blocked = ""
		Expect(update(nil).Err).NotTo(HaveOccurred())
		Expect(savedContent(two)).To(Equal(savedContent(one)))
	})
	It("retires old PowerShell lines only after the rollback-on-failure batch succeeds", func() {
		DeferCleanup(shellrc.PinWindowsForTesting(true))
		one, two := filepath.Join(home, "Core", shellrc.ProfileName), filepath.Join(home, "Desktop", shellrc.ProfileName)
		var blocked string
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return []powershell.Edition{{Core: true, Profile: one}, {Profile: two, Blocked: blocked}}, nil
		}))
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		prepare, install := prepareApplicationInstallers, installApplication
		DeferCleanup(func() { prepareApplicationInstallers, installApplication = prepare, install })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			return shellrc.InstallHook(ctx, app.Name, app.Hooks.PostInstall[0])
		}
		target := shellrc.WithShell(ctx, shellrc.PowerShell)
		batch := func(line string) error {
			app.Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{shellrc.PowerShell: line}}}
			return runRollbackBatch(target, &out, []types.CrossPlatformApp{app}, repo, settings, nil)
		}
		const old, next = "$env:OLD = 1", "$env:NEW = 2"
		Expect(batch(old)).To(Succeed())
		blocked = "Restricted"
		Expect(batch(next)).To(MatchError(ContainSubstring(blocked)))
		Expect(savedContent(one)).To(ContainSubstring(old))
		Expect(savedContent(two)).To(ContainSubstring(old))
		blocked = ""
		Expect(batch(next)).To(Succeed())
		for _, profile := range []string{one, two} {
			Expect(savedContent(profile)).To(And(ContainSubstring(next), Not(ContainSubstring(old))))
		}
	})
	It("restores only the PowerShell entries backed up from each edition", func() {
		DeferCleanup(shellrc.PinWindowsForTesting(true))
		one, two := filepath.Join(home, "Core", shellrc.ProfileName), filepath.Join(home, "Desktop", shellrc.ProfileName)
		host := func(blocked string) func() {
			return powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
				return []powershell.Edition{{Core: true, Profile: one}, {Name: "Desktop", Profile: two, Blocked: blocked}}, nil
			})
		}
		DeferCleanup(host(""))
		const line = "$env:DEMO = 'power'"
		hook := types.InstallCommand{ShellInit: map[string]string{shellrc.PowerShell: line}, Alias: map[string]string{"ll": "Get-ChildItem"}}
		app.Hooks.PostInstall = []types.InstallCommand{hook}
		write(one, "$env:DEMO = 'mine'\r\n")
		write(two, "# desktop\r\n")
		Expect(shellrc.InstallHook(shellrc.WithShell(ctx, shellrc.PowerShell), app.Name, hook)).To(Succeed())
		first, second := savedContent(one), savedContent(two)
		Expect(first).NotTo(ContainSubstring(line))
		Expect(second).To(ContainSubstring(line))
		Expect(uninstall(true)).To(Succeed())
		Expect(savedContent(one)).NotTo(ContainSubstring("function ll"))
		Expect(savedContent(two)).NotTo(ContainSubstring(line))
		viper.Set("dry-run", true)
		Expect(run(true, false)).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring(one), ContainSubstring(two)))
		Expect(savedContent(two)).NotTo(ContainSubstring(line))
		unblock := host("Restricted")
		out.Reset()
		Expect(run(true, false)).To(MatchError(ContainSubstring("Restricted")), "the restore itself would fail")
		Expect(out.String()).To(And(ContainSubstring("Cannot restore: Desktop"), ContainSubstring(one)))
		unblock()
		viper.Set("dry-run", false)
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(one)).To(Equal(first))
		Expect(savedContent(two)).To(Equal(second))
		Expect(uninstall(false)).To(Succeed())
		Expect(savedContent(one)).To(Equal("$env:DEMO = 'mine'\r\n"))
	})
	It("puts back startup lines only in the shells that had them", func() {
		init := map[string]string{"bash": "export DEMO=1", "zsh": "export DEMO=2"}
		app.Hooks.PostInstall = []types.InstallCommand{{ShellInit: init}}
		_, err := shellrc.ApplyHook(ctx, types.InstallCommand{ShellInit: init})
		Expect(err).NotTo(HaveOccurred())
		Expect(uninstall(true)).To(Succeed())
		GinkgoT().Setenv("SHELL", "/bin/zsh")
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(filepath.Join(home, ".bashrc"))).To(ContainSubstring("export DEMO=1"))
		Expect(filepath.Join(home, ".zshrc")).NotTo(BeAnExistingFile())
	})
	It("puts back the lines of earlier definitions, which the next uninstall removes (#1566)", func() {
		rc := filepath.Join(home, ".bashrc")
		for _, hook := range []types.InstallCommand{
			{ShellInit: map[string]string{"bash": "export DEMO=1"}, Path: []string{"~/.demo/1"}},
			{ShellInit: map[string]string{"bash": "export DEMO=2"}, Path: []string{"~/.demo/2"}},
		} {
			app.Hooks.PostInstall = []types.InstallCommand{hook}
			Expect(shellrc.InstallHook(ctx, app.Name, types.InstallCommand{ShellInit: hook.ShellInit, Path: hook.Path})).To(Succeed())
			Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		}
		before := savedContent(rc)
		Expect(uninstall(true)).To(Succeed())
		Expect(savedContent(rc)).NotTo(ContainSubstring("demo"))
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(rc)).To(Equal(before))
		Expect(uninstall(false)).To(Succeed())
		Expect(savedContent(rc)).NotTo(Or(ContainSubstring("DEMO"), ContainSubstring("demo")))
	})
	It("puts back in each shell only the lines that were in its file (#1566)", func() {
		init := map[string]string{"bash": "export DEMO=2", "zsh": "export DEMO=zsh"}
		Expect(shellrc.InstallHook(shellrc.WithShell(ctx, "zsh"), app.Name, types.InstallCommand{ShellInit: map[string]string{"zsh": "export DEMO=1"}})).To(Succeed())
		app.Hooks.PostInstall = []types.InstallCommand{{ShellInit: init}}
		Expect(shellrc.InstallHook(shellrc.WithShell(ctx, "bash"), app.Name, types.InstallCommand{ShellInit: init})).To(Succeed())
		Expect(uninstall(true)).To(Succeed())
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(filepath.Join(home, ".bashrc"))).To(ContainSubstring("export DEMO=2"))
		Expect(savedContent(filepath.Join(home, ".zshrc"))).To(And(ContainSubstring("export DEMO=1"), Not(ContainSubstring("DEMO=zsh"))))
	})
	It("puts back the aliases of an application (#849)", func() {
		app.Hooks.PostInstall = []types.InstallCommand{{Alias: map[string]string{"LL": "ls -la"}}}
		Expect(shellrc.InstallHook(shellrc.WithShell(ctx, "bash"), app.Name, app.Hooks.PostInstall[0])).To(Succeed())
		Expect(uninstall(true)).To(Succeed())
		Expect(savedContent(filepath.Join(home, ".bashrc"))).NotTo(ContainSubstring("LL"))
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(filepath.Join(home, ".bashrc"))).To(ContainSubstring("alias LL='ls -la'\n"))
	})
	It("puts back the systemd user units as they were (#848)", func() {
		fake := testhelper.FakeSystemctl(GinkgoT())
		source, installed := filepath.Join(home, "demo.service"), filepath.Join(home, ".config", "systemd", "user", "demo.service")
		write(source, "[Service]\nExecStart=/bin/true\n[Install]\n")
		app.Hooks.PostInstall = []types.InstallCommand{{SystemdUser: &types.SystemdUserUnit{Unit: "demo.service", Source: source}}}
		_, err := utils.ApplySystemdUnit(ctx, app.Name, *app.Hooks.PostInstall[0].SystemdUser, systemduser.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(uninstall(true)).To(Succeed())
		Expect(installed).NotTo(BeAnExistingFile())
		Expect(fake.State("demo.service")).To(BeEmpty())
		Expect(run(true, false)).To(Succeed())
		Expect(installed).To(BeAnExistingFile())
		Expect(fake.State("demo.service")).To(Equal("enabled active"))
		Expect(uninstall(false)).To(Succeed())
		Expect(installed).NotTo(BeAnExistingFile())
		Expect(fake.State("demo.service")).To(BeEmpty())
	})
	It("doesn't start the systemd user units when a file can't be restored (#848)", func() {
		fake := testhelper.FakeSystemctl(GinkgoT())
		source := filepath.Join(home, "demo.service")
		write(source, "[Service]\nExecStart=/bin/true\n[Install]\n")
		write(conf, "setting")
		app.Hooks.PostInstall = []types.InstallCommand{{SystemdUser: &types.SystemdUserUnit{Unit: "demo.service", Source: source}}}
		_, err := utils.ApplySystemdUnit(ctx, app.Name, *app.Hooks.PostInstall[0].SystemdUser, systemduser.Options{})
		Expect(err).NotTo(HaveOccurred())
		Expect(uninstall(true)).To(Succeed())
		Expect(os.RemoveAll(filepath.Dir(conf))).To(Succeed())
		write(filepath.Dir(conf), "in the way")
		Expect(run(true, false)).To(MatchError(ContainSubstring("the systemd user units of Demo were not started")))
		Expect(fake.State("demo.service")).To(BeEmpty())

		Expect(os.Remove(filepath.Dir(conf))).To(Succeed())
		Expect(run(true, false)).To(Succeed(), "it can be tried again")
		Expect(fake.State("demo.service")).To(Equal("enabled active"))
	})
	DescribeTable("reinstates tracking from the saved definition and receipt", func(changed bool) {
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		Expect(tui.RecordLifecycle(repo, app.Name, !changed)).To(Succeed())
		before, ok := inventory.ReadReceipt(repo, app.Name)
		Expect(ok).To(BeTrue())
		raw, err := repo.Get("installed-app-definition:demo")
		Expect(err).NotTo(HaveOccurred())
		Expect(uninstall(true)).To(Succeed())
		if changed {
			app.Install[0].Config["packages"] = []string{"different"}
			settings.ApplicationOverrides = []types.CrossPlatformApp{app}
		}
		Expect(rollback("Demo", false, false)).To(Succeed())
		Expect(repo.GetApp("Demo")).NotTo(BeNil())
		Expect(repo.Get("installed-app-definition:demo")).To(MatchJSON(raw))
		after, ok := inventory.ReadReceipt(repo, "Demo")
		Expect(ok).To(BeTrue())
		Expect(after.Manager).To(Equal(before.Manager))
		Expect(after.Channel).To(Equal(before.Channel))
		Expect(after.Packages).To(Equal(before.Packages))
		Expect(tui.LifecycleUnfinished(repo, "Demo")).To(Equal(changed))
	}, Entry("after configuration changes", true), Entry("without any remaining configuration", false))
	It("continues restoration when saving tracking fails", func() {
		Expect(repo.AddApp(app.Name)).To(Succeed())
		write(data, "saved")
		backup()
		Expect(os.Remove(data)).To(Succeed())
		repo = failingRegistrationRepository{repo}
		Expect(run(false, true)).To(MatchError(ContainSubstring("failed to restore tracking")))
		Expect(savedContent(data)).To(Equal("saved"))
	})
	It("uses a safe unique folder and the newest manifest's real application name", func() {
		app.Name = "My/Demo:Tool"
		write(data, "old")
		first := backup()
		write(data, "new")
		second := backup()
		Expect(first).NotTo(Equal(second))
		if !strings.HasSuffix(second, "-2") {
			// A second boundary fell between the two writes.
			second = backup()
		}
		Expect(second).To(HaveSuffix("-2"))
		Expect(filepath.Dir(first)).To(Equal(bm.backupDir))
		Expect(filepath.Base(first)).To(HavePrefix("My-Demo-Tool_"))
		if runtime.GOOS != "windows" {
			Expect(info(filepath.Join(second, "backup.json")).Mode().Perm()).To(Equal(fs.FileMode(0600)))
		}
		Expect(os.Remove(data)).To(Succeed())
		settings.ApplicationOverrides = []types.CrossPlatformApp{app}
		Expect(rollback("my-demo-tool", false, true)).To(Succeed())
		Expect(savedContent(data)).To(Equal("new"))
	})
	It("stops before reinstalling when a manifest is damaged", func() {
		Expect(repo.AddApp(app.Name)).To(Succeed())
		dir := backup()
		Expect(clearUninstallRecords(repo, app.Name)).To(Succeed())
		write(filepath.Join(dir, "backup.json"), "{")
		Expect(run(true, true)).To(MatchError(And(ContainSubstring("damaged"), ContainSubstring(filepath.Join(dir, "backup.json")))))
		Expect(repo.ListApps()).To(BeEmpty())
	})
	It("doesn't skip a damaged newest backup for an older one", func() {
		app.Name = "My/Demo:Tool"
		write(data, "older")
		older := backup()
		write(filepath.Join(bm.backupDir, "My-Demo-Tool_29991230_120000", "backup.json"), "{")
		write(data, "live")
		Expect(run(false, true)).To(MatchError(ContainSubstring("damaged")))
		Expect(savedContent(data)).To(Equal("live"))
		Expect(older).To(BeADirectory())
	})
	It("still lists and restores the other backups when a manifest is damaged", func() {
		write(data, "saved")
		backup()
		Expect(os.Remove(data)).To(Succeed())
		write(filepath.Join(bm.backupDir, "Other_20261230_120000", "backup.json"), "{")
		Expect(run(false, true)).To(Succeed())
		Expect(savedContent(data)).To(Equal("saved"))
		list, err := bm.ListBackups()
		Expect(err).NotTo(HaveOccurred())
		Expect(list).To(HaveLen(2))
		Expect(listRollbackHistory(repo)).To(Succeed())
		other := collectUninstallInfo(&types.AppConfig{BaseConfig: types.BaseConfig{Name: "Other"}}, nil)
		Expect(other.HasBackup).To(BeFalse())
	})
	It("leaves an identical file of another user alone", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			Skip("requires an unprivileged Unix user")
		}
		configs("/etc/passwd")
		write(data, "saved")
		backup()
		Expect(os.Remove(data)).To(Succeed())
		Expect(run(true, true)).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("Restored config files: 1"), ContainSubstring("Restored data files: 1")))
	})
	It("records and restores the path the application uses when its folder is a link", func() {
		dotfiles := filepath.Join(home, "dotfiles")
		Expect(os.MkdirAll(dotfiles, 0700)).To(Succeed())
		Expect(os.MkdirAll(filepath.Dir(filepath.Dir(conf)), 0700)).To(Succeed())
		if err := os.Symlink(filepath.Join("..", "dotfiles"), filepath.Dir(conf)); err != nil {
			Skip("this host cannot create links: " + err.Error())
		}
		write(filepath.Join(home, "source"), "installed")
		record := configfiles.Apply(ctx, app.Name, app.ConfigFiles, false, nil)
		Expect(record.Files).To(HaveLen(1))
		Expect(uninstall(true)).To(Succeed())
		Expect(run(true, false)).To(Succeed())
		Expect(savedContent(filepath.Join(dotfiles, "app.conf"))).To(Equal("installed"))
		got, err := configfiles.ReadResult(app.Name)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Files).To(Equal(record.Files))
	})
	It("uses the catalog when the saved definition lacks the recorded channel", func() {
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		stale := app
		stale.Install = []types.InstallOption{{Provider: "flatpak", Config: map[string]any{"packages": []string{"org.demo"}}}}
		raw, err := json.Marshal(stale)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:demo", string(raw))).To(Succeed())
		Expect(uninstall(true)).To(Succeed())
		Expect(run(false, false)).To(Succeed())
		receipt, ok := inventory.ReadReceipt(repo, app.Name)
		Expect(ok).To(BeTrue())
		Expect(receipt.Manager).To(Equal("apt"))
	})
	changeEntry := func(dir, field string, value any) {
		GinkgoHelper()
		path := filepath.Join(dir, "backup.json")
		var doc map[string]any
		Expect(json.Unmarshal([]byte(savedContent(path)), &doc)).To(Succeed())
		doc["files"].([]any)[0].(map[string]any)[field] = value
		raw, err := json.Marshal(doc)
		Expect(err).NotTo(HaveOccurred())
		write(path, string(raw))
	}

	It("reports unavailable ownership but still restores the contents", func() {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			Skip("requires an unprivileged Unix user")
		}
		write(data, "saved")
		changeEntry(backup(), "uid", 0)
		Expect(os.Remove(data)).To(Succeed())
		Expect(run(false, true)).To(MatchError(And(ContainSubstring(data), ContainSubstring("sudo"))))
		Expect(savedContent(data)).To(Equal("saved"))
	})

	It("matches the backed up definition to the recorded channel", func() {
		app.Install = append(app.Install, types.InstallOption{ID: "extra", Provider: "apt", Config: map[string]any{"packages": []string{"demo-extra"}}})
		chosen, err := app.WithChannel("extra")
		Expect(err).NotTo(HaveOccurred())
		Expect(inventory.RegisterInstalled(ctx, repo, chosen, nil)).To(Succeed())
		raw, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set("installed-app-definition:demo", string(raw))).To(Succeed())
		Expect(uninstall(true)).To(Succeed())
		Expect(run(false, false)).To(Succeed())
		receipt, ok := inventory.ReadReceipt(repo, app.Name)
		Expect(ok).To(BeTrue())
		Expect(receipt.Channel).To(Equal("extra"))
		Expect(receipt.Packages).To(Equal([]string{"demo-extra"}))
	})

	DescribeTable("rejects unsafe manifest paths", func(field, value string) {
		write(data, "safe")
		changeEntry(backup(), field, value)
		Expect(run(false, true)).To(MatchError(ContainSubstring("invalid path")))
		Expect(savedContent(data)).To(Equal("safe"))
	}, Entry("escaping copy", "copy", "../outside"), Entry("relative original", "path", "relative"))

	DescribeTable("stops before restoring and enables and starts after the data is in place", func(stopFails, cancelled bool) {
		if runtime.GOOS == "windows" {
			Skip("fake systemd uses shell scripts")
		}
		app.Name = "Redis"
		write(data, "saved")
		backup()
		write(data, "live")
		bin := os.Getenv("PATH")
		for name, body := range map[string]string{
			"systemctl": "printf 'Id=redis.service\\nLoadState=loaded\\nActiveState=active\\n'",
			"sudo": `read -r value < "$HOME/data"
echo "$2 $value" >> "$HOME/calls"
[ ! -e "$HOME/busy" ] || [ "$2" != stop ]`,
		} {
			path := filepath.Join(bin, name)
			Expect(os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0500)).To(Succeed())
		}
		if stopFails {
			write(filepath.Join(home, "busy"), "")
			Expect(run(false, true)).To(MatchError(ContainSubstring("no files were restored")))
			Expect(savedContent(data)).To(Equal("live"))
			return
		}
		settings.ApplicationOverrides = []types.CrossPlatformApp{app}
		runCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		err := runRollback(runCtx, app.Name, true, false, true, repo, settings, writerFunc(func(p []byte) (int, error) {
			if cancelled && bytes.Contains(p, []byte("Restored")) {
				cancel()
			}
			return len(p), nil
		}))
		Expect(err).NotTo(HaveOccurred())
		Expect(savedContent(filepath.Join(home, "calls"))).To(Equal("stop live\nenable saved\nstart saved\n"))
	}, Entry("when it stops", false, false), Entry("not when it can't be stopped", true, false), Entry("after Ctrl-C", false, true))

	DescribeTable("finds a catalog app offline", func(name, lookup string) {
		settings.Catalog = &catalog.Result{}
		viper.Set("dry-run", true)
		dir := filepath.Join(bm.backupDir, name+"_20261230_120000")
		write(filepath.Join(dir, "backup_info.txt"), "")
		Expect(rollback(lookup, false, false)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would reinstall " + name))
	}, Entry("lower case", "Redis", "redis"), Entry("upper case", "Redis", "REDIS"), Entry("without a config", "fzf", "fzf"))

	It("lists only timestamped legacy folders, newest first, and previews the selected path", func() {
		for _, name := range []string{"Demo_20261230_100000", "Demo_20261230_120000", "before_add_foo", "Demo_20261230_250000"} {
			write(filepath.Join(bm.backupDir, name, "backup_info.txt"), "")
		}
		list, err := bm.ListBackups()
		Expect(err).NotTo(HaveOccurred())
		Expect(list).To(HaveLen(2))
		Expect(filepath.Base(list[0].BackupPath)).To(Equal("Demo_20261230_120000"))
		write(filepath.Join(list[0].BackupPath, "data", "data"), "new")
		viper.Set("dry-run", true)
		Expect(run(false, true)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would restore " + data))
		Expect(data).NotTo(BeAnExistingFile())
	})

	Context("legacy copies", func() {
		var dir, copyPath string
		BeforeEach(func() {
			dir = filepath.Join(bm.backupDir, "Demo_20261230_120000")
			copyPath = filepath.Join(dir, "config", "app.conf")
			write(filepath.Join(dir, "backup_info.txt"), "Config Files: 1 files\nData Files: 1 files\n")
			write(copyPath, "saved")
			write(filepath.Join(dir, "data", "data", "notes"), "notes")
		})
		It("uses unique declared paths, explains the guess, notes missing shell history and tracks the app", func() {
			app.Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{"bash": "export DEMO=1"}}}
			Expect(run(true, true)).To(Succeed())
			Expect(savedContent(conf)).To(Equal("saved"))
			Expect(savedContent(filepath.Join(data, "notes"))).To(Equal("notes"))
			Expect(out.String()).To(And(ContainSubstring("Original path not recorded"), ContainSubstring(conf), ContainSubstring("did not record shell startup lines")))
			Expect(repo.GetApp(app.Name)).NotTo(BeNil())
		})
		DescribeTable("leaves unplaceable copies alone", func(reason string) {
			switch reason {
			case "no declared path":
				configs()
			case "more than one":
				configs(conf, filepath.Join(home, "extra", "app.conf"))
			case "outside the home":
				configs(filepath.Join(GinkgoT().TempDir(), "app.conf"))
			case "copies: other.conf":
				configs(conf, filepath.Join(home, "extra", "app.conf"), filepath.Join(home, "other.conf"))
				write(filepath.Join(dir, "backup_info.txt"), "Config Files: 3 files\n")
				Expect(os.Remove(copyPath)).To(Succeed())
				copyPath = filepath.Join(dir, "config", "other.conf")
				write(copyPath, "saved")
			case "overwritten":
				write(filepath.Join(dir, "backup_info.txt"), "Config Files: 2 files\n")
			}
			Expect(run(true, true)).To(MatchError(And(ContainSubstring(reason), ContainSubstring(filepath.Dir(copyPath)))))
			Expect(savedContent(copyPath)).To(Equal("saved"))
			Expect(conf).NotTo(BeAnExistingFile())
			Expect(savedContent(filepath.Join(data, "notes"))).To(Equal("notes"))
		}, Entry("unknown", "no declared path"), Entry("ambiguous", "more than one"), Entry("unknown owner", "outside the home"), Entry("missing copies", "overwritten"), Entry("missing copies with one name", "copies: other.conf"))
		It("previews ambiguous paths without guessing or changing the filesystem", func() {
			configs(conf, filepath.Join(home, "other", "app.conf"))
			viper.Set("dry-run", true)
			Expect(run(true, true)).To(HaveOccurred())
			Expect(out.String()).To(And(ContainSubstring(copyPath), ContainSubstring("more than one"), ContainSubstring("Would restore "+filepath.Join(data, "notes"))))
			Expect(data).NotTo(BeAnExistingFile())
		})
	})
	It("reports empty requested kinds and previews modern paths", func() {
		write(data, "notes")
		backup()
		viper.Set("dry-run", true)
		Expect(run(true, true)).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("No configuration files"), ContainSubstring("Would restore "+data)))
	})
})
