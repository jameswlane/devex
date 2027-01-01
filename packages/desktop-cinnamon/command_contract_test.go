package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func TestCinnamonContracts(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Cinnamon command contract suite")
}

type desktopContract struct {
	command string
	routes  func()
	fails   func()
}

var cinnamonFakes = []string{"gsettings", "dconf", "cinnamon"}

// gset is the recorded call for `gsettings set schema key value`.
func gset(schema, key, value string) sdktest.Call {
	return sdktest.Call{Args: []string{"set", schema, key, value}}
}

func runCinnamon(plugin *CinnamonPlugin, command string, settings *CinnamonSettings, items ...CinnamonItem) (sdk.Response, error) {
	b := sdktest.NewRequest(command)
	if settings != nil {
		b = b.Settings(settings)
	}
	for _, item := range items {
		b = b.Item(item)
	}
	return sdktest.RunProvider(context.Background(), plugin, b.Build())
}

var _ = Describe("Cinnamon command contracts", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *CinnamonPlugin
		fixtures string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), cinnamonFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "X-Cinnamon")
		fixtures = GinkgoT().TempDir()
		plugin = NewCinnamonPlugin()
	})

	noNativeCalls := func() {
		for _, fake := range append([]string{"sudo"}, cinnamonFakes...) {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	}
	fixture := func(name, content string) string {
		path := filepath.Join(fixtures, name)
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}
	fail := func(command string, args ...string) {
		recorder.Script(command, args, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
	}

	configureCalls := []sdktest.Call{
		gset("org.cinnamon", "panel-height", "32"),
		gset("org.cinnamon", "panel-zone-text-sizes", "{'left': 0, 'center': 0, 'right': 0}"),
		gset("org.cinnamon.desktop.interface", "clock-show-seconds", "false"),
		gset("org.cinnamon.desktop.interface", "clock-show-date", "true"),
		gset("org.cinnamon.desktop.wm.preferences", "button-layout", "close,minimize,maximize:menu"),
		gset("org.cinnamon.desktop.wm.preferences", "titlebar-font", "Sans Bold 10"),
		gset("org.cinnamon.theme", "name", "cinnamon"),
		gset("org.cinnamon.desktop.interface", "gtk-theme", "Mint-Y"),
		gset("org.cinnamon.desktop.interface", "icon-theme", "Mint-Y"),
		gset("org.cinnamon.desktop.sound", "event-sounds", "false"),
	}
	panelCalls := []sdktest.Call{
		gset("org.cinnamon", "panel-height", "32"),
		gset("org.cinnamon", "panel-edit-mode", "false"),
		gset("org.cinnamon", "panel-autohide", "false"),
		gset("org.cinnamon", "panel-zone-icon-sizes", "{'left': 24, 'center': 24, 'right': 24}"),
	}

	contracts := []desktopContract{
		{
			command: "configure",
			routes: func() {
				resp, err := runCinnamon(plugin, "configure", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(HaveLen(len(configureCalls)))
				Expect(recorder.Calls("gsettings")).To(Equal(configureCalls))
			},
			fails: func() {
				// Configuration is best-effort: a failed key is reported and the rest still apply.
				fail("gsettings", "set", "org.cinnamon.desktop.interface", "gtk-theme", "Mint-Y")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runCinnamon(plugin, "configure", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to set org.cinnamon.desktop.interface.gtk-theme: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(Equal(configureCalls))
			},
		},
		{
			command: "set-background",
			routes: func() {
				wallpaper := fixture("wall.png", "image")
				_, err := runCinnamon(plugin, "set-background", &CinnamonSettings{Wallpaper: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.cinnamon.desktop.background", "picture-uri", "file://"+wallpaper),
					gset("org.cinnamon.desktop.background", "picture-options", "zoom"),
				}))
			},
			fails: func() {
				wallpaper := fixture("wall.png", "image")
				fail("gsettings", "set", "org.cinnamon.desktop.background", "picture-uri", "file://"+wallpaper)
				_, err := runCinnamon(plugin, "set-background", &CinnamonSettings{Wallpaper: wallpaper})
				Expect(err).To(MatchError("failed to set wallpaper: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(HaveLen(1))
			},
		},
		{
			command: "configure-panel",
			routes: func() {
				_, err := runCinnamon(plugin, "configure-panel", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal(panelCalls))
			},
			fails: func() {
				fail("gsettings", "set", "org.cinnamon", "panel-autohide", "false")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runCinnamon(plugin, "configure-panel", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to set org.cinnamon.panel-autohide: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(Equal(panelCalls))
			},
		},
		{
			command: "install-applets",
			routes: func() {
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runCinnamon(plugin, "install-applets", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("1. weather@mockturtl - Weather applet with forecasts"))
				noNativeCalls()
			},
			fails: func() {
				shell, err := exec.LookPath("cinnamon")
				Expect(err).NotTo(HaveOccurred())
				Expect(os.Remove(shell)).To(Succeed())
				_, err = runCinnamon(plugin, "install-applets", nil)
				Expect(err).To(MatchError("cinnamon command not found"))
				noNativeCalls()
			},
		},
		{
			command: "apply-theme",
			routes: func() {
				_, err := runCinnamon(plugin, "apply-theme", &CinnamonSettings{Theme: "Mint-Y-Dark"})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.cinnamon.desktop.interface", "gtk-theme", "Mint-Y-Dark"),
					gset("org.cinnamon.theme", "name", "Mint-Y-Dark"),
				}))
				recorder.Reset()
				_, err = runCinnamon(plugin, "apply-theme", nil, CinnamonItem{Theme: "Papirus-Icons"})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.cinnamon.desktop.interface", "gtk-theme", "Papirus-Icons"),
					gset("org.cinnamon.desktop.interface", "icon-theme", "Papirus-Icons"),
					gset("org.cinnamon.theme", "name", "Papirus-Icons"),
				}))
			},
			fails: func() {
				fail("gsettings", "set", "org.cinnamon.desktop.interface", "gtk-theme", "Mint-Y-Dark")
				_, err := runCinnamon(plugin, "apply-theme", &CinnamonSettings{Theme: "Mint-Y-Dark"})
				Expect(err).To(MatchError("failed to set GTK theme: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(HaveLen(1))
			},
		},
		{
			command: "backup",
			routes: func() {
				recorder.Script("dconf", []string{"dump", "/org/cinnamon/"}, sdktest.Response{Stdout: "[/]\npanel-height=32\n"})
				_, err := runCinnamon(plugin, "backup", &CinnamonSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("dconf")).To(Equal([]sdktest.Call{{Args: []string{"dump", "/org/cinnamon/"}}}))
				backups, err := filepath.Glob(filepath.Join(fixtures, "cinnamon-settings-*.conf"))
				Expect(err).NotTo(HaveOccurred())
				Expect(backups).To(HaveLen(1))
				Expect(os.ReadFile(backups[0])).To(BeEquivalentTo("[/]\npanel-height=32\n"))

				_, err = runCinnamon(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				defaults, err := filepath.Glob(filepath.Join(sdk.PathsForHome("").Backups(), "cinnamon", "cinnamon-settings-*.conf"))
				Expect(err).NotTo(HaveOccurred())
				Expect(defaults).To(HaveLen(1))
				Expect(defaults[0]).To(HavePrefix(os.Getenv("HOME")))
			},
			fails: func() {
				fail("dconf", "dump", "/org/cinnamon/")
				_, err := runCinnamon(plugin, "backup", &CinnamonSettings{BackupDir: fixtures})
				Expect(err).To(MatchError("failed to dump dconf settings: exit status 42"))
				Expect(filepath.Glob(filepath.Join(fixtures, "cinnamon-settings-*"))).To(BeEmpty())
			},
		},
		{
			command: "restore",
			routes: func() {
				// The backup bytes, including blank lines and the final newline, reach dconf load.
				content := "[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n\n[org/gnome/shell]\nfavorite-apps=['org.gnome.Terminal.desktop']\n"
				backup := fixture("backup.conf", content)
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				recorder.CaptureStdin("dconf", []string{"load", "/org/cinnamon/"})
				_, err := runCinnamon(plugin, "restore", &CinnamonSettings{BackupFile: backup})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("dconf")).To(Equal([]sdktest.Call{{Args: []string{"load", "/org/cinnamon/"}}}))
				Expect(recorder.Stdin("dconf", []string{"load", "/org/cinnamon/"})).To(Equal([]string{content}))
			},
			fails: func() {
				backup := fixture("backup.conf", "[/]\n")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				fail("dconf", "load", "/org/cinnamon/")
				_, err := runCinnamon(plugin, "restore", &CinnamonSettings{BackupFile: backup})
				Expect(err).To(MatchError("failed to restore dconf settings: exit status 42"))
			},
		},
	}

	It("declares protocol v2 metadata", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"cinnamon"}))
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
		It("routes "+contract.command+" with its current native dispatch", contract.routes)
		It("reports native failures from "+contract.command, contract.fails)
	}

	It("honors dry_run without running native commands", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("configure").DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		noNativeCalls()
	})

	It("describes configure without running native commands", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("configure").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Plugin).To(Equal("desktop-cinnamon"))
		Expect(desc.Actions).To(HaveLen(len(configureCalls)))
		noNativeCalls()
	})

	// Complete-failure policy (#157, #303): a configure operation's settings are
	// independent and best-effort, so failed keys are warned about and the rest
	// still apply; the operation fails only when no setting applied at all.
	DescribeTable("fails when every settings write fails",
		func(command, operation string, calls func() []sdktest.Call) {
			recorder.Fallback("gsettings", sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = plugin.ExecuteRequest(context.Background(), sdk.NewRequest(command), nil)
			})
			Expect(err).To(MatchError(HavePrefix(fmt.Sprintf("%s applied no settings: all %d writes failed: exit status 42", operation, len(calls())))))
			// The native failure is wrapped, so the plugin exits with its status.
			Expect(sdk.ExitStatus(err)).To(Equal(42))
			Expect(output).NotTo(ContainSubstring("configuration complete!"))
			Expect(recorder.Calls("gsettings")).To(Equal(calls()))
		},
		Entry("configure", "configure", "cinnamon configuration", func() []sdktest.Call { return configureCalls }),
		Entry("configure-panel", "configure-panel", "cinnamon panel configuration", func() []sdktest.Call { return panelCalls }),
	)

	// The rest of an operation's commands fail once it is cancelled, which must
	// not pass for the partial success of a best-effort write.
	DescribeTable("fails when cancelled after the first write",
		func(command, success string, request func() sdk.Request) {
			req := request()
			ctx := recorder.CancelAfter("gsettings")
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = plugin.ExecuteRequest(ctx, req, nil)
			})
			Expect(err).To(HaveOccurred())
			Expect(output).NotTo(ContainSubstring(success))
			Expect(recorder.Calls("gsettings")).To(HaveLen(1))
		},
		Entry("configure", "configure", "complete!", func() sdk.Request { return sdk.NewRequest("configure") }),
		Entry("configure-panel", "configure-panel", "complete!", func() sdk.Request { return sdk.NewRequest("configure-panel") }),
		Entry("apply-theme", "apply-theme", "applied successfully", func() sdk.Request {
			return sdktest.NewRequest("apply-theme").Settings(&CinnamonSettings{Theme: "Arc-Dark"}).Build()
		}),
		Entry("set-background", "set-background", "✓ Wallpaper set to", func() sdk.Request {
			return sdktest.NewRequest("set-background").Settings(&CinnamonSettings{Wallpaper: fixture("wall.png", "image")}).Build()
		}),
	)

	DescribeTable("succeeds when a single settings write applies",
		func(command string, calls func() []sdktest.Call) {
			all := calls()
			for _, call := range all[:len(all)-1] {
				recorder.Script("gsettings", call.Args, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			}
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = runCinnamon(plugin, command, nil)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("onfiguration complete!"))
			Expect(recorder.Calls("gsettings")).To(Equal(all))
		},
		Entry("configure", "configure", func() []sdktest.Call { return configureCalls }),
		Entry("configure-panel", "configure-panel", func() []sdktest.Call { return panelCalls }),
	)

	It("rejects an unknown command without native calls", func() {
		_, err := runCinnamon(plugin, "unknown", nil)
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		noNativeCalls()
	})

	It("requires a Cinnamon session without contacting a live desktop", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		_, err := runCinnamon(plugin, "configure", nil)
		Expect(err).To(MatchError("cinnamon desktop environment is not available on this system"))
		noNativeCalls()
	})

	DescribeTable("validates input before native calls",
		func(command string, settings *CinnamonSettings, message string) {
			_, err := runCinnamon(plugin, command, settings)
			Expect(err).To(MatchError(ContainSubstring(message)))
			noNativeCalls()
		},
		Entry("missing wallpaper", "set-background", nil, "please provide a path"),
		Entry("absent wallpaper", "set-background", &CinnamonSettings{Wallpaper: "/nonexistent/wall.png"}, "wallpaper file not found"),
		Entry("missing theme", "apply-theme", nil, "please provide a theme name"),
		Entry("missing backup", "restore", nil, "please provide path to backup file"),
		Entry("absent backup", "restore", &CinnamonSettings{BackupFile: "/nonexistent/backup.conf"}, "backup file not found"),
	)

	It("does not restore when the confirmation is declined, unreadable, or unattended", func() {
		backup := fixture("backup.conf", "[/]\n")
		sdktest.ProvideStdin(GinkgoT(), "\n")
		_, err := runCinnamon(plugin, "restore", &CinnamonSettings{BackupFile: backup})
		Expect(err).NotTo(HaveOccurred())
		sdktest.CloseStdin(GinkgoT())
		_, err = runCinnamon(plugin, "restore", &CinnamonSettings{BackupFile: backup})
		Expect(err).To(MatchError(sdk.ErrRestoreConfirmationRequired.Error()))
		GinkgoT().Setenv(sdk.UnattendedEnv, "1")
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runCinnamon(plugin, "restore", &CinnamonSettings{BackupFile: backup})
		Expect(err).To(MatchError(sdk.ErrRestoreConfirmationRequired.Error()))
		noNativeCalls()
	})
})
