package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func isolateHome() string {
	home := GinkgoT().TempDir()
	GinkgoT().Setenv("HOME", home)
	GinkgoT().Setenv("USERPROFILE", home)
	GinkgoT().Setenv("APPDATA", "")
	GinkgoT().Setenv("LOCALAPPDATA", "")
	for _, kind := range []string{"CONFIG", "DATA", "STATE", "CACHE"} {
		GinkgoT().Setenv("XDG_"+kind+"_HOME", "")
		GinkgoT().Setenv("DEVEX_"+kind+"_DIR", "")
	}
	return home
}

func stubPrivilege(home string) *recordingPrivilegeAdapter {
	adapter := &recordingPrivilegeAdapter{}
	oldAdapter := sdk.DefaultPrivilegeAdapter
	oldResolver := sdk.NewPrivilegeResolver
	sdk.DefaultPrivilegeAdapter = adapter
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			CurrentUser: func() (*user.User, error) {
				return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: home}, nil
			},
			LookupUser: func(string) (*user.User, error) {
				return nil, errors.New("unexpected account lookup")
			},
			Getenv: func(string) string { return "" },
		}
	}
	DeferCleanup(func() {
		sdk.DefaultPrivilegeAdapter = oldAdapter
		sdk.NewPrivilegeResolver = oldResolver
	})
	return adapter
}

// finderPrivilegeAdapter answers every command with an enabled Finder setting.
type finderPrivilegeAdapter struct{ recordingPrivilegeAdapter }

func (a *finderPrivilegeAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	if _, err := io.WriteString(streams.Stdout, "YES\n"); err != nil {
		return err
	}
	return a.recordingPrivilegeAdapter.Run(ctx, plan, streams)
}

func backupDirFromResult(res sdk.Result) string {
	Expect(res.Changes).NotTo(BeEmpty())
	dir, ok := res.Changes[0].Detail["backup_dir"].(string)
	Expect(ok).To(BeTrue())
	Expect(dir).NotTo(BeEmpty())
	return dir
}

var _ = Describe("validate and backup", func() {
	Describe("validate", func() {
		It("reports per-setting status on linux without error", func() {
			home := isolateHome()
			adapter := stubPrivilege(home)

			procRoot := filepath.Join(GinkgoT().TempDir(), "proc", "sys")
			writeProcFile(procRoot, "fs/inotify/max_user_watches", "524288\n")
			writeProcFile(procRoot, "vm/swappiness", "60\n")

			plugin := NewSystemSetupPlugin()
			plugin.goos = "linux"
			plugin.procSysRoot = procRoot

			resp, err := runSystemCommand(plugin, "validate", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(BeEmpty())

			watchesRes, ok := resp.ResultFor("file-watcher-limit")
			Expect(ok).To(BeTrue())
			Expect(watchesRes.Status).To(Equal(sdk.StatusAlreadyInstalled))

			swapRes, ok := resp.ResultFor("swappiness")
			Expect(ok).To(BeTrue())
			Expect(swapRes.Status).To(Equal(sdk.StatusNotInstalled))

			dirsRes, ok := resp.ResultFor("dev-directories")
			Expect(ok).To(BeTrue())
			Expect(dirsRes.Status).To(Equal(sdk.StatusNotInstalled))
		})

		DescribeTable("reports development folders as configured only when apply would leave them alone",
			func(change func(home string), expected sdk.ResultStatus) {
				home := isolateHome()
				stubPrivilege(home)
				procRoot := filepath.Join(GinkgoT().TempDir(), "proc", "sys")
				writeProcFile(procRoot, "fs/inotify/max_user_watches", "524288\n")
				writeProcFile(procRoot, "vm/swappiness", "10\n")
				plugin := NewSystemSetupPlugin()
				plugin.goos = "linux"
				plugin.procSysRoot = procRoot

				resp, err := runSystemCommand(plugin, "apply", nil)
				Expect(err).NotTo(HaveOccurred())
				applied, _ := resp.ResultFor("dev-directories")
				Expect(applied.Status).To(Equal(sdk.StatusInstalled))

				change(home)
				resp, err = runSystemCommand(plugin, "validate", nil)
				Expect(err).NotTo(HaveOccurred())
				checked, _ := resp.ResultFor("dev-directories")
				Expect(checked.Status).To(Equal(expected))
			},
			Entry("every folder is there", func(string) {}, sdk.StatusAlreadyInstalled),
			Entry("the backups folder is missing", func(home string) {
				Expect(os.Remove(sdk.PathsForHome(home).Backups())).To(Succeed())
			}, sdk.StatusNotInstalled),
			Entry("the config/config folder is missing", func(home string) {
				Expect(os.Remove(filepath.Join(sdk.PathsForHome(home).Config, "config"))).To(Succeed())
			}, sdk.StatusNotInstalled),
			Entry("a file has a folder's name", func(home string) {
				Expect(os.Remove(filepath.Join(home, "Projects"))).To(Succeed())
				Expect(os.WriteFile(filepath.Join(home, "Projects"), nil, 0o600)).To(Succeed())
			}, sdk.StatusNotInstalled),
		)

		It("reads the invoking user's Finder setting under sudo", func() {
			isolateHome()
			stubPrivilege("/Users/alice")
			adapter := &finderPrivilegeAdapter{}
			sdk.DefaultPrivilegeAdapter = adapter
			GinkgoT().Setenv("SUDO_USER", "alice")
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: true,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/var/root"}, nil
					},
					LookupUser: func(name string) (*user.User, error) {
						if name != "alice" {
							return nil, user.UnknownUserError(name)
						}
						return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: "/Users/alice"}, nil
					},
					Getenv: os.Getenv,
				}
			}
			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"

			resp, err := runSystemCommand(plugin, "validate", nil)
			Expect(err).NotTo(HaveOccurred())
			finder, _ := resp.ResultFor("finder-hidden-files")
			Expect(finder.Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(adapter.plans).To(HaveLen(1))
			Expect(adapter.plans[0].SwitchUser).To(BeTrue())
			Expect(adapter.plans[0].IntendedUser.Username).To(Equal("alice"))
		})

		DescribeTable("refuses names for commands that cover every setting",
			func(goos, command string) {
				stubPrivilege(isolateHome())
				plugin := NewSystemSetupPlugin()
				plugin.goos = goos

				_, err := runSystemCommand(plugin, command, nil, SystemItem{ID: "swappiness"})
				Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))

				req := sdktest.NewRequest(command).Item(SystemItem{ID: "swappiness"}).Build()
				_, err = sdktest.DescribeProvider(context.Background(), plugin, req)
				Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			},
			Entry(nil, "linux", "configure"),
			Entry(nil, "linux", "apply"),
			Entry(nil, "windows", "configure"),
			Entry(nil, "linux", "validate"),
			Entry(nil, "darwin", "validate"),
			Entry(nil, "darwin", "backup"),
		)

		It("reports per-setting status on darwin without invoking the privilege adapter", func() {
			home := isolateHome()
			adapter := stubPrivilege(home)

			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.macOSCheckCommand = func(command string, args ...string) (string, error) {
				switch command {
				case "defaults":
					return "YES", nil
				case "DevToolsSecurity":
					return "Developer mode is currently disabled", nil
				case "spctl":
					return "assessments disabled", nil
				default:
					return "", errors.New("unexpected command: " + command)
				}
			}

			resp, err := runSystemCommand(plugin, "validate", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(adapter.plans).To(BeEmpty())

			finderRes, ok := resp.ResultFor("finder-hidden-files")
			Expect(ok).To(BeTrue())
			Expect(finderRes.Status).To(Equal(sdk.StatusAlreadyInstalled))

			devRes, ok := resp.ResultFor("developer-mode")
			Expect(ok).To(BeTrue())
			Expect(devRes.Status).To(Equal(sdk.StatusNotInstalled))

			gkRes, ok := resp.ResultFor("disable-gatekeeper")
			Expect(ok).To(BeTrue())
			Expect(gkRes.Status).To(Equal(sdk.StatusAlreadyInstalled))
		})
	})

	Describe("backup", func() {
		It("gives backups made in the same second their own directories", func() {
			isolateHome()
			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.commandOutput = func(context.Context, string, ...string) ([]byte, error) {
				return []byte("<plist/>"), nil
			}

			directories := map[string]bool{}
			for range 3 {
				resp, err := runSystemCommand(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				result, _ := resp.ResultFor("backup")
				directories[backupDirFromResult(result)] = true
			}
			Expect(directories).To(HaveLen(3))
		})

		It("reports incomplete backup on darwin when one defaults export fails and writes the others", func() {
			home := isolateHome()

			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
				Expect(name).To(Equal("defaults"))
				Expect(args).To(HaveLen(3))
				if args[1] == "com.apple.dock" {
					return nil, errors.New("permission denied")
				}
				return []byte("<plist>" + args[1] + "</plist>"), nil
			}

			resp, err := runSystemCommand(plugin, "backup", nil)
			Expect(err).To(HaveOccurred())

			res, ok := resp.ResultFor("backup")
			Expect(ok).To(BeTrue())
			Expect(res.Status).To(Equal(sdk.StatusFailed))
			Expect(res.Error).To(ContainSubstring("com.apple.dock"))
			Expect(res.Error).NotTo(ContainSubstring("com.apple.finder"))

			backupDir := backupDirFromResult(res)
			Expect(backupDir).To(HavePrefix(home + string(filepath.Separator)))
			Expect(filepath.Join(backupDir, "com.apple.finder.plist")).To(BeAnExistingFile())
			Expect(filepath.Join(backupDir, "com.apple.Terminal.plist")).To(BeAnExistingFile())
			_, statErr := os.Stat(filepath.Join(backupDir, "com.apple.dock.plist"))
			Expect(errors.Is(statErr, os.ErrNotExist)).To(BeTrue())
		})

		It("succeeds on darwin and writes all 3 plists when every export works", func() {
			home := isolateHome()

			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
				Expect(name).To(Equal("defaults"))
				Expect(args).To(HaveLen(3))
				return []byte("<plist>" + args[1] + "</plist>"), nil
			}

			resp, err := runSystemCommand(plugin, "backup", nil)
			Expect(err).NotTo(HaveOccurred())

			res, ok := resp.ResultFor("backup")
			Expect(ok).To(BeTrue())
			Expect(res.Status).To(Equal(sdk.StatusInstalled))

			backupDir := backupDirFromResult(res)
			Expect(backupDir).To(HavePrefix(home + string(filepath.Separator)))
			for _, domain := range []string{"com.apple.finder", "com.apple.dock", "com.apple.Terminal"} {
				Expect(filepath.Join(backupDir, domain+".plist")).To(BeAnExistingFile())
			}
		})

		It("skips missing sources and reports failing copies in backupLinuxConfigs", func() {
			if runtime.GOOS == "windows" {
				Skip("Linux cp backup spec runs on Unix")
			}

			srcDir := GinkgoT().TempDir()
			backupDir := GinkgoT().TempDir()
			missingSrc := filepath.Join(srcDir, "missing.conf")
			existingSrc := filepath.Join(srcDir, "sysctl.conf")
			Expect(os.WriteFile(existingSrc, []byte("vm.swappiness=10\n"), 0o644)).To(Succeed())

			recorder := sdktest.NewRecorder(GinkgoT(), "cp")
			recorder.Fallback("cp", sdktest.Response{ExitCode: 1, Stderr: "permission denied"})

			plugin := NewSystemSetupPlugin()
			failed := plugin.backupLinuxConfigs(context.Background(), backupDir, []string{missingSrc, existingSrc})

			Expect(recorder.Calls("cp")).To(HaveLen(1))
			Expect(failed).To(HaveLen(1))
			Expect(failed[0]).To(ContainSubstring(existingSrc))
			Expect(failed[0]).NotTo(ContainSubstring(missingSrc))
		})
	})

	Describe("backup permissions", func() {
		var filePerm func(string) os.FileMode

		BeforeEach(func() {
			if runtime.GOOS == "windows" {
				Skip("POSIX mode specs run on Unix")
			}
			DeferCleanup(setProcessUmask(0o022))
			filePerm = func(path string) os.FileMode {
				info, err := os.Stat(path)
				Expect(err).NotTo(HaveOccurred())
				return info.Mode().Perm()
			}
		})

		DescribeTable("creates private folders and files on darwin backup",
			func(precreateSystemDir bool) {
				home := isolateHome()
				backupsDir := sdk.PathsForHome(home).Backups()
				systemDir := filepath.Join(backupsDir, "system")
				if precreateSystemDir {
					Expect(os.MkdirAll(systemDir, 0o700)).To(Succeed())
					settingsfiletest.LeaveOpen(systemDir)
				}

				plugin := NewSystemSetupPlugin()
				plugin.goos = "darwin"
				plugin.commandOutput = func(_ context.Context, _ string, args ...string) ([]byte, error) {
					return []byte("<plist>" + args[1] + "</plist>"), nil
				}

				resp, err := runSystemCommand(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				res, ok := resp.ResultFor("backup")
				Expect(ok).To(BeTrue())
				backupPath := backupDirFromResult(res)

				if !precreateSystemDir {
					Expect(filePerm(backupsDir)).To(Equal(os.FileMode(0o700)))
				}
				Expect(filePerm(systemDir)).To(Equal(os.FileMode(0o700)))
				Expect(filePerm(backupPath)).To(Equal(os.FileMode(0o700)))
				for _, name := range []string{"system-info.txt", "com.apple.finder.plist", "com.apple.dock.plist", "com.apple.Terminal.plist"} {
					Expect(filePerm(filepath.Join(backupPath, name))).To(Equal(os.FileMode(0o600)))
				}
			},
			Entry("fresh backup folders", false),
			Entry("existing 0755 backups/system folder", true),
		)

		DescribeTable("tightens earlier timestamped backup folders and known files while skipping others and symlinks",
			func(earlierDirName string) {
				home := isolateHome()
				systemDir := filepath.Join(sdk.PathsForHome(home).Backups(), "system")
				earlierDir := filepath.Join(systemDir, earlierDirName)
				knownFiles := map[string]string{
					filepath.Join(earlierDir, "system-info.txt"):          "OS: darwin\n",
					filepath.Join(earlierDir, "com.apple.finder.plist"):   "<plist>finder</plist>",
					filepath.Join(earlierDir, "com.apple.dock.plist"):     "<plist>dock</plist>",
					filepath.Join(earlierDir, "com.apple.Terminal.plist"): "<plist>terminal</plist>",
				}
				settingsfiletest.Write(knownFiles)
				settingsfiletest.LeaveOpen(systemDir, earlierDir)
				for path := range knownFiles {
					settingsfiletest.LeaveOpen(path)
				}

				otherDir := filepath.Join(systemDir, "custom-notes")
				targetDir := filepath.Join(GinkgoT().TempDir(), "linked-target")
				unrelated := filepath.Join(earlierDir, "copied-etc.conf")
				otherFile := filepath.Join(otherDir, "system-info.txt")
				targetFile := filepath.Join(targetDir, "system-info.txt")
				settingsfiletest.Write(map[string]string{unrelated: "keep", otherFile: "notes", targetFile: "linked"})
				settingsfiletest.LeaveOpen(otherDir, targetDir, unrelated, otherFile, targetFile)
				testhost.Symlink(GinkgoT(), targetDir, filepath.Join(systemDir, "20240116-150405"))

				plugin := NewSystemSetupPlugin()
				plugin.goos = "darwin"
				plugin.commandOutput = func(_ context.Context, _ string, args ...string) ([]byte, error) {
					return []byte("<plist>" + args[1] + "</plist>"), nil
				}

				_, err := runSystemCommand(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())

				Expect(filePerm(systemDir)).To(Equal(os.FileMode(0o700)))
				Expect(filePerm(earlierDir)).To(Equal(os.FileMode(0o700)))
				for path, content := range knownFiles {
					Expect(filePerm(path)).To(Equal(os.FileMode(0o600)))
					Expect(settingsfiletest.Read(path)).To(Equal(content))
				}
				Expect(filePerm(unrelated)).To(Equal(os.FileMode(0o644)))
				Expect(filePerm(otherDir)).To(Equal(os.FileMode(0o755)))
				Expect(filePerm(otherFile)).To(Equal(os.FileMode(0o644)))
				Expect(filePerm(targetDir)).To(Equal(os.FileMode(0o755)))
				Expect(filePerm(targetFile)).To(Equal(os.FileMode(0o644)))
			},
			Entry("timestamped backup directory", "20240115-150405"),
			Entry("collision-numbered backup directory", "20240115-150405-2"),
		)

		DescribeTable("creates and tightens backups/system for dock and spotlight backups",
			func(write func(sdk.Paths) (string, error), precreate bool) {
				home := isolateHome()
				paths := sdk.PathsForHome(home)
				systemDir := filepath.Join(paths.Backups(), "system")
				if precreate {
					Expect(os.MkdirAll(systemDir, 0o700)).To(Succeed())
					settingsfiletest.LeaveOpen(systemDir)
				}

				path, err := write(paths)
				Expect(err).NotTo(HaveOccurred())
				Expect(filePerm(systemDir)).To(Equal(os.FileMode(0o700)))
				Expect(filePerm(path)).To(Equal(os.FileMode(0o600)))
			},
			Entry("dock backup with fresh folder", func(paths sdk.Paths) (string, error) {
				return writeDockBackup(paths, []byte("<plist/>"))
			}, false),
			Entry("dock backup with existing 0755 folder", func(paths sdk.Paths) (string, error) {
				return writeDockBackup(paths, []byte("<plist/>"))
			}, true),
			Entry("spotlight record with fresh folder", func(paths sdk.Paths) (string, error) {
				return writeSpotlightRecord(paths, "", spotlightRecord{Version: 1})
			}, false),
			Entry("spotlight record with existing 0755 folder", func(paths sdk.Paths) (string, error) {
				return writeSpotlightRecord(paths, "", spotlightRecord{Version: 1})
			}, true),
		)

		DescribeTable("applyDevDirectories creates paths.Backups() with 0700 without changing existing folders",
			func(precreateBackups bool, wantBackupsPerm os.FileMode) {
				home := isolateHome()
				stubPrivilege(home)
				paths := sdk.PathsForHome(home)
				if precreateBackups {
					Expect(os.MkdirAll(paths.Backups(), 0o700)).To(Succeed())
					settingsfiletest.LeaveOpen(paths.Backups())
				}

				plugin := NewSystemSetupPlugin()
				Expect(plugin.applyDevDirectories()).To(Succeed())

				Expect(filePerm(paths.Backups())).To(Equal(wantBackupsPerm))
				for _, other := range []string{
					filepath.Join(home, "Development"),
					filepath.Join(home, "Projects"),
					paths.Config,
					filepath.Join(paths.Config, "config"),
				} {
					Expect(filePerm(other)).To(Equal(os.FileMode(0o755)))
				}
			},
			Entry("fresh backups directory gets 0700", false, os.FileMode(0o700)),
			Entry("existing 0755 backups directory keeps 0755", true, os.FileMode(0o755)),
		)

		It("does not chmod a symlinked backups/system directory", func() {
			home := isolateHome()
			target := GinkgoT().TempDir()
			settingsfiletest.LeaveOpen(target)
			systemDir := filepath.Join(sdk.PathsForHome(home).Backups(), "system")
			Expect(os.MkdirAll(filepath.Dir(systemDir), 0o700)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, systemDir)

			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.commandOutput = func(_ context.Context, _ string, args ...string) ([]byte, error) {
				return []byte("<plist>" + args[1] + "</plist>"), nil
			}
			resp, err := runSystemCommand(plugin, "backup", nil)
			Expect(err).NotTo(HaveOccurred())
			res, _ := resp.ResultFor("backup")
			Expect(filePerm(backupDirFromResult(res))).To(Equal(os.FileMode(0o700)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o755)))
		})

		It("warns and succeeds when tightening cannot read backups/system", func() {
			if os.Geteuid() == 0 {
				Skip("root ignores directory read permissions")
			}
			home := isolateHome()
			systemDir := filepath.Join(sdk.PathsForHome(home).Backups(), "system")
			Expect(os.MkdirAll(systemDir, 0o700)).To(Succeed())
			Expect(os.Chmod(systemDir, 0o300)).To(Succeed())
			DeferCleanup(os.Chmod, systemDir, os.FileMode(0o700))

			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.commandOutput = func(_ context.Context, _ string, args ...string) ([]byte, error) {
				return []byte("<plist>" + args[1] + "</plist>"), nil
			}
			var (
				resp sdk.Response
				err  error
			)
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runSystemCommand(plugin, "backup", nil)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Warning:"))
			Expect(output).To(ContainSubstring(systemDir))
			res, _ := resp.ResultFor("backup")
			Expect(filePerm(backupDirFromResult(res))).To(Equal(os.FileMode(0o700)))
		})
	})
})

var _ = Describe("Windows registry backup", func() {
	It("reports a key whose query was stopped, instead of taking it for a missing key", func() {
		if runtime.GOOS == "windows" {
			Skip("replaces reg with a shell script")
		}
		bin := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(bin, "reg"), []byte("#!/bin/sh\nexec sleep 10\n"), 0o700)).To(Succeed())
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()

		failed := NewSystemSetupPlugin().backupWindowsConfigs(ctx, GinkgoT().TempDir())

		Expect(failed).To(ConsistOf(ContainSubstring(context.DeadlineExceeded.Error())))
	})
})
