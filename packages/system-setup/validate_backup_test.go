package main

import (
	"context"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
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
		It("reports incomplete backup on darwin when one defaults export fails and writes the others", func() {
			home := isolateHome()

			plugin := NewSystemSetupPlugin()
			plugin.goos = "darwin"
			plugin.commandOutput = func(_ context.Context, name string, args ...string) ([]byte, error) {
				Expect(name).To(Equal("defaults"))
				Expect(args).To(HaveLen(3))
				if args[1] == "com.apple.dock" {
					return nil, errors.New("domain not found")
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
			_ = isolateHome()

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
})
