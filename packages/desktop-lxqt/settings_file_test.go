package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func sortedDirNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	Expect(err).NotTo(HaveOccurred())
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func backupFilesFor(dir, base string) []string {
	prefix := base + ".devex-backup-"
	var found []string
	for _, name := range sortedDirNames(dir) {
		if strings.HasPrefix(name, prefix) {
			found = append(found, filepath.Join(dir, name))
		}
	}
	return found
}

func tempFilesIn(dir string) []string {
	var found []string
	for _, name := range sortedDirNames(dir) {
		if strings.Contains(name, ".devex-tmp-") {
			found = append(found, name)
		}
	}
	return found
}

var _ = Describe("LXQt settings file safety", func() {
	var (
		plugin     *LXQtPlugin
		fixtures   string
		lxqtDir    string
		openboxDir string
		wallpaper  string
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		fixtures = GinkgoT().TempDir()
		lxqtDir = filepath.Join(os.Getenv("HOME"), ".config", "lxqt")
		openboxDir = filepath.Join(os.Getenv("HOME"), ".config", "openbox")
		wallpaper = filepath.Join(fixtures, "wall.png")
		Expect(os.WriteFile(wallpaper, []byte("png"), 0o600)).To(Succeed())
		plugin = NewLXQtPlugin()
	})

	seedFile := func(path, content string, perm os.FileMode) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), perm)).To(Succeed())
	}

	readFile := func(path string) string {
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	removePcmanfm := func() {
		p, err := exec.LookPath("pcmanfm-qt")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(p)).To(Succeed())
	}

	type commandCase struct {
		command string
		setup   func() (files map[string]string, settings *LXQtSettings)
		verify  func()
	}

	DescribeTable("backs up existing files and is idempotent on a second run",
		func(tc commandCase) {
			files, settings := tc.setup()

			var (
				resp sdk.Response
				err  error
			)
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runLXQt(plugin, tc.command, settings)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Changes).To(HaveLen(len(files)))

			changeBackups := make(map[string]string, len(files))
			for _, ch := range resp.Results[0].Changes {
				Expect(ch.Kind).To(Equal("file"))
				Expect(ch.Action).To(Equal("write"))
				Expect(ch.Detail).To(HaveKey("backup"))
				changeBackups[ch.Name] = ch.Detail["backup"].(string)
			}

			beforeSecond := make(map[string]string, len(files))
			dirsBeforeSecond := make(map[string][]string)
			for path, oldContent := range files {
				dir := filepath.Dir(path)
				base := filepath.Base(path)
				backups := backupFilesFor(dir, base)
				Expect(backups).To(HaveLen(1), path)
				Expect(readFile(backups[0])).To(Equal(oldContent))
				if runtime.GOOS != "windows" {
					info, statErr := os.Stat(backups[0])
					Expect(statErr).NotTo(HaveOccurred())
					Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
				}
				Expect(output).To(ContainSubstring("  Previous " + base + " saved as: " + backups[0]))
				Expect(changeBackups[path]).To(Equal(backups[0]))
				Expect(tempFilesIn(dir)).To(BeEmpty())

				beforeSecond[path] = readFile(path)
				dirsBeforeSecond[dir] = sortedDirNames(dir)
			}
			if tc.verify != nil {
				tc.verify()
			}

			// Second run must leave files untouched and report already_installed.
			secondOut := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runLXQt(plugin, tc.command, settings)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			Expect(secondOut).NotTo(ContainSubstring("Previous "))
			for path, expected := range beforeSecond {
				Expect(readFile(path)).To(Equal(expected))
			}
			for dir, expected := range dirsBeforeSecond {
				Expect(sortedDirNames(dir)).To(Equal(expected))
			}
		},
		Entry("configure", commandCase{
			command: "configure",
			setup: func() (map[string]string, *LXQtSettings) {
				files := map[string]string{
					filepath.Join(lxqtDir, "panel.conf"):   "[General]\nuser=panel\n",
					filepath.Join(lxqtDir, "desktop.conf"): "[General]\nuser=desktop\n",
					filepath.Join(lxqtDir, "session.conf"): "[General]\nuser=session\n",
				}
				for path, content := range files {
					seedFile(path, content, 0o644)
				}
				return files, nil
			},
		}),
		Entry("configure-panel", commandCase{
			command: "configure-panel",
			setup: func() (map[string]string, *LXQtSettings) {
				p := filepath.Join(lxqtDir, "panel.conf")
				old := "[General]\nuser=panel\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, nil
			},
		}),
		Entry("configure-openbox", commandCase{
			command: "configure-openbox",
			setup: func() (map[string]string, *LXQtSettings) {
				p := filepath.Join(openboxDir, "lxqt-rc.xml")
				old := "<openbox_config><custom/></openbox_config>\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, nil
			},
		}),
		Entry("apply-theme", commandCase{
			command: "apply-theme",
			setup: func() (map[string]string, *LXQtSettings) {
				p := filepath.Join(lxqtDir, "session.conf")
				old := "# user session\n[General]\n__userfile__=true\ntheme=OldTheme\n\n[Keyboard]\ndelay=250\n\n[Qt]\n# style=Commented\nstyle=Fusion\nwheelScrollLines=5\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, &LXQtSettings{Theme: "Kvantum"}
			},
			verify: func() {
				got := readFile(filepath.Join(lxqtDir, "session.conf"))
				Expect(got).To(Equal("# user session\n[General]\n__userfile__=true\ntheme=Kvantum\n\n[Keyboard]\ndelay=250\n\n[Qt]\n# style=Commented\nstyle=Kvantum\nwheelScrollLines=5\n"))
			},
		}),
		Entry("set-background without pcmanfm-qt", commandCase{
			command: "set-background",
			setup: func() (map[string]string, *LXQtSettings) {
				removePcmanfm()
				p := filepath.Join(lxqtDir, "desktop.conf")
				old := "# desktop prefs\n[General]\ndesktopFont=Custom\nwallpaper=/old/wall.png\nwallpaperMode=center\n\n[Network]\nProxyType=1\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, &LXQtSettings{Wallpaper: wallpaper}
			},
			verify: func() {
				got := readFile(filepath.Join(lxqtDir, "desktop.conf"))
				Expect(got).To(Equal("# desktop prefs\n[General]\ndesktopFont=Custom\nwallpaper=" + wallpaper + "\nwallpaperMode=center\n\n[Network]\nProxyType=1\n"))
			},
		}),
	)

	DescribeTable("set-background handles wallpaperMode cleanly",
		func(initial, expectedMode string) {
			removePcmanfm()
			p := filepath.Join(lxqtDir, "desktop.conf")
			seedFile(p, initial, 0o644)
			_, err := runLXQt(plugin, "set-background", &LXQtSettings{Wallpaper: wallpaper})
			Expect(err).NotTo(HaveOccurred())
			got := readFile(p)
			Expect(got).To(ContainSubstring("desktopFont=Custom\n"))
			Expect(got).To(ContainSubstring("wallpaper=" + wallpaper + "\n"))
			Expect(got).To(ContainSubstring("wallpaperMode=" + expectedMode + "\n"))
		},
		Entry("keeps fit", "[General]\ndesktopFont=Custom\nwallpaper=/old.png\nwallpaperMode=fit\n", "fit"),
		Entry("replaces none with stretch", "[General]\ndesktopFont=Custom\nwallpaper=/old.png\nwallpaperMode=none\n", "stretch"),
		Entry("replaces empty with stretch", "[General]\nwallpaperMode=\ndesktopFont=Custom\nwallpaper=/old.png\n", "stretch"),
		Entry("adds stretch when missing", "[General]\ndesktopFont=Custom\nwallpaper=/old.png\n", "stretch"),
	)

	It("keeps status installed for configure when one file is unchanged and others fail", func() {
		_, err := runLXQt(plugin, "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(filepath.Join(lxqtDir, "panel.conf"))).To(Succeed())
		Expect(os.Mkdir(filepath.Join(lxqtDir, "panel.conf"), 0o700)).To(Succeed())
		Expect(os.Remove(filepath.Join(lxqtDir, "desktop.conf"))).To(Succeed())
		Expect(os.Mkdir(filepath.Join(lxqtDir, "desktop.conf"), 0o700)).To(Succeed())

		resp, err := runLXQt(plugin, "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Changes).To(BeEmpty())
	})

	It("replaces atomically instead of writing in place", func() {
		panelPath := filepath.Join(lxqtDir, "panel.conf")
		old := "[General]\nuser=hardlink\n"
		seedFile(panelPath, old, 0o644)

		hardlink := filepath.Join(lxqtDir, "panel.conf.inode-check")
		Expect(os.Link(panelPath, hardlink)).To(Succeed())

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(readFile(panelPath)).To(ContainSubstring("panelSize=32"))
		Expect(readFile(hardlink)).To(Equal(old))
	})

	It("fails without changing the file when its folder is read-only", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("requires non-root Unix permissions")
		}
		panelPath := filepath.Join(lxqtDir, "panel.conf")
		old := "[General]\nuser=keep\n"
		seedFile(panelPath, old, 0o644)
		Expect(os.Chmod(lxqtDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(lxqtDir, 0o700) })

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).To(HaveOccurred())
		Expect(readFile(panelPath)).To(Equal(old))
		Expect(backupFilesFor(lxqtDir, "panel.conf")).To(BeEmpty())
		Expect(tempFilesIn(lxqtDir)).To(BeEmpty())
	})

	It("doesn't replace a linked file when the copy next to the link can't be saved", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("requires non-root Unix permissions")
		}
		target := filepath.Join(fixtures, "panel.conf")
		old := "[General]\nmine=1\n"
		seedFile(target, old, 0o644)
		Expect(os.MkdirAll(lxqtDir, 0o755)).To(Succeed())
		Expect(os.Symlink(target, filepath.Join(lxqtDir, "panel.conf"))).To(Succeed())
		Expect(os.Chmod(lxqtDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(lxqtDir, 0o700) })

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring("save a copy of")))
		Expect(readFile(target)).To(Equal(old))
		Expect(tempFilesIn(fixtures)).To(BeEmpty())
	})

	It("keeps a symlink as a link, updates its target, and puts the backup next to the link", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks")
		}
		Expect(os.MkdirAll(lxqtDir, 0o755)).To(Succeed())
		dotsDir := filepath.Join(fixtures, "dotfiles")
		target := filepath.Join(dotsDir, "real-panel.conf")
		old := "[General]\nuser=dotfile\n"
		seedFile(target, old, 0o644)

		linkPath := filepath.Join(lxqtDir, "panel.conf")
		relTarget, err := filepath.Rel(lxqtDir, target)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Symlink(relTarget, linkPath)).To(Succeed())

		_, err = runLXQt(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())

		info, err := os.Lstat(linkPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
		Expect(readFile(target)).To(ContainSubstring("panelSize=32"))

		backups := backupFilesFor(lxqtDir, "panel.conf")
		Expect(backups).To(HaveLen(1))
		Expect(readFile(backups[0])).To(Equal(old))
		Expect(backupFilesFor(dotsDir, "real-panel.conf")).To(BeEmpty())
		Expect(tempFilesIn(dotsDir)).To(BeEmpty())
		Expect(tempFilesIn(lxqtDir)).To(BeEmpty())
	})

	It("creates the target of a dangling symlink and keeps the link", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks")
		}
		Expect(os.MkdirAll(lxqtDir, 0o755)).To(Succeed())
		dotsDir := filepath.Join(fixtures, "dotfiles")
		Expect(os.MkdirAll(dotsDir, 0o755)).To(Succeed())
		target := filepath.Join(dotsDir, "new-panel.conf")
		linkPath := filepath.Join(lxqtDir, "panel.conf")
		Expect(os.Symlink(target, linkPath)).To(Succeed())

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())

		info, err := os.Lstat(linkPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
		Expect(readFile(target)).To(ContainSubstring("panelSize=32"))
		Expect(backupFilesFor(lxqtDir, "panel.conf")).To(BeEmpty())
	})

	It("refuses a non-regular symlink target such as /dev/null", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks and /dev/null")
		}
		Expect(os.MkdirAll(lxqtDir, 0o755)).To(Succeed())
		linkPath := filepath.Join(lxqtDir, "panel.conf")
		Expect(os.Symlink("/dev/null", linkPath)).To(Succeed())

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring("not a regular file")))
		info, lstatErr := os.Lstat(linkPath)
		Expect(lstatErr).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
	})

	It("rejects a symlink loop", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks")
		}
		Expect(os.MkdirAll(lxqtDir, 0o755)).To(Succeed())
		a := filepath.Join(lxqtDir, "panel.conf")
		b := filepath.Join(lxqtDir, "loop.conf")
		Expect(os.Symlink(b, a)).To(Succeed())
		Expect(os.Symlink(a, b)).To(Succeed())

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring("too many symbolic links")))
	})

	It("refuses a read-only file without replacing it", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("requires non-root Unix permissions")
		}
		panelPath := filepath.Join(lxqtDir, "panel.conf")
		old := "[General]\nuser=readonly\n"
		seedFile(panelPath, old, 0o444)
		DeferCleanup(func() { _ = os.Chmod(panelPath, 0o600) })

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).To(HaveOccurred())
		Expect(readFile(panelPath)).To(Equal(old))
		Expect(backupFilesFor(lxqtDir, "panel.conf")).To(BeEmpty())
		Expect(tempFilesIn(lxqtDir)).To(BeEmpty())
	})

	It("preserves mode 0600 on an existing file", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix permissions")
		}
		panelPath := filepath.Join(lxqtDir, "panel.conf")
		seedFile(panelPath, "[General]\nuser=private\n", 0o600)

		_, err := runLXQt(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		info, err := os.Stat(panelPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
	})
})

var _ = Describe("setINIValue", func() {
	DescribeTable("edits INI text while keeping unrelated lines intact",
		func(content, section, key, value, want string) {
			Expect(setINIValue(content, section, key, value)).To(Equal(want))
		},
		Entry("empty content creates section",
			"", "Qt", "style", "Kvantum",
			"[Qt]\nstyle=Kvantum\n",
		),
		Entry("appends missing section after blank line",
			"[Qt]\nstyle=Kvantum\n", "General", "theme", "Kvantum",
			"[Qt]\nstyle=Kvantum\n\n[General]\ntheme=Kvantum\n",
		),
		Entry("updates keys before any header as General",
			"wallpaper=/old.png\nother=keep\n\n[Network]\nProxyType=0\n", "General", "wallpaper", "/new.png",
			"wallpaper=/new.png\nother=keep\n\n[Network]\nProxyType=0\n",
		),
		Entry("updates every duplicate occurrence in the section",
			"[Qt]\nstyle=First\nwheelScrollLines=3\nstyle=Second\n", "Qt", "style", "Kvantum",
			"[Qt]\nstyle=Kvantum\nwheelScrollLines=3\nstyle=Kvantum\n",
		),
		Entry("ignores commented-out lines and inserts right after header",
			"[Qt]\n# style=CommentHash\n; style=CommentSemi\nwheelScrollLines=3\n", "Qt", "style", "Kvantum",
			"[Qt]\nstyle=Kvantum\n# style=CommentHash\n; style=CommentSemi\nwheelScrollLines=3\n",
		),
		Entry("leaves same key in another section untouched",
			"[Other]\nstyle=Keep\n", "Qt", "style", "Kvantum",
			"[Other]\nstyle=Keep\n\n[Qt]\nstyle=Kvantum\n",
		),
		Entry("inserts missing key after header with no trailing newline",
			"[General]", "General", "wallpaper", "/a.png",
			"[General]\nwallpaper=/a.png\n",
		),
		Entry("preserves values holding brackets, commas and key name",
			"[General]\n# note: wallpaper=fake\nmeta=[a, b], wallpaper=1\nwallpaper=/old.png\n", "General", "wallpaper", "/new.png",
			"[General]\n# note: wallpaper=fake\nmeta=[a, b], wallpaper=1\nwallpaper=/new.png\n",
		),
	)
})
