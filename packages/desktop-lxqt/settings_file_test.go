package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("LXQt settings files", func() {
	var home, wallpaper string

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		fakeDesktop()
		home = GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_CONFIG_HOME", home)
		wallpaper = imageFile(GinkgoT().TempDir())
	})

	DescribeTable("are saved before a command replaces them",
		func(command string, names ...string) {
			files := map[string]string{}
			for _, name := range names {
				files[filepath.Join(home, filepath.FromSlash(name))] = "; mine\n[General]\nwindow_manager=openbox\n"
				if strings.HasSuffix(name, ".xml") {
					files[filepath.Join(home, name)] = "<openbox_config><!--mine--><theme/><keyboard/></openbox_config>"
				}
			}
			settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
				return runLXQt(NewLXQtPlugin(), command, nil)
			})
			for path := range files {
				Expect(settingsfiletest.Read(path)).To(ContainSubstring("mine"))
			}
			Expect(filepath.Join(home, "lxqt/desktop.conf")).NotTo(BeAnExistingFile())
		},
		Entry(nil, "configure", "lxqt/panel.conf", "lxqt/lxqt.conf", "lxqt/session.conf"),
		Entry(nil, "configure-panel", "lxqt/panel.conf"),
		Entry(nil, "configure-openbox", "openbox/rc.xml"),
	)

	edits := func(command, name string, settings LXQtSettings, old, want string) {
		path := filepath.Join(home, name)
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{path: old}, func() (sdk.Response, error) {
			return runLXQt(NewLXQtPlugin(), command, &settings)
		})
		Expect(settingsfiletest.Read(path)).To(Equal(want))
	}

	It("keep everything but the theme in apply-theme", func() {
		edits("apply-theme", "lxqt/lxqt.conf", LXQtSettings{Theme: "dark"},
			"# mine\n[General]\ntheme=Old\nkeep=1\n\n[Qt]\nstyle=Fusion\nwheelScrollLines=5\n",
			"# mine\n[General]\ntheme=dark\nkeep=1\n\n[Qt]\nstyle=Fusion\nwheelScrollLines=5\n")
	})

	DescribeTable("keep everything but the wallpaper in set-background",
		func(oldMode, newMode string) {
			edits("set-background", "pcmanfm-qt/lxqt/settings.conf", LXQtSettings{Wallpaper: wallpaper},
				"[Other]\nWallpaperMode=center\n[Desktop]\nWallpaper=/old.png\n"+oldMode+"font=Mine\n",
				"[Other]\nWallpaperMode=center\n[Desktop]\n"+strings.ReplaceAll(newMode, "WALL", qtString(wallpaper))+"font=Mine\n")
		},
		Entry("with a mode", "WallpaperMode=fit\n", "Wallpaper=WALL\nWallpaperMode=fit\n"),
		Entry("with a hidden wallpaper", "WallpaperMode=none\n", "Wallpaper=WALL\nWallpaperMode=stretch\n"),
		Entry("with a hidden wallpaper in quotes", "WallpaperMode=\"none\"\n", "Wallpaper=WALL\nWallpaperMode=stretch\n"),
		Entry("with an empty mode", "WallpaperMode=\n", "Wallpaper=WALL\nWallpaperMode=stretch\n"),
		Entry("without a mode", "", "WallpaperMode=stretch\nWallpaper=WALL\n"),
		Entry("with a mode that Qt overrides", "WallpaperMode=fit\nWallpaperMode=none ; off\n",
			"Wallpaper=WALL\nWallpaperMode=stretch\nWallpaperMode=stretch ; off\n"),
	)

	It("report configure as failed when a file couldn't be written", func() {
		_, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		panel := filepath.Join(home, "lxqt", "panel.conf")
		Expect(os.Remove(panel)).To(Succeed())
		Expect(os.Mkdir(panel, 0o700)).To(Succeed())
		response, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).To(HaveOccurred())
		Expect(response.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(response.Results[0].Changes).To(BeEmpty())
	})
	DescribeTable("keeps all existing panels", func(input, want string) {
		file := filepath.Join(home, "lxqt/panel.conf")
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: "[General]\npanels=" + input + " ; keep\n[side]\nposition=Left\n"}, func() (sdk.Response, error) {
			return runLXQt(NewLXQtPlugin(), "configure-panel", nil)
		})
		Expect(settingsfiletest.Read(file)).To(ContainSubstring("panels=" + want + " ; keep\n[side]\nposition=Left"))
	}, Entry("append", "side, panel10", "side, panel10, panel1"), Entry("already present", "side, panel1, top", "side, panel1, top"))
	DescribeTable("omits empty panel plugin entries", func(list, want string) {
		file := filepath.Join(home, "lxqt/panel.conf")
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: "[panel1]\nplugins=" + list + "\n[extra]\ntype=cpuload\n"}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-panel", nil) })
		Expect(settingsfiletest.Read(file)).To(ContainSubstring("plugins=" + want + "mainmenu, taskbar, tray, worldclock\n"))
	}, Entry("Qt empty list", "@Invalid()", ""), Entry("trailing comma", "extra,", "extra, "), Entry("empty names", ", extra, ,", "extra, "))

	It("recognizes existing plugin sections even with spaces in the header", func() {
		file := filepath.Join(home, "lxqt/panel.conf")
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: "[ tray ]\ntype=volume\n"}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-panel", nil) })
		Expect(settingsfiletest.Read(file)).To(And(ContainSubstring("[ tray ]\ntype=volume"), ContainSubstring("[tray2]\ntype=tray"), ContainSubstring("plugins=mainmenu, taskbar, tray2, worldclock")))
	})
	DescribeTable("inherits missing plugin keys without duplicating instances", func(user, want string) {
		file := filepath.Join(home, "lxqt/panel.conf")
		template := "[panel1]\nplugins=menu2, bar2, tray2, time\n[menu2]\ntype=fancymenu\n[bar2]\ntype=taskbar\n[tray2]\ntype=tray\n[time]\ntype=worldclock\n"
		settingsfiletest.Write(map[string]string{filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "lxqt/panel.conf"): template})
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: "[panel1]\npanelSize=55\n" + user}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-panel", nil) })
		data := settingsfiletest.Read(file)
		Expect(data).NotTo(ContainSubstring("[bar2]"))
		if want == "" {
			Expect(data).NotTo(ContainSubstring("plugins="))
		} else {
			Expect(data).To(ContainSubstring("plugins=" + want + "\n"))
		}
	}, Entry("list", "", ""), Entry("instance types", "plugins=bar2, menu2, tray2, time\n", "bar2, menu2, tray2, time"), Entry("user type wins", "[time]\ntype=cpuload\n", "menu2, bar2, tray2, time, worldclock"))
	It("preserves plugin instances and adds only missing types without clobbering other sections", func() {
		file := filepath.Join(home, "lxqt/panel.conf")
		const start = "[panel1]\nplugins=fancymenu2, cpu, taskbar2, time ; keep\n[fancymenu2]\ntype=fancymenu\n[cpu]\ntype=cpuload\n[taskbar2]\ntype=taskbar\n[time]\ntype=worldclock\n[tray]\ntype=volume\n"
		settingsfiletest.Write(map[string]string{filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "lxqt/panel.conf"): "[panel1]\nplugins=other\n"})
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: start}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-panel", nil) })
		data := settingsfiletest.Read(file)
		Expect(data).To(And(ContainSubstring("plugins=fancymenu2, cpu, taskbar2, time, tray2 ; keep"), ContainSubstring("[tray]\ntype=volume"), ContainSubstring("[tray2]\ntype=tray")))
		Expect(data).NotTo(ContainSubstring("[mainmenu]"))
	})
	It("starts a fresh panel from system plugin instances and their settings", func() {
		const template = "panels=panel1\n[panel1]\nplugins=launch, mymenu, tray3\n[launch]\ntype=quicklaunch\napps=browser\n[mymenu]\ntype=mainmenu\n[tray3]\ntype=tray\n"
		settingsfiletest.Write(map[string]string{filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "lxqt/panel.conf"): template})
		_, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		data := settingsfiletest.Read(filepath.Join(home, "lxqt/panel.conf"))
		Expect(data).To(ContainSubstring("plugins=launch, mymenu, tray3, taskbar, worldclock"))
		Expect(data).NotTo(ContainSubstring("[launch]"))
	})
	It("preserves panel colors, background and icon theme", func() {
		file := filepath.Join(home, "lxqt/panel.conf")
		settingsfiletest.Write(map[string]string{file: "[General]\niconTheme=breeze\n[panel1]\nbackground-image=/mine.png\nbackground-color=red\nfont-color=blue\n"})
		_, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(file)).To(And(ContainSubstring("iconTheme=breeze"), ContainSubstring("background-image=/mine.png"), ContainSubstring("background-color=red"), ContainSubstring("font-color=blue")))
	})
	It("keeps the window manager, Qt style, inline comments and wallpaper", func() {
		files := map[string]string{
			filepath.Join(home, "lxqt/session.conf"):             "[General]\nwindow_manager=kwin_x11\n[Mouse]\nleft_handed=true ; custom\n",
			filepath.Join(home, "lxqt/lxqt.conf"):                "[Qt]\nstyle=Fusion\n",
			filepath.Join(home, "pcmanfm-qt/lxqt/settings.conf"): "[Desktop]\nWallpaper=/mine.jpg\n",
		}
		settingsfiletest.Write(files)
		_, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		session := settingsfiletest.Read(filepath.Join(home, "lxqt/session.conf"))
		Expect(session).To(And(ContainSubstring("window_manager=kwin_x11"), ContainSubstring("left_handed=false ; custom"), ContainSubstring("GTK_CSD=0"), ContainSubstring("accel_threshold=10")))
		Expect(session).NotTo(Or(ContainSubstring("QT_STYLE_OVERRIDE"), ContainSubstring("[Qt]")))
		qt := settingsfiletest.Read(filepath.Join(home, "lxqt/lxqt.conf"))
		Expect(qt).To(And(ContainSubstring("style=Fusion"), ContainSubstring("doubleClickInterval=400"), ContainSubstring("wheelScrollLines=3")))
		profile := filepath.Join(home, "pcmanfm-qt/lxqt/settings.conf")
		Expect(settingsfiletest.Read(profile)).To(Equal(files[profile]))
	})

	DescribeTable("refuses unknown themes without edits", func(theme string) {
		dir := filepath.Join(os.Getenv("XDG_DATA_DIRS"), "lxqt", "themes", "light")
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		_, err := runLXQt(NewLXQtPlugin(), "apply-theme", nil, LXQtItem{ID: theme})
		Expect(err).To(MatchError(ContainSubstring("Installed themes: dark, light")))
		Expect(filepath.Join(home, "lxqt")).NotTo(BeADirectory())
		Expect(filepath.Join(os.Getenv("HOME"), ".config/lxqt")).NotTo(BeADirectory())
	}, Entry("unknown", "Fusion"), Entry("parent", ".."), Entry("path", "../dark"), Entry("backslash", "dir\\dark"))

	It("finds a system theme in the second XDG data directory", func() {
		second := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", os.Getenv("XDG_DATA_DIRS")+string(filepath.ListSeparator)+second)
		Expect(os.MkdirAll(filepath.Join(second, "lxqt/themes/light"), 0o700)).To(Succeed())
		_, err := runLXQt(NewLXQtPlugin(), "apply-theme", nil, LXQtItem{ID: "light"})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(filepath.Join(home, "lxqt/lxqt.conf"))).To(ContainSubstring("theme=light"))
	})

	It("copies system bindings and changes only the requested XML nodes", func() {
		const original = `<?xml version="1.0"?>
<openbox_config>
 <!-- keep spacing -->
 <keyboard><keybind key="A-Tab"/></keyboard>
 <mouse><context name="Root"/></mouse>
 <theme><name>Mine<!--inline--></name><font place="MenuTitle"><size>13</size></font><font place="ActiveWindow"><size>17</size></font></theme>
 <desktops><names><name>Mine</name><name>Two</name><name>Three</name><name>Four</name><name>Extra</name></names></desktops>
</openbox_config>`
		settingsfiletest.Write(map[string]string{filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "openbox/rc.xml"): original})
		_, err := runLXQt(NewLXQtPlugin(), "configure-openbox", nil)
		Expect(err).NotTo(HaveOccurred())
		data := settingsfiletest.Read(filepath.Join(home, "openbox/rc.xml"))
		Expect(data).To(HavePrefix(strings.Split(original, "<theme>")[0]))
		Expect(data).To(And(ContainSubstring("Clearlooks<!--inline-->"), ContainSubstring(`place="MenuTitle"><size>13`), ContainSubstring(`place="ActiveWindow"><size>8`), ContainSubstring("<name>Desktop 4</name><name>Extra</name>")))
	})

	It("keeps namespace prefixes when expanding empty Openbox elements", func() {
		file := filepath.Join(home, "openbox/rc.xml")
		const original = `<ob:openbox_config xmlns:ob="http://openbox.org/3.4/rc"><ob:theme/></ob:openbox_config>`
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: original}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-openbox", nil) })
		Expect(settingsfiletest.Read(file)).To(ContainSubstring("</ob:theme>"))
	})
	It("updates every repeated Openbox block and keeps numbered desktop names", func() {
		file := filepath.Join(home, "openbox/rc.xml")
		const block = `<theme><name>Old</name></theme><desktops><number>9</number><names><name>One</name><name>Two</name></names></desktops>`
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: "<openbox_config>" + block + block + "</openbox_config>"}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-openbox", nil) })
		data := settingsfiletest.Read(file)
		for _, value := range []string{"<name>Clearlooks</name>", "<number>4</number>", "<name>Desktop 1</name><name>Desktop 2</name>"} {
			Expect(strings.Count(data, value)).To(Equal(2), value)
		}
	})
	DescribeTable("explains unsupported Openbox XML without editing it", func(data, reason string) {
		file := filepath.Join(home, "openbox/rc.xml")
		settingsfiletest.Write(map[string]string{file: data})
		_, err := runLXQt(NewLXQtPlugin(), "configure-openbox", nil)
		Expect(err).To(MatchError(And(ContainSubstring("rc.xml"), ContainSubstring(reason))))
		Expect(settingsfiletest.Read(file)).To(Equal(data))
		Expect(settingsfiletest.Copies(file)).To(BeEmpty())
	}, Entry("XInclude", `<openbox_config xmlns:x="http://www.w3.org/2001/XInclude"><x:include href="theme.xml"/></openbox_config>`, "XInclude"), Entry("older XInclude", `<openbox_config xmlns:x="http://www.w3.org/2003/XInclude"><x:include href="theme.xml"/></openbox_config>`, "XInclude"), Entry("invalid bytes", "<openbox_config>\xff</openbox_config>", "only UTF-8"), Entry("encoding", `<?xml version="1.0" encoding="ISO-8859-1"?><openbox_config/>`, "only UTF-8"), Entry("entities", `<!DOCTYPE openbox_config [<!ENTITY a "foo">]><openbox_config>&a;</openbox_config>`, "custom DOCTYPE entities"))
	DescribeTable("leaves unusable Openbox configurations untouched", func(xml, wm string) {
		path := filepath.Join(home, "openbox/rc.xml")
		settingsfiletest.Write(map[string]string{path: xml, filepath.Join(home, "lxqt/session.conf"): "[General]\nwindow_manager=" + wm + "\n"})
		_, err := runLXQt(NewLXQtPlugin(), "configure-openbox", nil)
		Expect(err).To(HaveOccurred())
		Expect(settingsfiletest.Read(path)).To(Equal(xml))
		Expect(settingsfiletest.Copies(path)).To(BeEmpty())
	}, Entry("truncated", "<openbox_config>", "openbox"), Entry("empty", "", "openbox"), Entry("two roots", "<openbox_config/><other/>", "openbox"), Entry("wrong root", "<other/>", "openbox"), Entry("another manager", "<openbox_config/>", "xfwm4"))

	It("updates all matching Openbox fonts regardless of case or spaces", func() {
		file := filepath.Join(home, "openbox/rc.xml")
		source := `<openbox_config><theme><font place=" ActiveWindow "><name>Old</name></font><font place="activewindow"><name>Later</name></font></theme></openbox_config>`
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{file: source}, func() (sdk.Response, error) { return runLXQt(NewLXQtPlugin(), "configure-openbox", nil) })
		Expect(settingsfiletest.Read(file)).To(And(ContainSubstring(`place=" ActiveWindow "><name>sans`), ContainSubstring(`place="activewindow"><name>sans`)))
	})
	It("starts a new wallpaper profile with the system settings", func() {
		profile := filepath.Join(home, "pcmanfm-qt/lxqt/settings.conf")
		system := filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "pcmanfm-qt/lxqt/settings.conf")
		source := "[System]\nTerminal=qterminal\n[Desktop]\nDesktopShortcuts=Home, Trash\nWallpaperMode=fit\nWallpaper=/before\n"
		settingsfiletest.Write(map[string]string{system: source})
		_, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: wallpaper})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(profile)).To(Equal(strings.Replace(source, "/before", qtString(wallpaper), 1)))
		Expect(settingsfiletest.Read(system)).To(Equal(source))
		Expect(settingsfiletest.Copies(profile)).To(BeEmpty())
	})
	DescribeTable("checks system desktop restrictions before creating a profile", func(value string) {
		system := filepath.Join(os.Getenv("XDG_CONFIG_DIRS"), "pcmanfm-qt/lxqt/settings.conf")
		settingsfiletest.Write(map[string]string{system: "[Desktop]\n" + value})
		for _, dry := range []bool{true, false} {
			req := sdktest.NewRequest("set-background").DryRun(dry).Item(LXQtItem{Path: wallpaper}).Build()
			_, err := sdktest.RunProvider(context.Background(), NewLXQtPlugin(), req)
			Expect(err).To(MatchError(ContainSubstring("turn off per-screen wallpapers and slideshows")))
		}
		Expect(filepath.Join(home, "pcmanfm-qt")).NotTo(BeADirectory())
	}, Entry("slideshow", "SlideShowInterval=60"), Entry("per-screen", "PerScreenWallpaper=true"))
	DescribeTable("writes QSettings string escapes", func(value, want string) {
		Expect(qtString(value)).To(Equal(want))
		Expect(iniValue("[Desktop]\nWallpaper="+want, "Desktop", "Wallpaper")).To(Equal(value))
	}, Entry("narrow space", "Example\u202fAM;1.png", "\"Example\u202fAM;1.png\""), Entry("leading at", "@name", "@@name"), Entry("quoted at", "@a,b", `"@@a,b"`), Entry("unquoted controls", "a\tb\nc", `a\tb\nc`), Entry("hex digit after a control", "a\x01a", `a\x1\x61`))
	DescribeTable("reads Qt escapes in either form", func(value string) {
		Expect(iniValue("[Desktop]\nWallpaper="+value, "Desktop", "Wallpaper")).To(Equal("a\tb\nc\u202fAM"))
	}, Entry("quoted", `"a\tb\nc\x202f\x41M"`), Entry("unquoted", `a\tb\nc\x202f\x41M`))
	It("quotes a wallpaper path containing Qt punctuation", func() {
		special := filepath.Join(filepath.Dir(wallpaper), "photo; one, two.png")
		Expect(os.Rename(wallpaper, special)).To(Succeed())
		_, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: special})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(filepath.Join(home, "pcmanfm-qt/lxqt/settings.conf"))).To(ContainSubstring(`Wallpaper="` + strings.ReplaceAll(special, `\`, `\\`) + `"`))
	})
	It("rejects directories and non-image files", func() {
		fake := filepath.Join(home, "not.png")
		settingsfiletest.Write(map[string]string{fake: "text"})
		for _, path := range []string{fake, home} {
			_, err := runLXQt(NewLXQtPlugin(), "set-background", nil, LXQtItem{Path: path})
			Expect(err).To(HaveOccurred())
		}
	})
	DescribeTable("refuses wallpaper settings that override a single image", func(value string) {
		profile := filepath.Join(home, "pcmanfm-qt/lxqt/settings.conf")
		settingsfiletest.Write(map[string]string{profile: "[Desktop]\n" + value})
		for _, dryRun := range []bool{true, false} {
			req := sdktest.NewRequest("set-background").DryRun(dryRun).Item(LXQtItem{Path: wallpaper}).Build()
			_, err := sdktest.RunProvider(context.Background(), NewLXQtPlugin(), req)
			Expect(err).To(MatchError(ContainSubstring("turn off per-screen wallpapers and slideshows")))
		}
		Expect(settingsfiletest.Copies(profile)).To(BeEmpty())
	}, Entry("slideshow", "SlideShowInterval=30"), Entry("per screen", "PerScreenWallpaper=true"))

	DescribeTable("previews the actual files", func(command string, names ...string) {
		plugin := NewLXQtPlugin()
		request := sdktest.NewRequest(command).DryRun(true).Settings(LXQtSettings{Wallpaper: wallpaper, Theme: "dark"}).Build()
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, request)
		Expect(err).NotTo(HaveOccurred())
		resp, err := sdktest.RunProvider(context.Background(), plugin, request)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Changes).To(HaveLen(len(names)))
		Expect(desc.Actions).To(HaveLen(len(names)))
		for i, name := range names {
			path := filepath.Join(home, name)
			Expect(desc.Actions[i].Target).To(Equal(path))
			Expect(resp.Results[0].Changes[i].Name).To(Equal(path))
			Expect(path).NotTo(BeAnExistingFile())
		}
	}, Entry("configure", "configure", "lxqt/panel.conf", "lxqt/session.conf", "lxqt/lxqt.conf"),
		Entry("panel", "configure-panel", "lxqt/panel.conf"), Entry("openbox", "configure-openbox", "openbox/rc.xml"),
		Entry("theme", "apply-theme", "lxqt/lxqt.conf"), Entry("wallpaper", "set-background", "pcmanfm-qt/lxqt/settings.conf"))

})

var _ = DescribeTable("setINIValue sets style in Qt or General, and keeps every other line",
	func(section, content, want string) {
		Expect(setINIValue(content, section, "style", "new")).To(Equal(want))
	},
	Entry("in no content", "Qt", "", "[Qt]\nstyle=new\n"),
	Entry("in a missing section", "General", "[Qt]\nstyle=mine", "[Qt]\nstyle=mine\n\n[General]\nstyle=new\n"),
	Entry("before the first section", "General", "style=old\n\n[Qt]\nstyle=mine\n", "style=new\n\n[Qt]\nstyle=mine\n"),
	Entry("everywhere in the section", "Qt", "[Qt]\nstyle=1\nlines=3\nstyle = 2\n", "[Qt]\nstyle=new\nlines=3\nstyle=new\n"),
	Entry("next to comments", "Qt", "[Qt]\n# style=a\n; style=b\n", "[Qt]\nstyle=new\n# style=a\n; style=b\n"),
	Entry("before a section with a comment", "Qt", "[Qt]\nstyle=old\n[Other] ; mine\nstyle=mine\n", "[Qt]\nstyle=new\n[Other] ; mine\nstyle=mine\n"),
	Entry("after a header without a line end", "Qt", "[Qt]", "[Qt]\nstyle=new\n"),
	Entry("next to a value that looks like it", "Qt", "[Qt]\nmeta=[a, b], style=1\nstyle=old\n", "[Qt]\nmeta=[a, b], style=1\nstyle=new\n"),
)
