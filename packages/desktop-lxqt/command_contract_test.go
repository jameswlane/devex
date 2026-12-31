package main

import (
	"context"
	"image"
	"image/png"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func TestLXQtContracts(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "LXQt command contract suite")
}

type desktopContract struct {
	command string
	routes  func()
	fails   func()
}

var lxqtFakes = []string{"lxqt-config", "pcmanfm-qt", "openbox", "lxqt-panel", "lxqt-session"}

func runLXQt(plugin *LXQtPlugin, command string, settings *LXQtSettings, items ...LXQtItem) (sdk.Response, error) {
	b := sdktest.NewRequest(command)
	if settings != nil {
		b = b.Settings(settings)
	}
	for _, item := range items {
		b = b.Item(item)
	}
	return sdktest.RunProvider(context.Background(), plugin, b.Build())
}

var _ = Describe("LXQt command contracts", func() {
	var (
		recorder  *sdktest.Recorder
		plugin    *LXQtPlugin
		fixtures  string
		configDir string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		fixtures = GinkgoT().TempDir()
		configDir = filepath.Join(os.Getenv("HOME"), ".config")
		plugin = NewLXQtPlugin()
		fakeDesktop()
	})

	noNativeCalls := func() {
		for _, fake := range append([]string{"sudo"}, lxqtFakes...) {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	}
	fixture := func(name, content string) string {
		path := filepath.Join(fixtures, name)
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}
	config := func(parts ...string) string {
		content, err := fs.ReadFile(os.DirFS(configDir), filepath.ToSlash(filepath.Join(parts...)))
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}
	// A regular file where a config directory belongs makes every write fail.
	block := func(name string) {
		Expect(os.MkdirAll(configDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, name), nil, 0o600)).To(Succeed())
	}
	existing := func() {
		Expect(os.MkdirAll(filepath.Join(configDir, "lxqt"), 0o700)).To(Succeed())
	}
	removeFake := func(name string) {
		path, err := exec.LookPath(name)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(path)).To(Succeed())
	}

	contracts := []desktopContract{
		{
			command: "configure",
			routes: func() {
				resp, err := runLXQt(plugin, "configure", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(HaveLen(3))
				Expect(config("lxqt", "panel.conf")).To(ContainSubstring("plugins=mainmenu, taskbar, tray, worldclock"))
				Expect(config("lxqt", "lxqt.conf")).To(ContainSubstring("wheelScrollLines=3"))
				Expect(config("lxqt", "session.conf")).To(ContainSubstring("delay=500"))
				noNativeCalls()
			},
			fails: func() {
				block("lxqt")
				_, err := runLXQt(plugin, "configure", nil)
				Expect(err).To(MatchError(ContainSubstring("Failed to configure panel")))
				noNativeCalls()
			},
		},
		{
			command: "set-background",
			routes: func() {
				wallpaper := imageFile(fixtures)
				_, err := runLXQt(plugin, "set-background", &LXQtSettings{Wallpaper: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("pcmanfm-qt", "lxqt", "settings.conf")).To(ContainSubstring("Wallpaper=" + qtString(wallpaper)))
				noNativeCalls()
			},
			fails: func() {
				wallpaper := imageFile(fixtures)
				removeFake("pcmanfm-qt")
				_, err := runLXQt(plugin, "set-background", nil, LXQtItem{Path: wallpaper})
				Expect(err).To(MatchError(ContainSubstring("pcmanfm-qt is not installed")))
				Expect(filepath.Join(configDir, "lxqt", "desktop.conf")).NotTo(BeAnExistingFile())
			},
		},
		{
			command: "configure-panel",
			routes: func() {
				existing()
				_, err := runLXQt(plugin, "configure-panel", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(config("lxqt", "panel.conf")).To(ContainSubstring("panelSize=32"))
				noNativeCalls()
			},
			fails: func() {
				block("lxqt")
				_, err := runLXQt(plugin, "configure-panel", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to configure panel")))
				noNativeCalls()
			},
		},
		{
			command: "configure-openbox",
			routes: func() {
				_, err := runLXQt(plugin, "configure-openbox", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(config("openbox", "rc.xml")).To(ContainSubstring("<name>Clearlooks</name>"))
				noNativeCalls()
			},
			fails: func() {
				block("openbox")
				_, err := runLXQt(plugin, "configure-openbox", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to configure Openbox")))
				noNativeCalls()
			},
		},
		{
			command: "apply-theme",
			routes: func() {
				existing()
				_, err := runLXQt(plugin, "apply-theme", &LXQtSettings{Theme: "dark"})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("lxqt", "lxqt.conf")).To(Equal("[General]\ntheme=dark\n"))
				noNativeCalls()
			},
			fails: func() {
				block("lxqt")
				_, err := runLXQt(plugin, "apply-theme", &LXQtSettings{Theme: "dark"})
				Expect(err).To(MatchError(ContainSubstring("failed to apply theme")))
				noNativeCalls()
			},
		},
		{
			command: "backup",
			routes: func() {
				existing()
				resp, err := runLXQt(plugin, "backup", &LXQtSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				path := resp.Results[0].Changes[0].Name
				Expect(filepath.Dir(path)).To(Equal(fixtures))
				Expect(path).To(BeARegularFile())
				resp, err = runLXQt(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(filepath.Dir(resp.Results[0].Changes[0].Name)).To(Equal(filepath.Join(sdk.PathsForHome("").Backups(), "lxqt")))
				noNativeCalls()
			},
			fails: func() {
				_, err := runLXQt(plugin, "backup", nil)
				Expect(err).To(MatchError(ContainSubstring("no settings folders")))
			},
		},
		{
			command: "restore",
			routes: func() {
				existing()
				resp, err := runLXQt(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				extra := filepath.Join(configDir, "lxqt", "extra")
				Expect(os.WriteFile(extra, nil, 0o600)).To(Succeed())
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				resp, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: resp.Results[0].Changes[0].Name})
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes[0].Detail["backup"]).To(BeARegularFile())
				Expect(extra).NotTo(BeAnExistingFile())
				noNativeCalls()
			},
			fails: func() {
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				_, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: fixture("bad.tar.gz", "archive")})
				Expect(err).To(MatchError(ContainSubstring("invalid settings backup")))
			},
		},
	}
	It("declares protocol v2 metadata", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"lxqt"}))
		Expect(info.Roles).To(Equal([]string{"desktop"}))
		Expect(info.Requires).To(BeEmpty())
		Expect(info.Schemas).To(BeEmpty())
	})

	It("has a contract for every advertised command", func() {
		covered := make([]string, 0, len(contracts))
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range contracts {
		It("routes "+contract.command+" with its current dispatch", contract.routes)
		It("reports failures from "+contract.command, contract.fails)
	}

	It("honors dry_run without creating config files", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("configure").DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(filepath.Join(configDir, "lxqt")).NotTo(BeADirectory())
		noNativeCalls()
	})

	It("describes configure without creating config files", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("configure").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Plugin).To(Equal("desktop-lxqt"))
		Expect(desc.Actions).To(HaveLen(3))
		Expect(filepath.Join(configDir, "lxqt")).NotTo(BeADirectory())
		noNativeCalls()
	})

	DescribeTable("reports failed parts and keeps every successful write", func(blocked []string, failed []string) {
		for _, name := range blocked {
			Expect(os.MkdirAll(filepath.Join(configDir, "lxqt", name), 0o700)).To(Succeed())
		}
		var response sdk.Response
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { response, err = runLXQt(plugin, "configure", nil) })
		Expect(err).To(HaveOccurred())
		Expect(response.Results).To(HaveLen(1))
		result := response.Results[0]
		Expect(result.Status).To(Equal(sdk.StatusFailed))
		Expect(result.Changes).To(HaveLen(3 - len(blocked)))
		for _, part := range failed {
			Expect(result.Error).To(ContainSubstring(part))
		}
		for _, change := range result.Changes {
			Expect(change.Name).To(BeARegularFile())
		}
		Expect(output).NotTo(ContainSubstring("complete!"))
		noNativeCalls()
	}, Entry("every file", []string{"panel.conf", "session.conf", "lxqt.conf"}, []string{"panel:", "session:", "Qt mouse settings:"}),
		Entry("first and last", []string{"panel.conf", "lxqt.conf"}, []string{"panel:", "Qt mouse settings:"}),
		Entry("middle", []string{"session.conf"}, []string{"session:"}))

	It("edits the profile offline even with DISPLAY set", func() {
		GinkgoT().Setenv("DISPLAY", ":123")
		image := imageFile(fixtures)
		_, err := runLXQt(plugin, "set-background", nil, LXQtItem{Path: image})
		Expect(err).NotTo(HaveOccurred())
		Expect(config("pcmanfm-qt", "lxqt", "settings.conf")).To(ContainSubstring("Wallpaper=" + qtString(image)))
		noNativeCalls()
	})
	It("restores from a console after logout", func() {
		existing()
		resp, err := runLXQt(plugin, "backup", nil)
		Expect(err).NotTo(HaveOccurred())
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: resp.Results[0].Changes[0].Name})
		Expect(err).NotTo(HaveOccurred())
	})
	It("skips X11 input settings on Wayland and keeps the environment", func() {
		GinkgoT().Setenv("XDG_SESSION_TYPE", "wayland")
		existing()
		Expect(os.WriteFile(filepath.Join(configDir, "lxqt/session.conf"), []byte("[Keyboard]\ndelay=732\n"), 0o600)).To(Succeed())
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := runLXQt(plugin, "configure", nil)
			Expect(err).NotTo(HaveOccurred())
		})
		Expect(output).To(ContainSubstring("Skipping X11"))
		Expect(config("lxqt", "session.conf")).To(Equal("[Keyboard]\ndelay=732\n\n[Environment]\nGTK_CSD=0\n"))
	})
	It("rejects Openbox on Wayland", func() {
		GinkgoT().Setenv("XDG_SESSION_TYPE", "wayland")
		_, err := runLXQt(plugin, "configure-openbox", nil)
		Expect(err).To(MatchError(ContainSubstring("Wayland")))
		Expect(filepath.Join(configDir, "openbox")).NotTo(BeADirectory())
	})
	DescribeTable("refuses unavailable components", func(program, command string) {
		removeFake(program)
		for _, dryRun := range []bool{true, false} {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).DryRun(dryRun).Build())
			Expect(err).To(MatchError(ContainSubstring(program + " is not installed")))
			if dryRun {
				Expect(filepath.Join(configDir, "lxqt")).NotTo(BeADirectory())
			}
		}
	}, Entry("Openbox", "openbox", "configure-openbox"), Entry("panel alone", "lxqt-panel", "configure-panel"), Entry("panel", "lxqt-panel", "configure"), Entry("session", "lxqt-session", "configure"))

	DescribeTable("only prints reload advice after a change", func(command, hint string) {
		for _, changed := range []bool{true, false} {
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := runLXQt(plugin, command, nil)
				Expect(err).NotTo(HaveOccurred())
			})
			Expect(strings.Contains(output, hint)).To(Equal(changed))
		}
	}, Entry("panel", "configure-panel", "Log out"), Entry("Openbox", "configure-openbox", "--reconfigure"))

	It("previews only archived folders and the safety copy when settings exist", func() {
		existing()
		resp, err := runLXQt(plugin, "backup", nil)
		Expect(err).NotTo(HaveOccurred())
		file := resp.Results[0].Changes[0].Name
		req := sdktest.NewRequest("restore").DryRun(true).Settings(LXQtSettings{BackupFile: file}).Build()
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Target).To(Equal(filepath.Dir(file)))
		Expect(desc.Actions[1].Target).To(Equal(filepath.Join(configDir, "lxqt")))
		empty := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_CONFIG_HOME", empty)
		resp, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Changes).To(HaveLen(1))
		Expect(resp.Results[0].Changes[0].Name).To(Equal(filepath.Join(empty, "lxqt")))
		entries, err := os.ReadDir(empty)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})

	It("rejects an unknown command without native calls", func() {
		_, err := runLXQt(plugin, "unknown", nil)
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		noNativeCalls()
	})

	It("requires an LXQt session without contacting a live desktop", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		_, err := runLXQt(plugin, "configure", nil)
		Expect(err).To(MatchError("LXQt desktop environment is not available on this system"))
		Expect(filepath.Join(configDir, "lxqt")).NotTo(BeADirectory())
		noNativeCalls()
	})

	DescribeTable("validates input before native calls",
		func(command string, settings *LXQtSettings, message string) {
			_, err := runLXQt(plugin, command, settings)
			Expect(err).To(MatchError(ContainSubstring(message)))
			noNativeCalls()
		},
		Entry("missing wallpaper", "set-background", nil, "please provide a path"),
		Entry("absent wallpaper", "set-background", &LXQtSettings{Wallpaper: "/nonexistent/wall.png"}, "wallpaper file not found"),
		Entry("missing theme", "apply-theme", nil, "please provide a theme name"),
		Entry("missing backup", "restore", nil, "please provide path to backup file"),
		Entry("absent backup", "restore", &LXQtSettings{BackupFile: "/nonexistent/backup.tar.gz"}, "backup file not found"),
	)

	It("validates the archive before asking for confirmation", func() {
		sdktest.ProvideStdin(GinkgoT(), "n\n")
		archive := fixture("bad.tar.gz", "not an archive")
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: archive})
			Expect(err).To(MatchError(ContainSubstring("invalid settings backup")))
		})
		Expect(output).NotTo(ContainSubstring("Continue?"))
	})
	DescribeTable("requires typed confirmation before restoring", func(mode string) {
		existing()
		file, err := folders().Backup(fixtures)
		Expect(err).NotTo(HaveOccurred())
		later := filepath.Join(configDir, "lxqt", "later")
		Expect(os.WriteFile(later, nil, 0o600)).To(Succeed())
		switch mode {
		case "unattended":
			GinkgoT().Setenv(sdk.UnattendedEnv, "1")
			sdktest.ProvideStdin(GinkgoT(), "y\n")
		case "closed":
			sdktest.CloseStdin(GinkgoT())
		case "empty":
			sdktest.ProvideStdin(GinkgoT(), "")
		}
		output := sdktest.CaptureStdout(GinkgoT(), func() { _, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: file}) })
		Expect(err).To(MatchError(And(ContainSubstring("typed confirmation"), ContainSubstring("terminal without --non-interactive"))))
		Expect(strings.Contains(output, "Continue?")).To(Equal(mode != "unattended"))
		Expect(later).To(BeARegularFile())
		noNativeCalls()
	}, Entry("unattended", "unattended"), Entry("closed stdin", "closed"), Entry("empty stdin", "empty"))
})

func fakeDesktop() {
	t := GinkgoT()
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("XDG_CONFIG_DIRS", t.TempDir())
	t.Setenv("XDG_DATA_DIRS", t.TempDir())
	t.Setenv("XDG_SESSION_DESKTOP", "")
	Expect(os.MkdirAll(filepath.Join(os.Getenv("XDG_DATA_HOME"), "lxqt", "themes", "dark"), 0o700)).To(Succeed())
}

func imageFile(dir string) string {
	path := filepath.Join(dir, "wall.png")
	root, err := os.OpenRoot(dir)
	Expect(err).NotTo(HaveOccurred())
	defer func() { _ = root.Close() }()
	f, err := root.OpenFile("wall.png", os.O_CREATE|os.O_WRONLY, 0o600)
	Expect(err).NotTo(HaveOccurred())
	Expect(png.Encode(f, image.NewRGBA(image.Rect(0, 0, 2, 2)))).To(Succeed())
	Expect(f.Close()).To(Succeed())
	return path
}
