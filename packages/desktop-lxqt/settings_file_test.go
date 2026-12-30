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
		Entry("knows a section header with a comment",
			"[Qt]\nstyle=Old\n[Other] ; keep\nstyle=Keep\n", "Qt", "style", "Kvantum",
			"[Qt]\nstyle=Kvantum\n[Other] ; keep\nstyle=Keep\n",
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
