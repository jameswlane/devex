package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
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

var lxqtFakes = []string{"lxqt-config", "pcmanfm-qt", "tar"}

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
		content, err := os.ReadFile(filepath.Join(append([]string{configDir}, parts...)...))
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
				Expect(config("lxqt", "panel.conf")).To(ContainSubstring("plugins=mainmenu, taskbar, tray, clock"))
				Expect(config("lxqt", "desktop.conf")).To(ContainSubstring("wallpaperMode=stretch"))
				Expect(config("lxqt", "session.conf")).To(ContainSubstring("[Keyboard]\ndelay=500"))
				noNativeCalls()
			},
			fails: func() {
				block("lxqt")
				_, err := runLXQt(plugin, "configure", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to create config directory")))
				noNativeCalls()
			},
		},
		{
			command: "set-background",
			routes: func() {
				wallpaper := fixture("wall.png", "image")
				_, err := runLXQt(plugin, "set-background", &LXQtSettings{Wallpaper: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("pcmanfm-qt")).To(Equal([]sdktest.Call{{Args: []string{"--set-wallpaper", wallpaper}}}))

				// Without pcmanfm-qt the wallpaper is written to LXQt's desktop configuration.
				recorder.Reset()
				removeFake("pcmanfm-qt")
				existing()
				_, err = runLXQt(plugin, "set-background", nil, LXQtItem{Path: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("lxqt", "desktop.conf")).To(Equal("[General]\nwallpaper=" + wallpaper + "\nwallpaperMode=stretch\n"))
				Expect(recorder.Calls("tar")).To(BeEmpty())
			},
			fails: func() {
				wallpaper := fixture("wall.png", "image")
				recorder.Script("pcmanfm-qt", []string{"--set-wallpaper", wallpaper}, sdktest.Response{ExitCode: 42})
				_, err := runLXQt(plugin, "set-background", &LXQtSettings{Wallpaper: wallpaper})
				Expect(err).To(MatchError("failed to set wallpaper: exit status 42"))
				removeFake("pcmanfm-qt")
				block("lxqt")
				_, err = runLXQt(plugin, "set-background", &LXQtSettings{Wallpaper: wallpaper})
				Expect(err).To(MatchError(ContainSubstring("failed to update desktop config")))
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
				Expect(config("openbox", "lxqt-rc.xml")).To(ContainSubstring("<name>Clearlooks</name>"))
				noNativeCalls()
			},
			fails: func() {
				block("openbox")
				_, err := runLXQt(plugin, "configure-openbox", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to create openbox config directory")))
				noNativeCalls()
			},
		},
		{
			command: "apply-theme",
			routes: func() {
				existing()
				_, err := runLXQt(plugin, "apply-theme", &LXQtSettings{Theme: "Kvantum"})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("lxqt", "session.conf")).To(Equal("[Qt]\nstyle=Kvantum\n\n[General]\ntheme=Kvantum\n"))
				noNativeCalls()
			},
			fails: func() {
				block("lxqt")
				_, err := runLXQt(plugin, "apply-theme", &LXQtSettings{Theme: "Kvantum"})
				Expect(err).To(MatchError(ContainSubstring("failed to apply theme")))
				noNativeCalls()
			},
		},
		{
			command: "backup",
			routes: func() {
				_, err := runLXQt(plugin, "backup", &LXQtSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				calls := recorder.Calls("tar")
				Expect(calls).To(HaveLen(1))
				Expect(calls[0].ElevationRequested).To(BeFalse())
				Expect(calls[0].Args).To(HaveLen(6))
				Expect(calls[0].Args[0]).To(Equal("-czf"))
				Expect(filepath.Dir(calls[0].Args[1])).To(Equal(fixtures))
				Expect(filepath.Base(calls[0].Args[1])).To(MatchRegexp(`^lxqt-settings-\d{4}-\d{2}-\d{2}-\d{6}\.tar\.gz$`))
				Expect(calls[0].Args[2:]).To(Equal([]string{"-C", configDir, "lxqt", "openbox"}))

				recorder.Reset()
				_, err = runLXQt(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(filepath.Dir(recorder.Calls("tar")[0].Args[1])).To(Equal(filepath.Join(sdk.PathsForHome("").Backups(), "lxqt")))
				Expect(recorder.Calls("tar")[0].Args[1]).To(HavePrefix(os.Getenv("HOME")))
			},
			fails: func() {
				// The archive argv embeds the current time; the routes spec pins it, so any tar
				// invocation fails here.
				recorder.Fallback("tar", sdktest.Response{ExitCode: 42, Stderr: "tar failed\n"})
				_, err := runLXQt(plugin, "backup", &LXQtSettings{BackupDir: fixtures})
				Expect(err).To(MatchError("failed to create backup: exit status 42"))
				Expect(recorder.Calls("tar")).To(HaveLen(1))
			},
		},
		{
			command: "restore",
			routes: func() {
				backup := fixture("backup.tar.gz", "archive")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				_, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: backup})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("tar")).To(Equal([]sdktest.Call{{Args: []string{"-xzf", backup, "-C", configDir}}}))
			},
			fails: func() {
				backup := fixture("backup.tar.gz", "archive")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				recorder.Script("tar", []string{"-xzf", backup, "-C", configDir}, sdktest.Response{ExitCode: 42})
				_, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: backup})
				Expect(err).To(MatchError("failed to restore settings: exit status 42"))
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

	// Complete-failure policy (#157): configure writes its sections independently
	// and best-effort, failing only when no section could be written.
	Describe("configure section writes", func() {
		sections := []string{"panel.conf", "desktop.conf", "session.conf"}
		// A directory where a section file belongs makes that write fail.
		blockSection := func(name string) {
			Expect(os.MkdirAll(filepath.Join(filepath.Join(configDir, "lxqt"), name), 0o700)).To(Succeed())
		}

		It("fails when every section write fails", func() {
			for _, section := range sections {
				blockSection(section)
			}
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = plugin.ExecuteRequest(context.Background(), sdk.NewRequest("configure"), nil)
			})
			Expect(err).To(MatchError(HavePrefix("lxqt configuration applied no settings: all 3 writes failed: open " + filepath.Join(filepath.Join(configDir, "lxqt"), sections[0]))))
			Expect(errors.Is(err, syscall.EISDIR)).To(BeTrue())
			Expect(output).To(ContainSubstring("Warning: Failed to configure panel"))
			Expect(output).NotTo(ContainSubstring("configuration complete!"))
			noNativeCalls()
		})

		It("succeeds with a warning when only some sections are written", func() {
			blockSection(sections[0])
			blockSection(sections[1])
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = runLXQt(plugin, "configure", nil)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Warning: Failed to configure panel"))
			Expect(output).To(ContainSubstring("Warning: Failed to configure desktop"))
			Expect(output).To(ContainSubstring("configuration complete!"))
			Expect(filepath.Join(filepath.Join(configDir, "lxqt"), sections[2])).To(BeARegularFile())
			noNativeCalls()
		})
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

	It("does not restore when the confirmation is declined or unreadable", func() {
		backup := fixture("backup.tar.gz", "archive")
		sdktest.ProvideStdin(GinkgoT(), "n\n")
		_, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: backup})
		Expect(err).NotTo(HaveOccurred())
		sdktest.CloseStdin(GinkgoT())
		_, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: backup})
		Expect(err).To(HaveOccurred())
		noNativeCalls()
	})
})
