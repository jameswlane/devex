package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func TestBudgieContracts(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Budgie command contract suite")
}

type desktopContract struct {
	command string
	routes  func()
	fails   func()
}

var budgieFakes = []string{"gsettings", "dconf", "budgie-panel"}

// gset is the recorded call for `gsettings set schema key value`.
func gset(schema, key, value string) sdktest.Call {
	return sdktest.Call{Args: []string{"set", schema, key, value}}
}

func runBudgie(plugin *BudgiePlugin, command string, settings *BudgieSettings, items ...BudgieItem) (sdk.Response, error) {
	b := sdktest.NewRequest(command)
	if settings != nil {
		b = b.Settings(settings)
	}
	for _, item := range items {
		b = b.Item(item)
	}
	return sdktest.RunProvider(context.Background(), plugin, b.Build())
}

var _ = Describe("Budgie command contracts", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *BudgiePlugin
		fixtures string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), budgieFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "Budgie:GNOME")
		fixtures = GinkgoT().TempDir()
		plugin = NewBudgiePlugin()
	})

	noNativeCalls := func() {
		for _, fake := range append([]string{"sudo"}, budgieFakes...) {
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
		gset("com.solus-project.budgie-panel", "dark-theme", "true"),
		gset("com.solus-project.budgie-panel", "builtin-theme", "true"),
		gset("org.gnome.desktop.interface", "clock-show-seconds", "false"),
		gset("org.gnome.desktop.interface", "clock-show-date", "true"),
		gset("org.gnome.desktop.interface", "show-battery-percentage", "true"),
		gset("org.gnome.desktop.wm.preferences", "button-layout", "appmenu:minimize,maximize,close"),
		gset("org.gnome.desktop.wm.preferences", "titlebar-uses-system-font", "true"),
		gset("org.gnome.desktop.interface", "gtk-theme", "Arc-Dark"),
		gset("org.gnome.desktop.interface", "icon-theme", "Arc"),
		gset("org.gnome.desktop.interface", "cursor-theme", "Adwaita"),
		gset("org.gnome.desktop.sound", "event-sounds", "false"),
		gset("com.solus-project.budgie-raven", "show-power-strip", "true"),
		gset("com.solus-project.budgie-raven", "show-calendar-widget", "true"),
		gset("com.solus-project.budgie-raven", "show-sound-output-widget", "true"),
	}
	panelCalls := []sdktest.Call{
		gset("com.solus-project.budgie-panel", "dark-theme", "true"),
		gset("com.solus-project.budgie-panel", "builtin-theme", "true"),
		gset("com.solus-project.budgie-panel", "migration-level", "1"),
	}

	contracts := []desktopContract{
		{
			command: "configure",
			routes: func() {
				resp, err := runBudgie(plugin, "configure", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(HaveLen(len(configureCalls)))
				Expect(recorder.Calls("gsettings")).To(Equal(configureCalls))
			},
			fails: func() {
				// Configuration is best-effort: a failed key is reported and the rest still apply.
				fail("gsettings", "set", "org.gnome.desktop.interface", "gtk-theme", "Arc-Dark")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runBudgie(plugin, "configure", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to set org.gnome.desktop.interface.gtk-theme: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(Equal(configureCalls))
			},
		},
		{
			command: "set-background",
			routes: func() {
				wallpaper := fixture("wall.png", "image")
				_, err := runBudgie(plugin, "set-background", &BudgieSettings{Wallpaper: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				uri := "file://" + wallpaper
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.gnome.desktop.background", "picture-uri", uri),
					gset("org.gnome.desktop.background", "picture-uri-dark", uri),
					gset("org.gnome.desktop.background", "picture-options", "zoom"),
				}))
			},
			fails: func() {
				wallpaper := fixture("wall.png", "image")
				fail("gsettings", "set", "org.gnome.desktop.background", "picture-uri", "file://"+wallpaper)
				_, err := runBudgie(plugin, "set-background", &BudgieSettings{Wallpaper: wallpaper})
				Expect(err).To(MatchError("failed to set wallpaper: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(HaveLen(1))
			},
		},
		{
			command: "configure-panel",
			routes: func() {
				_, err := runBudgie(plugin, "configure-panel", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal(panelCalls))
			},
			fails: func() {
				fail("gsettings", "set", "com.solus-project.budgie-panel", "dark-theme", "true")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runBudgie(plugin, "configure-panel", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to set com.solus-project.budgie-panel.dark-theme: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(Equal(panelCalls))
			},
		},
		{
			command: "install-applets",
			routes: func() {
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runBudgie(plugin, "install-applets", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("1. WeatherShow - Weather information applet"))
				noNativeCalls()
			},
			fails: func() {
				panel, err := exec.LookPath("budgie-panel")
				Expect(err).NotTo(HaveOccurred())
				Expect(os.Remove(panel)).To(Succeed())
				_, err = runBudgie(plugin, "install-applets", nil)
				Expect(err).To(MatchError("budgie-panel command not found"))
				noNativeCalls()
			},
		},
		{
			command: "apply-theme",
			routes: func() {
				_, err := runBudgie(plugin, "apply-theme", &BudgieSettings{Theme: "Arc-Dark"})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.gnome.desktop.interface", "gtk-theme", "Arc-Dark"),
					gset("com.solus-project.budgie-panel", "dark-theme", "true"),
				}))
				recorder.Reset()
				_, err = runBudgie(plugin, "apply-theme", nil, BudgieItem{Theme: "Papirus-Icons"})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.gnome.desktop.interface", "gtk-theme", "Papirus-Icons"),
					gset("org.gnome.desktop.interface", "icon-theme", "Papirus-Icons"),
					gset("com.solus-project.budgie-panel", "dark-theme", "false"),
				}))
			},
			fails: func() {
				fail("gsettings", "set", "org.gnome.desktop.interface", "gtk-theme", "Arc-Dark")
				_, err := runBudgie(plugin, "apply-theme", &BudgieSettings{Theme: "Arc-Dark"})
				Expect(err).To(MatchError("failed to set GTK theme: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(HaveLen(1))
			},
		},
		{
			command: "backup",
			routes: func() {
				recorder.Script("dconf", []string{"dump", "/com/solus-project/budgie-panel/"}, sdktest.Response{Stdout: "[/]\ndark-theme=true\n"})
				_, err := runBudgie(plugin, "backup", &BudgieSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("dconf")).To(Equal([]sdktest.Call{{Args: []string{"dump", "/com/solus-project/budgie-panel/"}}}))
				backups, err := filepath.Glob(filepath.Join(fixtures, "budgie-settings-*.conf"))
				Expect(err).NotTo(HaveOccurred())
				Expect(backups).To(HaveLen(1))
				Expect(os.ReadFile(backups[0])).To(BeEquivalentTo("[/]\ndark-theme=true\n"))

				recorder.Reset()
				_, err = runBudgie(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				defaults, err := filepath.Glob(filepath.Join(sdk.PathsForHome("").Backups(), "budgie", "budgie-settings-*.conf"))
				Expect(err).NotTo(HaveOccurred())
				Expect(defaults).To(HaveLen(1))
				Expect(defaults[0]).To(HavePrefix(os.Getenv("HOME")))
			},
			fails: func() {
				fail("dconf", "dump", "/com/solus-project/budgie-panel/")
				_, err := runBudgie(plugin, "backup", &BudgieSettings{BackupDir: fixtures})
				Expect(err).To(MatchError("failed to dump dconf settings: exit status 42"))
				Expect(filepath.Glob(filepath.Join(fixtures, "budgie-settings-*"))).To(BeEmpty())
			},
		},
		{
			command: "restore",
			routes: func() {
				// The backup bytes, including blank lines and the final newline, reach dconf load.
				content := "[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n\n[org/gnome/shell]\nfavorite-apps=['org.gnome.Terminal.desktop']\n"
				backup := fixture("backup.conf", content)
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				recorder.CaptureStdin("dconf", []string{"load", "/com/solus-project/budgie-panel/"})
				_, err := runBudgie(plugin, "restore", &BudgieSettings{BackupFile: backup})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("dconf")).To(Equal([]sdktest.Call{{Args: []string{"load", "/com/solus-project/budgie-panel/"}}}))
				Expect(recorder.Stdin("dconf", []string{"load", "/com/solus-project/budgie-panel/"})).To(Equal([]string{content}))
			},
			fails: func() {
				backup := fixture("backup.conf", "[/]\n")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				fail("dconf", "load", "/com/solus-project/budgie-panel/")
				_, err := runBudgie(plugin, "restore", &BudgieSettings{BackupFile: backup})
				Expect(err).To(MatchError("failed to restore dconf settings: exit status 42"))
			},
		},
	}

	It("declares protocol v2 metadata", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"budgie"}))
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
		Expect(desc.Plugin).To(Equal("desktop-budgie"))
		Expect(desc.Actions).To(HaveLen(len(configureCalls)))
		noNativeCalls()
	})

	// #303: configure operations are best-effort per key but fail when no key applied.
	DescribeTable("fails when every settings write fails",
		func(command, message string, calls func() []sdktest.Call) {
			recorder.Fallback("gsettings", sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = plugin.ExecuteRequest(context.Background(), sdk.NewRequest(command), nil)
			})
			Expect(err).To(MatchError(message))
			// The native failure is wrapped, so the plugin exits with its status.
			Expect(sdk.ExitStatus(err)).To(Equal(42))
			Expect(output).To(ContainSubstring("Warning: Failed to set com.solus-project.budgie-panel.dark-theme: exit status 42"))
			Expect(output).NotTo(ContainSubstring("complete!"))
			Expect(recorder.Calls("gsettings")).To(Equal(calls()))
		},
		Entry("configure", "configure", "budgie configuration applied no settings: all 14 writes failed: exit status 42", func() []sdktest.Call { return configureCalls }),
		Entry("configure-panel", "configure-panel", "budgie panel configuration applied no settings: all 3 writes failed: exit status 42", func() []sdktest.Call { return panelCalls }),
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
			return sdktest.NewRequest("apply-theme").Settings(&BudgieSettings{Theme: "Arc-Dark"}).Build()
		}),
		Entry("set-background", "set-background", "✓ Wallpaper set to", func() sdk.Request {
			return sdktest.NewRequest("set-background").Settings(&BudgieSettings{Wallpaper: fixture("wall.png", "image")}).Build()
		}),
	)

	DescribeTable("succeeds when a single settings write applies",
		func(command string, calls func() []sdktest.Call) {
			all := calls()
			for _, call := range all[:len(all)-1] {
				fail("gsettings", call.Args...)
			}
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = runBudgie(plugin, command, nil)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("complete!"))
			Expect(recorder.Calls("gsettings")).To(Equal(all))
		},
		Entry("configure", "configure", func() []sdktest.Call { return configureCalls }),
		Entry("configure-panel", "configure-panel", func() []sdktest.Call { return panelCalls }),
	)

	It("rejects an unknown command without native calls", func() {
		_, err := runBudgie(plugin, "unknown", nil)
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		noNativeCalls()
	})

	It("requires a Budgie session without contacting a live desktop", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		_, err := runBudgie(plugin, "configure", nil)
		Expect(err).To(MatchError("budgie desktop environment is not available on this system"))
		noNativeCalls()
	})

	DescribeTable("validates input before native calls",
		func(command string, settings *BudgieSettings, message string) {
			_, err := runBudgie(plugin, command, settings)
			Expect(err).To(MatchError(ContainSubstring(message)))
			noNativeCalls()
		},
		Entry("missing wallpaper", "set-background", nil, "please provide a path"),
		Entry("absent wallpaper", "set-background", &BudgieSettings{Wallpaper: "/nonexistent/wall.png"}, "wallpaper file not found"),
		Entry("missing theme", "apply-theme", nil, "please provide a theme name"),
		Entry("missing backup", "restore", nil, "please provide path to backup file"),
		Entry("absent backup", "restore", &BudgieSettings{BackupFile: "/nonexistent/backup.conf"}, "backup file not found"),
	)

	It("does not restore when the confirmation is declined, unreadable, or unattended", func() {
		backup := fixture("backup.conf", "[/]\n")
		sdktest.ProvideStdin(GinkgoT(), "n\n")
		_, err := runBudgie(plugin, "restore", &BudgieSettings{BackupFile: backup})
		Expect(err).NotTo(HaveOccurred())
		sdktest.CloseStdin(GinkgoT())
		_, err = runBudgie(plugin, "restore", &BudgieSettings{BackupFile: backup})
		Expect(err).To(MatchError(sdk.ErrRestoreConfirmationRequired.Error()))
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("restore").Unattended(true).Settings(&BudgieSettings{BackupFile: backup}).Build())
		Expect(err).To(MatchError(sdk.ErrRestoreConfirmationRequired.Error()))
		noNativeCalls()
	})
})
