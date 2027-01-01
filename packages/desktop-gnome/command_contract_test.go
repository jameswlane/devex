package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// argvOf drops elevation so a spec can pin argv without endorsing privilege.
func argvOf(calls []sdktest.Call) [][]string {
	argv := make([][]string, 0, len(calls))
	for _, call := range calls {
		argv = append(argv, call.Args)
	}
	return argv
}

type desktopContract struct {
	command string
	routes  func()
	fails   func()
}

var gnomeFakes = []string{"gsettings", "dconf", "gnome-extensions", "apt-get", "dnf", "pacman", "zypper", "fc-cache"}

// gset is the recorded call for `gsettings set schema key value`.
func gset(schema, key, value string) sdktest.Call {
	return sdktest.Call{Args: []string{"set", schema, key, value}}
}

var defaultGNOMEFonts = []string{
	"fonts-firacode", "fonts-jetbrains-mono", "fonts-hack",
	"fonts-inconsolata", "fonts-cascadia-code", "fonts-ubuntu", "fonts-liberation",
}

func runGNOME(plugin *GNOMEPlugin, command string, settings map[string]any, items ...string) (sdk.Response, error) {
	b := sdktest.NewRequest(command)
	if len(settings) > 0 {
		b = b.Settings(settings)
	}
	for _, item := range items {
		b = b.Item(GNOMEItem{ID: item})
	}
	return sdktest.RunProvider(context.Background(), plugin, b.Build())
}

var _ = Describe("GNOME command contracts", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *GNOMEPlugin
		fixtures string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), gnomeFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
		fixtures = GinkgoT().TempDir()
		plugin = NewGNOMEPlugin()
	})

	noNativeCalls := func() {
		for _, fake := range append([]string{"sudo"}, gnomeFakes...) {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	}
	fixture := func(name, content string) string {
		path := filepath.Join(fixtures, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}
	fail := func(command string, args ...string) {
		recorder.Script(command, args, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
	}
	removeFake := func(name string) {
		path, err := exec.LookPath(name)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(path)).To(Succeed())
	}

	configureCalls := []sdktest.Call{
		gset("org.gnome.desktop.wm.preferences", "button-layout", "close,minimize,maximize:appmenu"),
		gset("org.gnome.desktop.interface", "enable-hot-corners", "true"),
		gset("org.gnome.desktop.interface", "clock-show-weekday", "true"),
		gset("org.gnome.desktop.peripherals.touchpad", "natural-scroll", "true"),
		gset("org.gnome.desktop.peripherals.touchpad", "tap-to-click", "true"),
		gset("org.gnome.desktop.interface", "show-battery-percentage", "true"),
		gset("org.gnome.desktop.interface", "locate-pointer", "true"),
		gset("org.gnome.desktop.interface", "color-scheme", "prefer-dark"),
	}
	dockCalls := []sdktest.Call{
		gset("org.gnome.shell.extensions.dash-to-dock", "dock-position", "BOTTOM"),
		gset("org.gnome.shell.extensions.dash-to-dock", "dash-max-icon-size", "48"),
		gset("org.gnome.shell.extensions.dash-to-dock", "click-action", "minimize"),
		gset("org.gnome.shell.extensions.dash-to-dock", "show-trash", "true"),
		gset("org.gnome.shell.extensions.dash-to-dock", "show-mounts", "true"),
		gset("org.gnome.shell.extensions.dash-to-dock", "show-apps-at-top", "true"),
		gset("org.gnome.shell.extensions.dash-to-dock", "animate", "true"),
		gset("org.gnome.shell.extensions.dash-to-dock", "autohide", "true"),
		gset("org.gnome.shell.extensions.dash-to-dock", "intellihide", "false"),
	}
	fontCalls := func(monospace string) []sdktest.Call {
		return []sdktest.Call{
			gset("org.gnome.desktop.interface", "font-name", "Ubuntu 11"),
			gset("org.gnome.desktop.interface", "document-font-name", "Sans 11"),
			gset("org.gnome.desktop.interface", "monospace-font-name", monospace),
			gset("org.gnome.desktop.wm.preferences", "titlebar-font", "Ubuntu Bold 11"),
			gset("org.gnome.desktop.interface", "font-antialiasing", "rgba"),
			gset("org.gnome.desktop.interface", "font-hinting", "slight"),
		}
	}
	themeQueries := []sdktest.Call{
		{Args: []string{"get", "org.gnome.desktop.interface", "gtk-theme"}},
		{Args: []string{"get", "org.gnome.desktop.interface", "icon-theme"}},
		{Args: []string{"get", "org.gnome.shell.extensions.user-theme", "name"}},
	}

	contracts := []desktopContract{
		{command: "describe", routes: func() {
			var resp sdk.Response
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				var err error
				resp, err = runGNOME(plugin, "describe", nil)
				Expect(err).NotTo(HaveOccurred())
			})
			// The plan travels only as result data; devex prints it once.
			Expect(output).To(BeEmpty())
			Expect(resp.Results).To(HaveLen(1))
			var commands [][]string
			Expect(json.Unmarshal(resp.Results[0].Data, &commands)).To(Succeed())
			Expect(commands).NotTo(BeEmpty())
			noNativeCalls()
		}, fails: func() {
			recorder.Fallback("gsettings", sdktest.Response{ExitCode: 42})
			_, err := runGNOME(plugin, "describe", nil)
			Expect(err).NotTo(HaveOccurred())
			noNativeCalls()
		}},
		{
			command: "configure",
			routes: func() {
				resp, err := runGNOME(plugin, "configure", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(HaveLen(len(configureCalls)))
				Expect(recorder.Calls("gsettings")).To(Equal(configureCalls))
			},
			fails: func() {
				fail("gsettings", "set", "org.gnome.desktop.interface", "color-scheme", "prefer-dark")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "configure", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to set org.gnome.desktop.interface.color-scheme: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(Equal(configureCalls))
			},
		},
		{
			command: "set-background",
			routes: func() {
				wallpaper := fixture("wall.png", "image")
				_, err := runGNOME(plugin, "set-background", nil, wallpaper)
				Expect(err).NotTo(HaveOccurred())
				uri := "file://" + wallpaper
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.gnome.desktop.background", "picture-uri", uri),
					gset("org.gnome.desktop.background", "picture-uri-dark", uri),
				}))
			},
			fails: func() {
				wallpaper := fixture("wall.png", "image")
				fail("gsettings", "set", "org.gnome.desktop.background", "picture-uri", "file://"+wallpaper)
				_, err := runGNOME(plugin, "set-background", nil, wallpaper)
				Expect(err).To(MatchError(ContainSubstring("failed to set wallpaper: exit status 42")))
				Expect(recorder.Calls("gsettings")).To(HaveLen(1))
			},
		},
		{
			command: "configure-dock",
			routes: func() {
				_, err := runGNOME(plugin, "configure-dock", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal(dockCalls))
			},
			fails: func() {
				fail("gsettings", "set", "org.gnome.shell.extensions.dash-to-dock", "dock-position", "BOTTOM")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "configure-dock", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Dash to Dock extension may not be installed"))
				Expect(output).To(ContainSubstring(dockExtensionHint))
				Expect(recorder.Calls("gsettings")).To(Equal(dockCalls))
			},
		},
		{
			command: "install-extensions",
			routes: func() {
				_, err := runGNOME(plugin, "install-extensions", nil)
				Expect(err).To(MatchError(ContainSubstring("--extensions FILE")))
				noNativeCalls()
			},
			fails: func() {
				_, err := runGNOME(plugin, "install-extensions", map[string]any{"extensions": "missing"})
				Expect(err).To(MatchError(ContainSubstring("accepted --expected-plan")))
				noNativeCalls()
			},
		},
		{
			command: "apply-theme",
			routes: func() {
				_, err := runGNOME(plugin, "apply-theme", nil, "Yaru-dark")
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.gnome.desktop.interface", "gtk-theme", "Yaru-dark"),
					gset("org.gnome.shell.extensions.user-theme", "name", "Yaru-dark"),
				}))
				recorder.Reset()
				_, err = runGNOME(plugin, "apply-theme", nil, "Papirus-Icons")
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal([]sdktest.Call{
					gset("org.gnome.desktop.interface", "gtk-theme", "Papirus-Icons"),
					gset("org.gnome.desktop.interface", "icon-theme", "Papirus-Icons"),
					gset("org.gnome.shell.extensions.user-theme", "name", "Papirus-Icons"),
				}))
			},
			fails: func() {
				fail("gsettings", "set", "org.gnome.desktop.interface", "gtk-theme", "Yaru-dark")
				_, err := runGNOME(plugin, "apply-theme", nil, "Yaru-dark")
				Expect(err).To(MatchError(ContainSubstring("failed to set GTK theme: exit status 42")))
				Expect(recorder.Calls("gsettings")).To(HaveLen(1))
			},
		},
		{
			command: "install-fonts",
			routes: func() {
				_, err := runGNOME(plugin, "install-fonts", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(argvOf(recorder.Calls("apt-get"))).To(Equal([][]string{append([]string{"install", "-y"}, defaultGNOMEFonts...)}))
				Expect(recorder.Calls("fc-cache")).To(Equal([]sdktest.Call{{Args: []string{"-f", "-v"}}}))

				for _, manager := range []struct {
					name string
					args []string
				}{
					{"dnf", []string{"install", "-y", "source-foundry-hack-fonts", "custom-font"}},
					{"pacman", []string{"-S", "--noconfirm", "ttf-hack", "custom-font"}},
					{"zypper", []string{"install", "-y", "hack-fonts", "custom-font"}},
				} {
					previous := map[string]string{"dnf": "apt-get", "pacman": "dnf", "zypper": "pacman"}[manager.name]
					removeFake(previous)
					recorder.Reset()
					resp, err := runGNOME(plugin, "install-fonts", nil, "Hack", "custom-font")
					Expect(err).NotTo(HaveOccurred())
					Expect(argvOf(recorder.Calls(manager.name))).To(Equal([][]string{manager.args}), manager.name)
					// Each font operand gets its own result.
					for _, id := range []string{"Hack", "custom-font"} {
						result, ok := resp.ResultFor(id)
						Expect(ok).To(BeTrue(), id)
						Expect(result.Status).To(Equal(sdk.StatusInstalled))
					}
				}
			},
			fails: func() {
				fail("apt-get", "install", "-y", "fonts-hack")
				_, err := runGNOME(plugin, "install-fonts", nil, "hack")
				Expect(err).To(MatchError(ContainSubstring("failed to install fonts: exit status 42")))
				Expect(recorder.Calls("fc-cache")).To(BeEmpty())

				recorder.Reset()
				fail("fc-cache", "-f", "-v")
				output := captureFontStderr(func() {
					_, err := runGNOME(plugin, "install-fonts", nil, "firacode")
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to refresh font cache: exit status 42"))

				for _, manager := range []string{"apt-get", "dnf", "pacman", "zypper"} {
					removeFake(manager)
				}
				_, err = runGNOME(plugin, "install-fonts", nil, "hack")
				Expect(err).To(MatchError(ContainSubstring("failed to install fonts: no supported package manager found")))
			},
		},
		{
			command: "configure-fonts",
			routes: func() {
				_, err := runGNOME(plugin, "configure-fonts", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal(fontCalls("JetBrains Mono 10")))
				recorder.Reset()
				_, err = runGNOME(plugin, "configure-fonts", nil, "Fira Code 12")
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("gsettings")).To(Equal(fontCalls("Fira Code 12")))
			},
			fails: func() {
				fail("gsettings", "set", "org.gnome.desktop.interface", "font-name", "Ubuntu 11")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "configure-fonts", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Warning: Failed to set System font: exit status 42"))
				Expect(recorder.Calls("gsettings")).To(Equal(fontCalls("JetBrains Mono 10")))
			},
		},
		{
			command: "list-themes",
			routes: func() {
				home := os.Getenv("HOME")
				Expect(os.MkdirAll(filepath.Join(home, ".themes", "Fixture-GTK", "gtk-3.0"), 0o700)).To(Succeed())
				Expect(os.MkdirAll(filepath.Join(home, ".local", "share", "themes", "Fixture-Shell", "gnome-shell"), 0o700)).To(Succeed())
				Expect(os.MkdirAll(filepath.Join(home, ".local", "share", "icons", "Fixture-Icons"), 0o700)).To(Succeed())
				Expect(os.WriteFile(filepath.Join(home, ".local", "share", "icons", "Fixture-Icons", "index.theme"), nil, 0o600)).To(Succeed())
				recorder.Script("gsettings", themeQueries[0].Args, sdktest.Response{Stdout: "'Fixture-GTK'\n"})
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "list-themes", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("  - Fixture-GTK\n"))
				Expect(output).To(ContainSubstring("  - Fixture-Shell\n"))
				Expect(output).To(ContainSubstring("  - Fixture-Icons\n"))
				Expect(output).To(ContainSubstring("  GTK Theme: 'Fixture-GTK'\n"))
				Expect(recorder.Calls("gsettings")).To(Equal(themeQueries))
			},
			fails: func() {
				fail("gsettings", themeQueries[0].Args...)
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "list-themes", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).NotTo(ContainSubstring("GTK Theme:"))
				Expect(output).To(ContainSubstring("Icon Theme:"))
				Expect(recorder.Calls("gsettings")).To(Equal(themeQueries))
			},
		},
		{
			command: "backup",
			routes: func() {
				recorder.Script("dconf", []string{"dump", "/"}, sdktest.Response{Stdout: "[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n"})
				_, err := runGNOME(plugin, "backup", nil, fixtures)
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("dconf")).To(Equal([]sdktest.Call{{Args: []string{"dump", "/"}}}))
				backups, err := filepath.Glob(filepath.Join(fixtures, "gnome-settings-*.conf"))
				Expect(err).NotTo(HaveOccurred())
				Expect(backups).To(HaveLen(1))
				Expect(os.ReadFile(backups[0])).To(BeEquivalentTo("[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n"))

				_, err = runGNOME(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				defaults, err := filepath.Glob(filepath.Join(sdk.PathsForHome("").Backups(), "gnome", "gnome-settings-*.conf"))
				Expect(err).NotTo(HaveOccurred())
				Expect(defaults).To(HaveLen(1))
				Expect(defaults[0]).To(HavePrefix(os.Getenv("HOME")))
			},
			fails: func() {
				fail("dconf", "dump", "/")
				_, err := runGNOME(plugin, "backup", nil, fixtures)
				Expect(err).To(MatchError(ContainSubstring("failed to dump dconf settings: exit status 42")))
				Expect(filepath.Glob(filepath.Join(fixtures, "gnome-settings-*"))).To(BeEmpty())
			},
		},
		{
			command: "restore",
			routes: func() {
				content := "[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n\n[org/gnome/shell]\nfavorite-apps=['org.gnome.Terminal.desktop']\n"
				backup := fixture("backup.conf", content)
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				recorder.CaptureStdin("dconf", []string{"load", "/"})
				resp, err := runGNOME(plugin, "restore", nil, backup)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(Equal([]sdk.Result{{
					Item:    backup,
					Status:  sdk.StatusInstalled,
					Changes: []sdk.Change{{Kind: "dconf", Action: "restore", Name: backup}},
				}}))
				Expect(recorder.Calls("dconf")).To(Equal([]sdktest.Call{{Args: []string{"load", "/"}}}))
				Expect(recorder.Stdin("dconf", []string{"load", "/"})).To(Equal([]string{content}))
			},
			fails: func() {
				backup := fixture("backup.conf", "[org/gnome/desktop/interface]\n")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				fail("dconf", "load", "/")
				_, err := runGNOME(plugin, "restore", nil, backup)
				Expect(err).To(MatchError(ContainSubstring("failed to restore dconf settings: exit status 42")))
			},
		},
		{
			command: "list-backups",
			routes: func() {
				fixture("gnome-settings-2026-01-02.conf", "[/]\n")
				fixture("unrelated.conf", "[/]\n")
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "list-backups", nil, fixtures)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("  - gnome-settings-2026-01-02.conf ("))
				Expect(output).NotTo(ContainSubstring("unrelated.conf"))
				noNativeCalls()

				defaults := filepath.Join(sdk.PathsForHome("").Backups(), "gnome")
				Expect(defaults).To(HavePrefix(os.Getenv("HOME")))
				output = sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "list-backups", nil)
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("Backup files in " + defaults + ":"))
			},
			fails: func() {
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					_, err := runGNOME(plugin, "list-backups", nil, filepath.Join(fixtures, "missing"))
					Expect(err).NotTo(HaveOccurred())
				})
				Expect(output).To(ContainSubstring("No backup directory found or unable to read"))
				noNativeCalls()
			},
		},
	}

	It("has a contract for every advertised command", func() {
		covered := make([]string, 0, len(contracts))
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	It("advertises protocol v2 metadata, honors dry_run, and supports structured describe", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("gnome"))
		Expect(info.Roles).To(ContainElement("desktop"))
		Expect(info.SupportsDescribe).To(BeTrue())

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("configure").DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		noNativeCalls()

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest("configure").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(len(configureCalls)))
		noNativeCalls()
	})

	for _, contract := range contracts {
		It("routes "+contract.command+" with its current native dispatch", contract.routes)
		It("reports native failures from "+contract.command, contract.fails)
	}

	// #296: install-fonts declares system scope and installs packages through the
	// SDK privilege path, while font-cache refreshes stay with the invoking user.
	Describe("install-fonts privilege", func() {
		install := []string{"install", "-y", "fonts-hack"}
		elevated := sdktest.Call{Args: install, ElevationRequested: true}

		It("declares system scope for install-fonts only", func() {
			Expect(sdk.PluginOperationPrivilege(plugin.Info(), sdk.NewRequest("install-fonts"))).To(Equal(&sdk.OperationPrivilege{Scope: sdk.ScopeSystem}))
			Expect(sdk.PluginOperationPrivilege(plugin.Info(), sdk.NewRequest("configure-fonts"))).To(BeNil())
		})

		It("requests elevation for system font package installs", func() {
			_, err := runGNOME(plugin, "install-fonts", nil, "hack")
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{elevated}))
			Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
				{Args: []string{"-n", "true"}},
				{Args: append([]string{"-n", "--", "apt-get"}, install...)},
			}))
			Expect(recorder.Calls("fc-cache")).To(Equal([]sdktest.Call{{Args: []string{"-f", "-v"}}}), "fc-cache stays a user-scope process")
		})

		It("uses sudo -n without an authorization probe when unattended", func() {
			GinkgoT().Setenv(sdk.UnattendedEnv, "1")
			_, err := runGNOME(plugin, "install-fonts", nil, "hack")
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: append([]string{"-n", "--", "apt-get"}, install...)}}))
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{elevated}))
			Expect(recorder.Calls("fc-cache")).To(Equal([]sdktest.Call{{Args: []string{"-f", "-v"}}}), "fc-cache stays a user-scope process")
		})

		It("runs the manager unchanged when already elevated and refreshes caches as SUDO_USER", func() {
			base := sdk.NewPrivilegeResolver
			DeferCleanup(func() { sdk.NewPrivilegeResolver = base })
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				resolver := base()
				resolver.Elevated = true
				return resolver
			}
			GinkgoT().Setenv("SUDO_USER", "devex-test-user")
			GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
			home := os.Getenv("HOME")

			_, err := runGNOME(plugin, "install-fonts", nil, "hack")
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: install}}))
			Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
				{Args: append([]string{"-n", "-H", "-u", "devex-test-user", "--", "env", "HOME=" + home, "USER=devex-test-user", "LOGNAME=devex-test-user", "fc-cache"}, []string{"-f", "-v"}...)},
			}))
		})

		It("reports sudo authorization failures distinctly", func() {
			recorder.Script("sudo", append([]string{"-n", "--", "apt-get"}, install...), sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
			req := sdktest.NewRequest("install-fonts").Item(GNOMEItem{ID: "hack"}).Build()
			_, err := plugin.ExecuteRequest(context.Background(), req, nil)
			Expect(err).To(MatchError(HavePrefix("failed to install fonts: authorization-denied: ")))
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeTrue())
			Expect(auth.Kind).To(Equal(sdk.AuthorizationDenied))
			Expect(auth.NativeExitCode).To(Equal(1))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
			Expect(recorder.Calls("fc-cache")).To(BeEmpty())
		})

		It("preserves the package manager's exit status", func() {
			fail("apt-get", install...)
			req := sdktest.NewRequest("install-fonts").Item(GNOMEItem{ID: "hack"}).Build()
			_, err := plugin.ExecuteRequest(context.Background(), req, nil)
			Expect(err).To(MatchError("failed to install fonts: exit status 42"))
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeFalse())
			Expect(sdk.ExitStatus(err)).To(Equal(42))
			Expect(recorder.Calls("fc-cache")).To(BeEmpty())
		})

		It("does not need session variables but still needs the desktop installed", func() {
			GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
			GinkgoT().Setenv("DESKTOP_SESSION", "")
			_, err := runGNOME(plugin, "install-fonts", nil, "hack")
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{elevated}))

			recorder.Reset()
			removeFake("gsettings")
			_, err = runGNOME(plugin, "install-fonts", nil, "hack")
			Expect(err).To(MatchError(ContainSubstring("GNOME desktop environment is not available on this system")))
			noNativeCalls()
		})
	})

	DescribeTable("fails when every settings write fails",
		func(command, operation string, calls func() []sdktest.Call) {
			recorder.Fallback("gsettings", sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = plugin.ExecuteRequest(context.Background(), sdktest.NewRequest(command).Build(), nil)
			})
			Expect(err).To(MatchError(HavePrefix(fmt.Sprintf("%s applied no settings: all %d writes failed: exit status 42", operation, len(calls())))))
			if command == "configure-dock" {
				Expect(err).To(MatchError(ContainSubstring(dockExtensionHint)))
			}
			Expect(sdk.ExitStatus(err)).To(Equal(42))
			Expect(output).NotTo(ContainSubstring("configuration complete!"))
			Expect(recorder.Calls("gsettings")).To(Equal(calls()))
		},
		Entry("configure", "configure", "gnome configuration", func() []sdktest.Call { return configureCalls }),
		Entry("configure-dock", "configure-dock", "gnome dock configuration", func() []sdktest.Call { return dockCalls }),
		Entry("configure-fonts", "configure-fonts", "gnome font configuration", func() []sdktest.Call { return fontCalls("JetBrains Mono 10") }),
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
		Entry("configure-dock", "configure-dock", "complete!", func() sdk.Request { return sdk.NewRequest("configure-dock") }),
		Entry("configure-fonts", "configure-fonts", "complete!", func() sdk.Request { return sdk.NewRequest("configure-fonts") }),
		Entry("apply-theme", "apply-theme", "applied successfully", func() sdk.Request {
			return sdktest.NewRequest("apply-theme").Settings(map[string]any{"theme": "Arc-Dark"}).Build()
		}),
		Entry("set-background", "set-background", "✓ Wallpaper set to", func() sdk.Request {
			return sdktest.NewRequest("set-background").Settings(map[string]any{"wallpaper": fixture("wall.png", "image")}).Build()
		}),
	)

	It("explains a failed dock with install-extensions commands that have what they need", func() {
		for _, text := range []string{
			"describe install-extensions --extensions=extensions.json",
			"install-extensions --extensions=extensions.json --expected-plan=HASH",
			"/packages/desktop-gnome#shell-extension-management",
		} {
			Expect(dockExtensionHint).To(ContainSubstring(text))
		}
		Expect(os.ReadFile("README.md")).To(ContainSubstring("\n### Shell Extension Management\n"))
	})

	DescribeTable("succeeds when a single settings write applies",
		func(command string, calls func() []sdktest.Call) {
			all := calls()
			for _, call := range all[:len(all)-1] {
				recorder.Script("gsettings", call.Args, sdktest.Response{ExitCode: 42, Stderr: "native failure\n"})
			}
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() { _, err = runGNOME(plugin, command, nil) })
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("onfiguration complete!"))
			Expect(recorder.Calls("gsettings")).To(Equal(all))
		},
		Entry("configure", "configure", func() []sdktest.Call { return configureCalls }),
		Entry("configure-dock", "configure-dock", func() []sdktest.Call { return dockCalls }),
		Entry("configure-fonts", "configure-fonts", func() []sdktest.Call { return fontCalls("JetBrains Mono 10") }),
	)

	It("previews exactly the native commands configure runs, with no preview side effects", func() {
		resp, err := runGNOME(plugin, "describe", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("gsettings")).To(BeEmpty())
		var commands [][]string
		Expect(json.Unmarshal(resp.Results[0].Data, &commands)).To(Succeed())
		canonical, err := json.Marshal(commands)
		Expect(err).NotTo(HaveOccurred())
		hash := fmt.Sprintf("%x", sha256.Sum256(canonical))
		_, err = runGNOME(plugin, "configure", map[string]any{"expected_plan": hash})
		Expect(err).NotTo(HaveOccurred())
		actual := recorder.Calls("gsettings")
		Expect(actual).To(HaveLen(len(commands)))
		for i, call := range actual {
			Expect(commands[i][0]).To(Equal("gsettings"))
			Expect(call.Args).To(Equal(commands[i][1:]))
		}
	})

	It("rejects a stale accepted plan before changing settings", func() {
		_, err := runGNOME(plugin, "configure", map[string]any{"expected_plan": "stale"})
		Expect(err).To(MatchError(ContainSubstring("plan changed")))
		Expect(recorder.Calls("gsettings")).To(BeEmpty())
	})

	It("describes settings without a desktop session", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		_, err := runGNOME(plugin, "describe", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("gsettings")).To(BeEmpty())
	})

	It("rejects an unknown command without native calls", func() {
		_, err := runGNOME(plugin, "unknown", nil)
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		noNativeCalls()
	})

	It("requires a GNOME session without contacting a live desktop", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		_, err := runGNOME(plugin, "configure", nil)
		Expect(err).To(MatchError(ContainSubstring("GNOME desktop environment is not available on this system")))
		noNativeCalls()
	})

	DescribeTable("validates input before native calls",
		func(command string, items []string, message string) {
			_, err := runGNOME(plugin, command, nil, items...)
			Expect(err).To(MatchError(ContainSubstring(message)))
			noNativeCalls()
		},
		Entry("missing wallpaper", "set-background", nil, "please provide a path"),
		Entry("absent wallpaper", "set-background", []string{"/nonexistent/wall.png"}, "wallpaper file not found"),
		Entry("missing theme", "apply-theme", nil, "please provide a theme name"),
		Entry("unsafe font package", "install-fonts", []string{"hack;reboot"}, "invalid font argument"),
		Entry("unsafe font name", "configure-fonts", []string{"Mono$(id)"}, "invalid font name"),
		Entry("missing backup", "restore", nil, "please provide path to backup file"),
		Entry("absent backup", "restore", []string{"/nonexistent/backup.conf"}, "backup file not found"),
	)

	DescribeTable("cancels restore when the confirmation is declined", func(input string) {
		backup := fixture("backup.conf", "[/]\n")
		sdktest.ProvideStdin(GinkgoT(), input)
		resp, err := runGNOME(plugin, "restore", nil, backup)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: backup, Status: sdk.StatusSkipped}}))
		noNativeCalls()
	},
		Entry("n", "n\n"),
		Entry("Enter", "\n"),
		Entry("no thanks", "no thanks\n"),
	)

	It("starts no dconf or gsettings read after the caller cancels", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		backup := fixture("backup.conf", "[/]\n")
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := NewBackupManager().RestoreBackup(ctx, backup)
		Expect(err).To(MatchError(context.Canceled))
		_, err = NewBackupManager().CreateBackup(ctx, fixtures)
		Expect(err).To(MatchError(context.Canceled))
		Expect(NewThemeManager().ListThemes(ctx)).To(Succeed())
		noNativeCalls()
	})

	It("fails restore when stdin is closed or unattended", func() {
		backup := fixture("backup.conf", "[/]\n")
		sdktest.CloseStdin(GinkgoT())
		_, err := runGNOME(plugin, "restore", nil, backup)
		Expect(err).To(MatchError(ContainSubstring(sdk.ErrRestoreConfirmationRequired.Error())))
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("restore").Unattended(true).Item(GNOMEItem{ID: backup}).Build())
		Expect(err).To(MatchError(ContainSubstring(sdk.ErrRestoreConfirmationRequired.Error())))
		noNativeCalls()
	})
})
