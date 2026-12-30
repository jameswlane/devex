package main

import (
	"os"
	"os/exec"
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
		pcmanfm, err := exec.LookPath("pcmanfm-qt")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(pcmanfm)).To(Succeed())
		home = os.Getenv("HOME")
		wallpaper = filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(wallpaper, nil, 0o600)).To(Succeed())
	})

	DescribeTable("are saved before a command replaces them",
		func(command string, names ...string) {
			files := map[string]string{}
			for _, name := range names {
				files[filepath.Join(home, ".config", filepath.FromSlash(name))] = "mine\n"
			}
			settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
				return runLXQt(NewLXQtPlugin(), command, nil)
			})
		},
		Entry(nil, "configure", "lxqt/panel.conf", "lxqt/desktop.conf", "lxqt/session.conf"),
		Entry(nil, "configure-panel", "lxqt/panel.conf"),
		Entry(nil, "configure-openbox", "openbox/lxqt-rc.xml"),
	)

	edits := func(command, name string, settings LXQtSettings, old, want string) {
		path := filepath.Join(home, ".config", "lxqt", name)
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{path: old}, func() (sdk.Response, error) {
			return runLXQt(NewLXQtPlugin(), command, &settings)
		})
		Expect(settingsfiletest.Read(path)).To(Equal(want))
	}

	It("keep everything but the theme in apply-theme", func() {
		edits("apply-theme", "session.conf", LXQtSettings{Theme: "Kvantum"},
			"# mine\n[General]\ntheme=Old\nkeep=1\n\n[Qt]\nstyle=Fusion\nwheelScrollLines=5\n",
			"# mine\n[General]\ntheme=Kvantum\nkeep=1\n\n[Qt]\nstyle=Kvantum\nwheelScrollLines=5\n")
	})

	DescribeTable("keep everything but the wallpaper in set-background",
		func(oldMode, newMode string) {
			edits("set-background", "desktop.conf", LXQtSettings{Wallpaper: wallpaper},
				"[Other]\nwallpaperMode=center\n[General]\nwallpaper=/old.png\n"+oldMode+"font=Mine\n",
				"[Other]\nwallpaperMode=center\n[General]\n"+strings.ReplaceAll(newMode, "WALL", wallpaper)+"font=Mine\n")
		},
		Entry("with a mode", "wallpaperMode=fit\n", "wallpaper=WALL\nwallpaperMode=fit\n"),
		Entry("with a hidden wallpaper", "wallpaperMode=none\n", "wallpaper=WALL\nwallpaperMode=stretch\n"),
		Entry("with a hidden wallpaper in quotes", "wallpaperMode=\"none\"\n", "wallpaper=WALL\nwallpaperMode=stretch\n"),
		Entry("with an empty mode", "wallpaperMode=\n", "wallpaper=WALL\nwallpaperMode=stretch\n"),
		Entry("without a mode", "", "wallpaperMode=stretch\nwallpaper=WALL\n"),
		Entry("with a mode that Qt overrides", "wallpaperMode=fit\nwallpaperMode=none ; off\n",
			"wallpaper=WALL\nwallpaperMode=stretch\nwallpaperMode=stretch\n"),
	)

	It("report configure as installed when a file couldn't be written", func() {
		_, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		panel := filepath.Join(home, ".config", "lxqt", "panel.conf")
		Expect(os.Remove(panel)).To(Succeed())
		Expect(os.Mkdir(panel, 0o700)).To(Succeed())
		response, err := runLXQt(NewLXQtPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(response.Results[0].Changes).To(BeEmpty())
	})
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
