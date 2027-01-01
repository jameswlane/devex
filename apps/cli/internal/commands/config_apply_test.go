package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var _ = Describe("Config apply", func() {
	const (
		prior        = "prior"
		bash         = "bash"
		rc           = ".bashrc"
		updateLine   = "Update "
		otherChannel = "other"
		extra        = "extra.cfg"
		changed      = "config_changed"
		edited       = "config_edited"
		missing      = "config_missing"
		unknown      = "config_unknown"
		name         = "Test Editor"
		slug         = "test-editor"
		key          = "installed-app-definition:test editor"
		marker       = "installed-app-lifecycle:test editor"
		source       = "source.txt"
		dest         = "editor.cfg"
		before       = "first copy"
		after        = "second copy"
		apply        = "apply"
		dry          = "--dry-run"
		format       = "--format"
		statusCmd    = "status"
		inventoryCmd = "inventory"
		jsonFmt      = "json"
	)
	var (
		home     string
		repo     *toggleFailSetRepo
		settings config.CrossPlatformSettings
		out      bytes.Buffer
		app      types.CrossPlatformApp
		manager  *undo.UndoManager
	)
	path := func(rel string) string { return filepath.Join(home, rel) }
	write := func(rel, content string) {
		GinkgoHelper()
		Expect(os.WriteFile(path(rel), []byte(content), 0o600)).To(Succeed())
	}
	read := func(rel string) string {
		GinkgoHelper()
		b, e := fs.ReadFile(os.DirFS(home), rel)
		Expect(e).NotTo(HaveOccurred())
		return string(b)
	}
	run := func(args ...string) error {
		out.Reset()
		root := NewRootCmd("test", repo, settings)
		root.SetArgs(args)
		root.SetOut(&out)
		root.SetErr(io.Discard)
		return root.ExecuteContext(context.Background())
	}
	undoLast := func() error { return run("undo", "--force") }
	configure := func(args ...string) error { return run(append([]string{"config", apply}, args...)...) }
	track := func(a types.CrossPlatformApp) {
		GinkgoHelper()
		Expect(repo.SaveApp(a.ToLegacyAppConfig())).To(Succeed())
		data, err := json.Marshal(a)
		Expect(err).NotTo(HaveOccurred())
		id := strings.ToLower(a.Name)
		Expect(repo.Set("installed-app-definition:"+id, string(data))).To(Succeed())
		Expect(repo.Set("installed-app-lifecycle:"+id, "complete")).To(Succeed())
		settings.ApplicationOverrides = append(settings.ApplicationOverrides, a)
	}
	snapshot := func() map[string]any { return snapshotState(home, repo.MockRepository) }
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		repo = &toggleFailSetRepo{MockRepository: mocks.NewMockRepository()}
		settings = config.CrossPlatformSettings{HomeDir: home}
		manager = undo.NewUndoManager(devexpaths.ForHome(home).Config)
		app = types.CrossPlatformApp{Name: name, Category: "Utilities", Description: "sample", Install: []types.InstallOption{{Provider: types.InstallMethodConfig}}, ConfigFiles: []types.ConfigFile{{Source: path(source), Destination: path(dest)}}}
		write(source, before)
		track(app)
		Expect(configfiles.Apply(context.Background(), name, app.ConfigFiles, false, nil).Warnings).To(BeEmpty())
		write(source, after)
	})
	It("previews and applies the same changes without writing on preview or a second pass", func() {
		original := snapshot()
		Expect(configure(slug, dry)).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring(updateLine + path(dest)))
		Expect(snapshot()).To(Equal(original))
		GinkgoT().Setenv("DEVEX_DRY_RUN", "true")
		Expect(configure()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("would update " + name))
		Expect(snapshot()).To(Equal(original))
		GinkgoT().Setenv("DEVEX_DRY_RUN", "")
		Expect(configure()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring(updateLine + path(dest)))
		Expect(read(dest)).To(Equal(after))
		applied := snapshot()
		var previewErr error
		preview := sdktest.CaptureStdout(GinkgoT(), func() { previewErr = run("undo", dry) })
		Expect(previewErr).NotTo(HaveOccurred())
		Expect(preview).To(And(ContainSubstring("Would undo"), ContainSubstring("Put back "+path(dest))))
		Expect(snapshot()).To(Equal(applied))
		Expect(configure(name)).To(Succeed())
		Expect(snapshot()).To(Equal(applied))
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(dest)).To(Equal(before))
		Expect(configure(dry)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(updateLine + path(dest)))
	})
	It("rejects the entire request for an unknown name", func() {
		original := snapshot()
		Expect(configure(slug + ",absent")).To(MatchError(ContainSubstring("devex install absent")))
		Expect(snapshot()).To(Equal(original))
	})
	It("refuses an unfinished installation and skips it in a batch", func() {
		Expect(repo.Set(marker, "incomplete")).To(Succeed())
		Expect(configure(name)).To(MatchError(ContainSubstring("finish")))
		Expect(configure()).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Skipped " + name))
		Expect(read(dest)).To(Equal(before))
	})
	It("refuses a missing definition", func() {
		Expect(repo.Set(key, "")).To(Succeed())
		Expect(configure(name)).To(MatchError(ContainSubstring("saved definition")))
	})
	It("respects organization policy", func() {
		old := security.SystemOrgPolicyPath
		DeferCleanup(func() { security.SystemOrgPolicyPath = old })
		security.SystemOrgPolicyPath = path("policy.yaml")
		write("policy.yaml", "version: \"1\"\napplications:\n  deny: ["+name+"]\n")
		Expect(configure()).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("failed " + name))
		Expect(read(dest)).To(Equal(before))
	})
	It("refuses to change anything when history is unreadable", func() {
		stateDir := devexpaths.ForHome(home).State
		Expect(os.MkdirAll(stateDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(stateDir, undo.UndoHistoryFile), []byte("{"), 0o600)).To(Succeed())
		Expect(configure()).To(MatchError(ContainSubstring("history")))
		Expect(read(dest)).To(Equal(before))
	})
	It("compares records before undo without touching other files", func() {
		Expect(configure()).To(Succeed())
		Expect(configfiles.Forget(name)).To(Succeed())
		Expect(undoLast()).To(MatchError(ContainSubstring("record")))
		Expect(read(dest)).To(Equal(after))
	})
	It("uses a private snapshot owned by the invoking user under sudo", func() {
		if runtime.GOOS == "windows" {
			Skip("sudo requires Unix")
		}
		_, user := sdktest.UnderSudo(GinkgoT(), nil)
		home = user
		var owned []string
		DeferCleanup(homeowner.SetChownForTest(func(file *os.File, _ string, uid, gid int) error {
			Expect(uid).To(Equal(1000))
			Expect(gid).To(Equal(1000))
			owned = append(owned, file.Name())
			return nil
		}))
		settings.HomeDir = home
		settings.ApplicationOverrides[0].ConfigFiles = []types.ConfigFile{{Source: path(source), Destination: path(dest)}}
		write(source, after)
		Expect(configure()).To(Succeed())
		Expect(read(dest)).To(Equal(after))
		Expect(owned).To(ContainElement(ContainSubstring("config-apply")))
		Expect(owned).To(ContainElement(ContainSubstring(undo.UndoHistoryFile)))
		entries, err := os.ReadDir(filepath.Join(devexpaths.ForHome(home).State, "config-apply"))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1))
		info, err := entries[0].Info()
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
		Expect(undoLast()).To(Succeed())
		Expect(path(dest)).NotTo(BeAnExistingFile())
	})
	It("restores the user's displaced original by rename, including timestamps", func() {
		const added = "added.conf"
		write(added, prior)
		info, err := os.Stat(path(added))
		Expect(err).NotTo(HaveOccurred())
		settings.ApplicationOverrides[0].ConfigFiles = append(app.ConfigFiles, types.ConfigFile{Source: path(source), Destination: path(added)})
		Expect(configure()).To(Succeed())
		Expect(read(added)).To(Equal(after))
		backup, err := filepath.Glob(path(added + ".*.devex-bak"))
		Expect(err).NotTo(HaveOccurred())
		Expect(backup).To(HaveLen(1))
		op, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		Expect(op.Metadata).To(HaveLen(1))
		Expect(run("config", "undo", "operation", op.ID, "--force")).To(Succeed(), out.String())
		restored, err := os.Stat(path(added))
		Expect(err).NotTo(HaveOccurred())
		Expect(restored.ModTime()).To(Equal(info.ModTime()))
		Expect(restored.Mode()).To(Equal(info.Mode()))
		Expect(read(added)).To(Equal(prior))
		Expect(backup[0]).NotTo(BeAnExistingFile())
		Expect(configfiles.Cleanup(name, false, nil)).To(Succeed())
		Expect(path(dest)).NotTo(BeAnExistingFile())
		Expect(read(added)).To(Equal(prior))
	})
	It("leaves the original backup from installation available to uninstall", func() {
		Expect(configfiles.Cleanup(name, false, nil)).To(Succeed())
		write(dest, "my original")
		write(source, before)
		Expect(configfiles.Apply(context.Background(), name, app.ConfigFiles, false, nil).Warnings).To(BeEmpty())
		write(source, after)
		Expect(configure()).To(Succeed())
		Expect(undoLast()).To(Succeed())
		Expect(configfiles.Cleanup(name, false, nil)).To(Succeed())
		Expect(read(dest)).To(Equal("my original"))
	})
	It("finishes the other application after an error", func() {
		broken := app
		broken.Name = "Broken"
		broken.ConfigFiles = []types.ConfigFile{{Source: path("absent"), Destination: path("unused")}}
		track(broken)
		Expect(configure()).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("failed Broken"))
		Expect(out.String()).To(ContainSubstring("updated " + name))
		Expect(read(dest)).To(Equal(after))
	})
	It("keeps a dropped application until it is explicitly named", func() {
		const file = "list.yaml"
		write(file, "applications: []\n")
		Expect(repo.Set(inventory.ConfigKey(name), path(file))).To(Succeed())
		Expect(configure("--config", path(file))).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("removed from"))
		Expect(read(dest)).To(Equal(before))
		Expect(configure(slug, "--config", path(file))).To(Succeed(), out.String())
		Expect(read(dest)).To(Equal(after))
	})
	It("uses the installed channel and skips package, shell and copy hooks", func() {
		const forbidden = "must-not-exist"
		oldCheck, oldPrepare := nativeApplicationInstalled, prepareApplicationInstallers
		DeferCleanup(func() { nativeApplicationInstalled, prepareApplicationInstallers = oldCheck, oldPrepare })
		nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { Fail("package query"); return false, nil }
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { Fail("installer initialized"); return nil }
		hooks := types.Hooks{PostInstall: []types.InstallCommand{{Shell: "exit 1"}, {Copy: &types.CopyCommand{Source: path(source), Destination: path(forbidden)}}}}
		settings.ApplicationOverrides[0].Install = []types.InstallOption{{ID: otherChannel, Provider: "script", ConfigFiles: []types.ConfigFile{{Source: path(source), Destination: path(forbidden)}}}, {Provider: types.InstallMethodConfig, Hooks: hooks}}
		viper.Set("channels", map[string]string{name: otherChannel})
		Expect(configure(slug)).To(Succeed(), out.String())
		Expect(path(forbidden)).NotTo(BeAnExistingFile())
		Expect(read(dest)).To(Equal(after))
	})
	It("explains missing channels, missing definitions in the catalog and unsupported hosts", func() {
		settings.ApplicationOverrides[0].Install = []types.InstallOption{{ID: otherChannel, Provider: "script"}}
		Expect(configure(name)).To(MatchError(ContainSubstring("recorded channel")))
		settings.ApplicationOverrides[0].Install = nil
		Expect(configure(name)).To(MatchError(ContainSubstring("platform")))
		settings.ApplicationOverrides = nil
		Expect(configure(name)).To(MatchError(ContainSubstring("not in the current configuration")))
		Expect(read(dest)).To(Equal(before))
	})
	It("keeps the partial update undoable when saving the definition fails", func() {
		settings.ApplicationOverrides[0].ConfigFiles = []types.ConfigFile{{Source: path(source), Destination: path(extra)}}
		repo.failSet = true
		Expect(configure()).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring(regWriteFailedMsg))
		Expect(read(extra)).To(Equal(after))
		repo.failSet = false
		Expect(undoLast()).To(Succeed())
		Expect(path(extra)).NotTo(BeAnExistingFile())
	})
	It("can retry an undo after its last datastore write failed", func() {
		settings.ApplicationOverrides[0].ConfigFiles = []types.ConfigFile{{Source: path(source), Destination: path(extra)}}
		Expect(configure()).To(Succeed())
		repo.failSet = true
		Expect(undoLast()).To(MatchError(ContainSubstring(regWriteFailedMsg)))
		repo.failSet = false
		Expect(undoLast()).To(Succeed())
		Expect(path(extra)).NotTo(BeAnExistingFile())
		Expect(configure(dry)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(extra))
	})
	It("blocks an older undo after a killed apply", func() {
		Expect(configure()).To(Succeed())
		_, err := manager.BeginConfigApply(context.Background(), repo, []undo.ApplyTarget{{Name: name, Paths: []string{path(dest)}}})
		Expect(err).NotTo(HaveOccurred())
		Expect(undoLast()).To(MatchError(ContainSubstring("did not finish")))
		Expect(read(dest)).To(Equal(after))
	})
	DescribeTable("checks every definition before undo", func(uninstalled bool) {
		Expect(configure()).To(Succeed())
		if uninstalled {
			Expect(repo.DeleteApp(name)).To(Succeed())
		} else {
			Expect(repo.Set(key, "later install")).To(Succeed())
		}
		Expect(undoLast()).To(MatchError(ContainSubstring(name)))
		Expect(read(dest)).To(Equal(after))
	}, Entry("after uninstall", true), Entry("after a later install", false))
	It("preserves edits outside the startup block and rejects changes inside", func() {

		write(rc, "# mine\n")
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{Alias: map[string]string{"ed": "myeditor"}, Path: []string{"~/tools"}, ShellInit: map[string]string{bash: "export EDITOR=myeditor"}}}
		Expect(configure()).To(Succeed(), out.String())
		applied := read(rc)
		Expect(applied).To(ContainSubstring("alias ed="))
		Expect(applied).To(ContainSubstring("tools"))
		write(rc, strings.ReplaceAll(applied, "myeditor", "new-editor"))
		Expect(undoLast()).To(MatchError(ContainSubstring(rc)))
		Expect(read(dest)).To(Equal(after))
		write(rc, "# keep\n"+applied)
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(rc)).To(Equal("# keep\n# mine\n"))
	})
	It("fails when a file of an application with a package can't be copied", func() {
		app.Install = []types.InstallOption{{Provider: "brew"}, {Provider: "apt"}, {Provider: "winget"}}
		data, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set(key, string(data))).To(Succeed())
		app.ConfigFiles = append(slices.Clone(app.ConfigFiles), types.ConfigFile{Source: path("absent.txt"), Destination: path("other.cfg")})
		settings.ApplicationOverrides[0] = app
		for _, args := range [][]string{{dry}, nil} {
			Expect(configure(args...)).To(MatchError(ContainSubstring("1 application(s)")), out.String())
			Expect(out.String()).To(ContainSubstring("absent.txt"))
			Expect(out.String()).To(ContainSubstring("0 updated, 1 failed"))
		}
		Expect(read(dest)).To(Equal(after), "the other file is applied")
		Expect(undoLast()).To(Succeed())
		Expect(read(dest)).To(Equal(before))
	})
	DescribeTable("can undo an apply that first finished an interrupted copy", func(written bool) {
		const fresh, mine = "fresh.cfg", "my own"
		backup := path(fresh + ".20270101T000000.000000000.devex-bak")
		Expect(os.WriteFile(backup, []byte(mine), 0o600)).To(Succeed())
		expected := mine
		if written {
			write(fresh, before)
			expected = before
		}
		record, err := configfiles.ReadResult(name)
		Expect(err).NotTo(HaveOccurred())
		pending := record.Files[0]
		pending.Destination, pending.Backup = path(fresh), backup
		record.Pending = &pending
		Expect(records.Save(home, records.Dir(home, "config-files"), name, record)).To(Succeed())
		settings.ApplicationOverrides[0].ConfigFiles = append(slices.Clone(app.ConfigFiles), types.ConfigFile{Source: path(source), Destination: path(fresh)})
		Expect(configure()).To(Succeed(), out.String())
		Expect(read(fresh)).To(Equal(after))
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(fresh)).To(Equal(expected))
		Expect(read(dest)).To(Equal(before))
		record, err = configfiles.ReadResult(name)
		Expect(err).NotTo(HaveOccurred())
		Expect(record.Pending).To(BeNil())
	}, Entry("that only moved the original away", false), Entry("that had written the copy", true))
	DescribeTable("can undo an apply in which two applications wrote the same file", func(original string) {
		const other, shared = "Other", "shared.cfg"
		second := app
		second.Name, second.ConfigFiles = other, nil
		track(second)
		write("other.txt", "from the other")
		if original != "" {
			write(shared, original)
		}
		settings.ApplicationOverrides[0].ConfigFiles = append(slices.Clone(app.ConfigFiles), types.ConfigFile{Source: path(source), Destination: path(shared)})
		settings.ApplicationOverrides[1].ConfigFiles = []types.ConfigFile{{Source: path("other.txt"), Destination: path(shared)}}
		Expect(configure()).To(Succeed(), out.String())
		Expect(read(shared)).To(BeElementOf(after, "from the other"))
		Expect(undoLast()).To(Succeed(), out.String())
		if original == "" {
			Expect(path(shared)).NotTo(BeAnExistingFile())
		} else {
			Expect(read(shared)).To(Equal(original))
		}
		Expect(filepath.Glob(path(shared+".*"))).To(BeEmpty(), "no copy of the other application stays behind")
		Expect(read(dest)).To(Equal(before))
	}, Entry("that did not exist", ""), Entry("that the user had", "my own"))
	It("undoes two applies, the later one first", func() {
		Expect(configure()).To(Succeed())
		write(source, "third copy")
		Expect(configure()).To(Succeed())
		history, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		var listErr error
		list := sdktest.CaptureStdout(GinkgoT(), func() { listErr = run("undo", "--list", format, jsonFmt) })
		Expect(listErr).NotTo(HaveOccurred())
		var listed []undo.UndoOperation
		Expect(json.Unmarshal([]byte(list), &listed)).To(Succeed(), list)
		Expect(listed).To(HaveLen(2))
		Expect(list).NotTo(ContainSubstring(after))
		for _, op := range listed {
			if op.ID != history.ID {
				Expect(run("undo", op.ID, "--force")).To(MatchError(ContainSubstring("changed since")))
			}
		}
		Expect(undoLast()).To(Succeed())
		Expect(read(dest)).To(Equal(after))
		Expect(undoLast()).To(Succeed())
		Expect(read(dest)).To(Equal(before))
	})
	It("changes no file in undo when the datastore can't be written", func() {
		settings.ApplicationOverrides[0].ConfigFiles = append(slices.Clone(app.ConfigFiles), types.ConfigFile{Source: path(source), Destination: path(extra)})
		Expect(configure()).To(Succeed())
		repo.failSet = true
		Expect(undoLast()).NotTo(Succeed())
		Expect(read(extra)).To(Equal(after))
		Expect(read(dest)).To(Equal(after))
		repo.failSet = false
		Expect(undoLast()).To(Succeed())
		Expect(path(extra)).NotTo(BeAnExistingFile())
	})
	It("doesn't claim updates when the undo entry can't be saved", func() {
		stateDir := devexpaths.ForHome(home).State
		Expect(os.MkdirAll(stateDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(stateDir, undo.UndoHistoryFile), []byte("{"), 0o600)).To(Succeed())
		Expect(configure()).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(out.String()).To(BeEmpty())
	})
	It("names every application it can't update before it changes any", func() {
		Expect(configure("absent-one", slug, "absent-two")).To(MatchError(And(ContainSubstring("absent-one"), ContainSubstring("absent-two"))))
		Expect(read(dest)).To(Equal(before))
	})
	It("fails a package application with a missing source in the audit log, and under a denying policy", func() {
		app.Install = []types.InstallOption{{Provider: "brew"}, {Provider: "apt"}, {Provider: "winget"}}
		data, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set(key, string(data))).To(Succeed())
		app.ConfigFiles = append(slices.Clone(app.ConfigFiles), types.ConfigFile{Source: path("absent.txt"), Destination: path("other.cfg")})
		settings.ApplicationOverrides[0] = app
		dbPath := path("audit.db")
		viper.Set(state.DBPathConfigKey, dbPath)
		Expect(configure()).NotTo(Succeed())
		db, err := state.OpenBoltStore(dbPath, 0o600)
		Expect(err).NotTo(HaveOccurred())
		events, err := db.ListAudit(state.AuditFilter{Event: "result"})
		Expect(db.Close()).To(Succeed())
		Expect(err).NotTo(HaveOccurred())
		Expect(events).NotTo(BeEmpty())
		for _, event := range events {
			if event.StepID == "application" {
				Expect(string(event.Status)).To(Equal("failed"))
			}
		}

		old := security.SystemOrgPolicyPath
		DeferCleanup(func() { security.SystemOrgPolicyPath = old })
		security.SystemOrgPolicyPath = path("policy.yaml")
		write("policy.yaml", "version: \"1\"\napplications:\n  deny: ["+name+"]\n")
		Expect(configure()).NotTo(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("0 updated, 1 failed"))
	})
	It("counts a finished interrupted copy as an update, and names it when the apply stops there", func() {
		interrupt := func() {
			GinkgoHelper()
			backup := path(dest + ".20270101T000000.000000000.devex-bak")
			Expect(os.Rename(path(dest), backup)).To(Succeed())
			record, err := configfiles.ReadResult(name)
			Expect(err).NotTo(HaveOccurred())
			pending := record.Files[0]
			pending.Backup = backup
			record.Pending = &pending
			Expect(records.Save(home, records.Dir(home, "config-files"), name, record)).To(Succeed())
		}
		write(source, before)
		interrupt()
		Expect(configure(dry)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("1 updated, 0 failed"))
		Expect(configure()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("1 updated, 0 failed"))
		Expect(read(dest)).To(Equal(before))

		interrupt()
		stateDir := devexpaths.ForHome(home).State
		Expect(os.WriteFile(filepath.Join(stateDir, undo.UndoHistoryFile), []byte("{"), 0o600)).To(Succeed())
		Expect(configure()).To(MatchError(And(
			ContainSubstring("only finished the interrupted copy of "+name),
			Not(ContainSubstring("nothing was changed")))))
	})
	It("finds drift when status is filtered by a category that the datastore doesn't keep", func() {
		legacy := app.ToLegacyAppConfig()
		legacy.Category = ""
		Expect(repo.DeleteApp(name)).To(Succeed())
		Expect(repo.SaveApp(legacy)).To(Succeed())
		for category, found := range map[string]int{app.Category: 1, otherChannel: 0} {
			results, err := agentapi.Status(context.Background(), settings, repo, agentapi.StatusRequest{Category: category}, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(found), category)
			for _, result := range results {
				Expect(result.ConfigDrift).To(ContainElement(HaveField("Kind", changed)))
			}
		}
	})
	It("keeps a file error in inventory next to a missing definition", func() {
		Expect(repo.Set(key, "")).To(Succeed())
		Expect(run(inventoryCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(unknown))
		saved, err := filepath.Glob(filepath.Join(devexpaths.ForHome(home).State, "config-files", "*.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(HaveLen(1))
		Expect(os.WriteFile(saved[0], []byte("{"), 0o600)).To(Succeed())
		Expect(run(inventoryCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(unknown))
	})
	It("restores a startup file that links to a copied file only once", func() {
		const shared = "myrc.cfg"
		original := "export OLD=1\n# >>> devex >>>\nexport OLD=1\n# <<< devex <<<\n"
		write(shared, original)
		Expect(testhelper.Symlink(path(shared), path(rc))).To(Succeed())
		settings.ApplicationOverrides[0].ConfigFiles = append(slices.Clone(app.ConfigFiles), types.ConfigFile{Source: path(source), Destination: path(shared)})
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{bash: "export EDITOR=linked"}}}
		Expect(configure()).To(Succeed(), out.String())
		Expect(read(shared)).To(ContainSubstring(after))
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(shared)).To(Equal(original))
		Expect(filepath.Glob(path(shared+".*.devex-bak"))).To(BeEmpty(), "the copy moved its backup back")
		Expect(filepath.Glob(path(shared+".devex-bak-*"))).To(HaveLen(1), "a startup file keeps its first backup")
	})
	It("doesn't miss startup lines of a shell that is not in use", func() {
		lines := shellrc.Actions{Init: map[string][]string{}}
		for shell, line := range map[string]string{bash: "export USED=1", "zsh": "export USED=1", "fish": "set -gx USED 1"} {
			lines.Init[shell] = []string{line}
		}
		Expect(shellrc.InstallHook(context.Background(), name, types.InstallCommand{ShellInit: map[string]string{bash: "export USED=1"}})).To(Succeed())
		Expect(shellrc.Register(name, lines)).To(Succeed())
		app.Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{bash: "export USED=1"}}}
		data, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set(key, string(data))).To(Succeed())
		settings.ApplicationOverrides[0] = app
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(missing))
		Expect(os.Remove(path(rc))).To(Succeed())
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(missing))
		Expect(out.String()).NotTo(ContainSubstring(".zshrc"))
		GinkgoT().Setenv("SHELL", "/bin/sh")
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(rc), "an unknown shell hides no missing line")
	})
	It("still compares the files of an application that left the configuration", func() {
		settings.ApplicationOverrides = nil
		Expect(os.Remove(path(dest))).To(Succeed())
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(missing))
	})
	It("follows a startup file linked outside home and restores only its block", func() {
		linked := filepath.Join(GinkgoT().TempDir(), "bashrc")
		Expect(os.WriteFile(linked, []byte("# private line\n"), 0o600)).To(Succeed())
		if err := os.Symlink(linked, path(rc)); err != nil {
			Skip("symbolic links are unavailable: " + err.Error())
		}
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{bash: "export EDITOR=linked"}}}
		Expect(configure()).To(Succeed(), out.String())
		content, err := os.ReadFile(linked)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(ContainSubstring("EDITOR=linked"))
		saved, err := filepath.Glob(filepath.Join(devexpaths.ForHome(home).State, "config-apply", "*.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(HaveLen(1))
		kept, err := os.ReadFile(saved[0])
		Expect(err).NotTo(HaveOccurred())
		var snapshot struct{ Files map[string]any }
		Expect(json.Unmarshal(kept, &snapshot)).To(Succeed())
		Expect(snapshot.Files).To(HaveLen(1), "only the copy is stored whole")
		Expect(undoLast()).To(Succeed(), out.String())
		content, err = os.ReadFile(linked)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("# private line\n"))
		Expect(os.Readlink(path(rc))).To(Equal(linked))
	})
	It("removes a startup file it created", func() {
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{bash: "export EDITOR=new"}}}
		Expect(path(rc)).NotTo(BeAnExistingFile())
		Expect(configure()).To(Succeed(), out.String())
		Expect(read(rc)).To(ContainSubstring("EDITOR=new"))
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(path(rc)).NotTo(BeAnExistingFile())
	})
	Describe("for PowerShell", func() {
		const (
			own     = "# own line\r\n"
			line    = "$env:EDITOR_MODE = 'one'"
			newer   = "$env:EDITOR_MODE = 'two'"
			alias   = "ll"
			psLabel = "PowerShell 7"
		)
		var editions []powershell.Edition
		var queryErr error
		profile := func(folder string) string { return filepath.Join(home, folder, shellrc.ProfileName) }
		content := func(file string) string {
			GinkgoHelper()
			data, err := os.ReadFile(file)
			Expect(err).NotTo(HaveOccurred())
			return string(data)
		}
		declare := func(entry, value string) {
			settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{shellrc.PowerShell: entry}, Alias: map[string]string{alias: value}, Path: []string{"~/tools/editor"}}}
		}
		BeforeEach(func() {
			DeferCleanup(shellrc.PinWindowsForTesting(true))
			GinkgoT().Setenv("SHELL", "")
			queryErr = nil
			editions = []powershell.Edition{{Name: psLabel, Core: true, Profile: profile("Core")}, {Name: "Windows PowerShell 5.1", Profile: profile("Desktop")}}
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) { return editions, queryErr }))
			Expect(os.MkdirAll(filepath.Dir(editions[0].Profile), 0o700)).To(Succeed())
			Expect(os.WriteFile(editions[0].Profile, []byte(own), 0o600)).To(Succeed())
			declare(line, "Get-ChildItem")
		})
		It("writes, updates and undoes the lines in both profiles", func() {
			original := snapshot()
			Expect(configure(dry)).To(Succeed(), out.String())
			for _, e := range editions {
				Expect(out.String()).To(ContainSubstring(e.Profile))
			}
			Expect(snapshot()).To(Equal(original))

			Expect(configure()).To(Succeed(), out.String())
			first := content(editions[0].Profile)
			Expect(first).To(HavePrefix(own))
			for _, e := range editions {
				Expect(content(e.Profile)).To(And(ContainSubstring(line), ContainSubstring("Get-ChildItem"), ContainSubstring(`tools\editor`)))
			}
			declare(newer, "Get-Item")
			Expect(configure()).To(Succeed(), out.String())
			for _, e := range editions {
				Expect(content(e.Profile)).To(And(ContainSubstring(newer), ContainSubstring("Get-Item"), Not(ContainSubstring(line)), Not(ContainSubstring("Get-ChildItem"))))
			}
			var previewErr error
			preview := sdktest.CaptureStdout(GinkgoT(), func() { previewErr = run("undo", dry) })
			Expect(previewErr).NotTo(HaveOccurred())
			for _, e := range editions {
				Expect(preview).To(ContainSubstring("Put back the DevEx block in " + e.Profile))
			}
			Expect(undoLast()).To(Succeed(), out.String())
			for _, e := range editions {
				Expect(content(e.Profile)).To(And(ContainSubstring(line), Not(ContainSubstring(newer))))
			}
			Expect(content(editions[0].Profile)).To(Equal(first))
			Expect(undoLast()).To(Succeed(), out.String())
			Expect(content(editions[0].Profile)).To(Equal(own))
			Expect(editions[1].Profile).NotTo(BeAnExistingFile())
		})
		It("undoes a line that a run from bash took out of both profiles", func() {
			Expect(configure()).To(Succeed(), out.String())
			GinkgoT().Setenv("SHELL", "/bin/bash")
			settings.ApplicationOverrides[0].Hooks.PostInstall = nil
			Expect(configure()).To(Succeed(), out.String())
			for _, e := range editions {
				Expect(content(e.Profile)).NotTo(ContainSubstring(line))
			}
			Expect(undoLast()).To(Succeed(), out.String())
			for _, e := range editions {
				Expect(content(e.Profile)).To(ContainSubstring(line))
			}
		})
		It("undoes the lines in the old profiles after the Documents folder moved", func() {
			Expect(configure()).To(Succeed(), out.String())
			old := editions[0].Profile
			editions = []powershell.Edition{{Name: psLabel, Core: true, Profile: profile("OneDrive")}}
			Expect(undoLast()).To(Succeed(), out.String())
			Expect(content(old)).To(Equal(own))
			Expect(profile("OneDrive")).NotTo(BeAnExistingFile())
		})
		It("reports lines that are gone or edited in one profile", func() {
			Expect(configure()).To(Succeed(), out.String())
			Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
			Expect(out.String()).NotTo(Or(ContainSubstring(missing), ContainSubstring(edited), ContainSubstring(unknown)))
			desktop := editions[1].Profile
			without := strings.ReplaceAll(strings.ReplaceAll(content(desktop), line, "$env:OTHER = 'x'"), "Get-ChildItem", "Get-Process")
			Expect(os.WriteFile(desktop, []byte(without), 0o600)).To(Succeed())
			Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring(missing), ContainSubstring(edited)))
			quoted, err := json.Marshal(editions[0].Profile)
			Expect(err).NotTo(HaveOccurred())
			Expect(out.String()).NotTo(Or(ContainSubstring(string(quoted)), ContainSubstring("PATH ~/tools/editor")))
			for _, e := range editions {
				Expect(os.WriteFile(e.Profile, []byte(own), 0o600)).To(Succeed())
			}
			Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
			Expect(strings.Count(out.String(), "PATH ~/tools/editor")).To(Equal(len(editions)))
			queryErr = io.ErrUnexpectedEOF
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) { return nil, queryErr }))
			Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring(unknown), ContainSubstring(queryErr.Error()), Not(ContainSubstring("PATH ~/tools/editor"))))
		})
		It("changes nothing and fails when a profile is blocked", func() {
			editions[1].Blocked = "the Restricted execution policy blocks profiles"
			original := snapshot()
			Expect(configure()).NotTo(Succeed())
			Expect(out.String()).To(And(ContainSubstring("Restricted execution policy"), ContainSubstring("1 failed")))
			Expect(snapshot()).To(Equal(original))
		})
		It("undoes nothing while PowerShell doesn't answer", func() {
			Expect(configure()).To(Succeed(), out.String())
			applied := content(editions[0].Profile)
			restore := powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) { return nil, io.ErrUnexpectedEOF })
			Expect(undoLast()).To(MatchError(ContainSubstring("find PowerShell profiles")))
			restore()
			Expect(content(editions[0].Profile)).To(Equal(applied))
			Expect(undoLast()).To(Succeed(), out.String())
			Expect(content(editions[0].Profile)).To(Equal(own))
		})
		It("records nothing and changes nothing when the profiles can't be saved for undo", func() {
			Expect(configure()).To(Succeed(), out.String())
			DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) { return nil, io.ErrUnexpectedEOF }))
			applied := snapshot()
			_, err := manager.BeginConfigApply(context.Background(), repo, []undo.ApplyTarget{{Name: name, Shell: true}})
			Expect(err).To(MatchError(ContainSubstring("snapshot PowerShell profiles")))
			Expect(snapshot()).To(Equal(applied))
		})
	})
	It("leaves no undo entry or snapshot when nothing changed after all", func() {
		finish, err := manager.BeginConfigApply(context.Background(), repo, []undo.ApplyTarget{{Name: name, Paths: []string{path(dest)}, Shell: true}})
		Expect(err).NotTo(HaveOccurred())
		Expect(finish()).To(Succeed())
		op, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		Expect(op).To(BeNil())
		saved, err := filepath.Glob(filepath.Join(devexpaths.ForHome(home).State, "config-apply", "*.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(BeEmpty())
	})
	It("keeps inventory working when the applications list is invalid, and fails its check", func() {
		config := path("broken.yaml")
		write("broken.yaml", "applications:\n  - no-such-application\n")
		Expect(run(inventoryCmd, format, jsonFmt, "--config", config)).To(Succeed())
		var result inventory.Inventory
		Expect(json.Unmarshal(out.Bytes(), &result)).To(Succeed())
		Expect(result.Items).To(HaveLen(1))
		Expect(run(inventoryCmd, "--check", "--config", config)).To(MatchError(And(ContainSubstring("compare configuration"), ContainSubstring("no-such-application"))))
	})
	It("restores both owners when a startup line changes hands", func() {
		const shared = "export SHARED_EXAMPLE=1"
		const other = "Other"
		hook := types.InstallCommand{ShellInit: map[string]string{bash: shared}}
		app.Hooks.PostInstall = []types.InstallCommand{hook}
		data, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set(key, string(data))).To(Succeed())
		Expect(shellrc.InstallHook(context.Background(), name, hook)).To(Succeed())
		Expect(shellrc.Register(name, shellrc.Actions{})).To(Succeed())
		app.Name = other
		app.ConfigFiles = nil
		track(app)
		original := read(rc)
		Expect(configure(slug)).To(Succeed(), out.String())
		lines, err := shellrc.Current(other)
		Expect(err).NotTo(HaveOccurred())
		Expect(lines.Init[bash]).To(ContainElement(shared))
		Expect(undoLast()).To(Succeed())
		lines, err = shellrc.Current(other)
		Expect(err).NotTo(HaveOccurred())
		Expect(lines.Empty()).To(BeTrue())
		lines, err = shellrc.Current(name)
		Expect(err).NotTo(HaveOccurred())
		Expect(lines.Init[bash]).To(ContainElement(shared))
		Expect(read(rc)).To(Equal(original))
	})
	It("undoes a user unit update with its enabled and running state", func() {
		fake := testhelper.FakeSystemctl(GinkgoT())
		const unit = "editor.service"
		const definition = "[Service]\nExecStart=/bin/sleep 1\n[Install]\nWantedBy=default.target\n"
		write(unit, definition)
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{SystemdUser: &types.SystemdUserUnit{Unit: unit, Source: path(unit)}}}
		Expect(configure()).To(Succeed(), out.String())
		Expect(fake.State(unit)).To(Equal("enabled active"))
		installed := filepath.Join(".config", "systemd", "user", unit)
		write(installed, definition+"# edited\n")
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(edited))
		write(installed, definition)
		write(unit, strings.ReplaceAll(definition, "sleep 1", "sleep 2"))
		fake.Calls()
		Expect(configure(dry)).To(Succeed())
		Expect(fake.Calls()).To(BeEmpty())
		Expect(configure()).To(Succeed())
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(".config/systemd/user/" + unit)).To(Equal(definition))
		info, err := os.Stat(path(installed))
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o644)), "systemd's own mode, not that of a private copy")
		Expect(fake.State(unit)).To(Equal("enabled active"))
	})
	It("undoes a unit file while no user systemd runs, and leaves the unit enabled", func() {
		fake := testhelper.FakeSystemctl(GinkgoT())
		const unit = "offline.service"
		const definition = "[Service]\nExecStart=/bin/sleep 1\n[Install]\nWantedBy=default.target\n"
		installed := ".config/systemd/user/" + unit
		off := false
		write(unit, definition)
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{SystemdUser: &types.SystemdUserUnit{Unit: unit, Source: path(unit), Now: &off}}}
		Expect(configure()).To(Succeed(), out.String())
		write(unit, strings.ReplaceAll(definition, "sleep 1", "sleep 2"))
		Expect(configure()).To(Succeed(), out.String())
		Expect(read(installed)).To(ContainSubstring("sleep 2"))
		Expect(fake.State(unit)).To(Equal("enabled"))
		fake.Set(GinkgoT(), "off", "")
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring("config_drift"), "nothing differs, also where no user systemd runs")
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(installed)).To(Equal(definition))
		Expect(fake.State(unit)).To(Equal("enabled"))
	})
	It("says that user systemd is missing when undo can't compare a running unit", func() {
		fake := testhelper.FakeSystemctl(GinkgoT())
		const unit = "running.service"
		write(unit, "[Service]\nExecStart=/bin/sleep 1\n[Install]\nWantedBy=default.target\n")
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{SystemdUser: &types.SystemdUserUnit{Unit: unit, Source: path(unit)}}}
		Expect(configure()).To(Succeed(), out.String())
		fake.Set(GinkgoT(), "off", "")
		Expect(undoLast()).To(MatchError(And(ContainSubstring("nothing was undone"), ContainSubstring("user systemd"), Not(ContainSubstring("changed since")))))
		Expect(read(dest)).To(Equal(after))
	})
	It("writes audit events without a resumable run", func() {
		dbPath := path("audit.db")
		viper.Set(state.DBPathConfigKey, dbPath)
		Expect(configure()).To(Succeed())
		db, err := state.OpenBoltStore(dbPath, 0o600)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		events, err := db.ListAudit(state.AuditFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(events).NotTo(BeEmpty())
		runs, err := db.ListRuns(context.Background(), state.RunFilter{})
		Expect(err).NotTo(HaveOccurred())
		Expect(runs).To(BeEmpty())
	})
	mcpDrift := func() []status.ConfigDrift {
		GinkgoHelper()
		ctx := context.Background()
		server := mcpserver.New(mcpserver.Options{Version: "test", Settings: settings, Repo: repo})
		a, b := mcp.NewInMemoryTransports()
		srv, err := server.Connect(ctx, a, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(srv.Close)
		client := mcp.NewClient(&mcp.Implementation{Name: "drift-test", Version: "0"}, nil)
		session, err := client.Connect(ctx, b, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(session.Close)
		result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "get_status", Arguments: map[string]any{}})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.IsError).To(BeFalse(), "%v", result.Content)
		data, err := json.Marshal(result.StructuredContent)
		Expect(err).NotTo(HaveOccurred())
		var response mcpserver.StatusOutput
		Expect(json.Unmarshal(data, &response)).To(Succeed())
		Expect(response.Apps).To(HaveLen(1))
		return response.Apps[0].ConfigDrift
	}
	DescribeTable("shares configuration drift across status, inventory and MCP", func(kind string) {
		switch kind {
		case edited:
			write(dest, "changed by hand")
		case missing:
			Expect(os.Remove(path(dest))).To(Succeed())
		case unknown:
			Expect(os.Remove(path(source))).To(Succeed())
		}
		original := snapshot()
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed(), out.String())
		var results []status.AppStatus
		Expect(json.Unmarshal(out.Bytes(), &results)).To(Succeed())
		Expect(results).To(HaveLen(1))
		findings := results[0].ConfigDrift
		Expect(findings).To(HaveLen(1), out.String())
		d := findings[0]
		Expect(d.Kind).To(Equal(kind))
		Expect(d.Path).To(Equal(path(dest)))
		if kind == changed {
			Expect(d.Detail).To(ContainSubstring("devex config apply"))
		}
		if kind == missing {
			Expect(results[0].Issues).To(HaveLen(1))
			Expect(results[0].Issues[0]).NotTo(ContainSubstring("until its source changes"))
		} else {
			Expect(results[0].Status).To(Equal("healthy"))
		}
		Expect(run(statusCmd, format, "yaml")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("config_drift:"))
		var statusErr error
		table := sdktest.CaptureStdout(GinkgoT(), func() { statusErr = run(statusCmd) })
		Expect(statusErr).NotTo(HaveOccurred())
		Expect(table).To(ContainSubstring(d.Detail))
		Expect(run(inventoryCmd, format, jsonFmt, "--check")).To(HaveOccurred())
		var inv inventory.Inventory
		Expect(json.Unmarshal(out.Bytes(), &inv)).To(Succeed())
		Expect(inv.Drift).To(ContainElement(inventory.Drift{App: name, Kind: kind, Detail: d.Detail}))
		Expect(run(inventoryCmd)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Drift: " + name + " " + kind + ": " + d.Detail))
		Expect(mcpDrift()).To(Equal(findings))
		if kind == edited || kind == missing {
			Expect(configure()).To(Succeed())
		}
		Expect(snapshot()).To(Equal(original))
	}, Entry("source changed", changed), Entry("copy edited", edited), Entry("copy deleted", missing), Entry("source missing", unknown))
	It("does not report a newer copy identical to the source", func() {
		write(dest, after)
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring("config_drift"))
	})
	It("identifies the other owner when another application supplied the current copy", func() {
		another := app
		another.Name = "Second"
		track(another)
		Expect(configfiles.Apply(context.Background(), another.Name, app.ConfigFiles, false, nil).Warnings).To(BeEmpty())
		write(source, "third version")
		Expect(run(statusCmd, "--app", slug, format, jsonFmt)).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("copy installed by Second"))
		Expect(out.String()).NotTo(ContainSubstring("was edited"))
	})
	It("detects edited aliases and missing startup lines without exposing their values", func() {

		hook := types.InstallCommand{Alias: map[string]string{"ed": "editor"}, ShellInit: map[string]string{bash: "export EDITOR=editor"}, Path: []string{"~/bin-test"}}
		Expect(shellrc.InstallHook(context.Background(), name, hook)).To(Succeed())
		text := strings.ReplaceAll(read(rc), "alias ed='editor'", "alias ed='hidden-value'")
		write(rc, strings.ReplaceAll(text, "export EDITOR=editor", ""))
		write(source, before)
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(edited))
		Expect(out.String()).To(ContainSubstring(missing))
		Expect(out.String()).NotTo(ContainSubstring("hidden-value"))
		Expect(os.Remove(path(rc))).To(Succeed())
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("PATH ~/bin-test"))
	})
	It("reports drift even if the tracked package cannot be probed", func() {
		another := app
		another.Name = "Unavailable"
		another.Install = []types.InstallOption{{Provider: "unknown-check"}}
		another.ConfigFiles = []types.ConfigFile{{Source: path(source), Destination: path(extra)}}
		track(another)
		results, _ := agentapi.Status(context.Background(), settings, repo, agentapi.StatusRequest{Names: []string{another.Name}}, func(context.Context, types.AppConfig) (bool, error) { return false, os.ErrPermission })
		Expect(results).To(HaveLen(1))
		Expect(results[0].Status).To(Equal("error"))
		Expect(results[0].ConfigDrift).To(HaveLen(1))
	})
	It("does not report drift on a fresh install of the embedded catalog", func() {
		bundled, err := config.BundledApplications()
		Expect(err).NotTo(HaveOccurred())
		Expect(bundled).NotTo(BeEmpty())
		for _, goos := range []string{"linux", "darwin", "windows"} {
			restoreOS := types.PinCatalogOSForTesting(goos)
			restorePlatform := types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: goos, Distribution: "ubuntu", Version: "24.04"})
			DeferCleanup(restoreOS)
			DeferCleanup(restorePlatform)
			repo = &toggleFailSetRepo{MockRepository: mocks.NewMockRepository()}
			settings.ApplicationOverrides = nil
			for _, entry := range bundled {
				// The units of an app are recorded only when it is installed.
				hooks := entry.SelectedOption().Hooks
				if entry.IsSupported() && len(systemduser.Units(slices.Concat(hooks.PreInstall, hooks.PostInstall))) == 0 {
					track(entry)
				}
			}
			tracked, err := repo.ListApps()
			Expect(err).NotTo(HaveOccurred())
			Expect(tracked).NotTo(BeEmpty(), goos)
			findings := agentapi.ConfigDrift(context.Background(), settings, repo, tracked)
			for appName, drift := range findings {
				Expect(drift).To(BeEmpty(), "%s %s", goos, appName)
			}
		}
	})
	It("guards a later installation even with the same definition", func() {
		Expect(configure()).To(Succeed())
		Expect(repo.Set(inventory.ReceiptKey(name), `{"version":"newer","manager":"config"}`)).To(Succeed())
		Expect(undoLast()).To(MatchError(ContainSubstring("installation")))
		Expect(read(dest)).To(Equal(after))
	})
	It("redacts startup lines in drift and preview", func() {
		settings.ApplicationOverrides[0].Hooks.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{bash: "export EXAMPLE_PASSWORD=unpublished-value"}}}
		Expect(configure(dry)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring("unpublished-value"))
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("REDACTED"))
		Expect(out.String()).NotTo(ContainSubstring("unpublished-value"))
	})
	It("follows the saved choice for a file that two applications write", func() {
		const other, own = "Other App", "own.cfg"
		write("other.txt", "other copy")
		second := app
		second.Name = other
		second.ConfigFiles = []types.ConfigFile{{Source: path("other.txt"), Destination: path(dest)}}
		track(second)
		Expect(configfiles.Apply(context.Background(), other, second.ConfigFiles, false, nil).Warnings).To(BeEmpty())
		Expect(os.Remove(path(dest))).To(Succeed())
		Expect(configfiles.Forget(name)).To(Succeed())
		Expect(configure(name)).To(Succeed(), out.String())
		Expect(read(dest)).To(Equal(after))
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("contains the copy installed by " + name))

		choose := func(keep string) {
			viper.Set("conflict_choices", []any{map[string]any{"file": path(dest), "keep": keep}})
		}
		choose(name)
		unchanged := snapshot()
		for _, command := range []string{statusCmd, inventoryCmd} {
			Expect(run(command, format, jsonFmt)).To(Succeed())
			Expect(out.String()).NotTo(Or(ContainSubstring(edited), ContainSubstring(changed), ContainSubstring(unknown)), command)
		}
		Expect(snapshot()).To(Equal(unchanged))
		Expect(configure(other)).To(Succeed(), out.String())
		Expect(out.String()).To(And(ContainSubstring("Left out Other App's copy of "+path(dest)), ContainSubstring("0 updated, 0 failed, 1 skipped")))
		Expect(snapshot()).To(Equal(unchanged))

		By("applying the rest of an application whose shared copy is left out")
		settings.ApplicationOverrides[1].ConfigFiles = append(slices.Clone(second.ConfigFiles), types.ConfigFile{Source: path("other.txt"), Destination: path(own)})
		Expect(configure()).To(Succeed(), out.String())
		Expect(read(own)).To(Equal("other copy"))
		Expect(read(dest)).To(Equal(after))
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).NotTo(Or(ContainSubstring(edited), ContainSubstring(changed)))

		By("still comparing a file that the chosen application doesn't have")
		choose("Nobody")
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("contains the copy installed by " + name))
	})
	It("records what another command changed while it waited for the lock", func() {
		hooks := []types.InstallCommand{{ShellInit: map[string]string{bash: "export EDITOR=waited"}}}
		settings.ApplicationOverrides[0].Hooks.PostInstall = hooks
		Expect(configure()).To(Succeed(), out.String())
		saved, err := repo.Get(key)
		Expect(err).NotTo(HaveOccurred())
		write(source, "third copy")

		release, err := manager.LockConfiguration()
		Expect(err).NotTo(HaveOccurred())
		done := make(chan error, 1)
		go func() {
			defer GinkgoRecover()
			done <- configure()
		}()
		Consistently(done, "1s").ShouldNot(Receive(), "it waits for the other command")
		// What undoing the earlier apply leaves behind.
		Expect(os.Remove(path(rc))).To(Succeed())
		Expect(shellrc.Forget(name)).To(Succeed())
		Expect(repo.Set(key, strings.ReplaceAll(saved, "export EDITOR=waited", ""))).To(Succeed())
		release()
		Eventually(done, "30s").Should(Receive(BeNil()))
		Expect(read(rc)).To(ContainSubstring("EDITOR=waited"))
		Expect(undoLast()).To(Succeed(), out.String())
		Expect(read(dest)).To(Equal(after))
		Expect(path(rc)).NotTo(BeAnExistingFile())
	})
	It("says that it couldn't compare when the saved choices can't be read", func() {
		viper.Set("conflict_choices", "broken")
		tracked, err := repo.ListApps()
		Expect(err).NotTo(HaveOccurred())
		findings := agentapi.ConfigDrift(context.Background(), settings, repo, tracked)
		Expect(findings[name]).To(ConsistOf(And(HaveField("Kind", unknown), HaveField("Detail", ContainSubstring("conflict_choices")))))
	})
	It("still compares a copy whose mapping left the configuration", func() {
		app.ConfigFiles = nil
		app.Hooks.PostInstall = []types.InstallCommand{{Shell: "true"}}
		settings.ApplicationOverrides[0] = app
		// A reinstall saves the new definition and leaves the copy.
		data, err := json.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		Expect(repo.Set(key, string(data))).To(Succeed())
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring("config_drift"))
		write(dest, "mine")
		Expect(run(statusCmd, format, jsonFmt)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(edited))
	})
	It("refuses undo after an edit, even with force", func() {
		Expect(configure()).To(Succeed())
		op, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		Expect(op).NotTo(BeNil())
		write(dest, "mine")
		_, err = manager.Preview(op.ID)
		Expect(err).To(MatchError(ContainSubstring(dest)))
		_, err = manager.UndoOperation(op.ID, true)
		Expect(err).To(MatchError(ContainSubstring(dest)))
		Expect(read(dest)).To(Equal("mine"))
	})
})
