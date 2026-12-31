package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

func TestCosmicContracts(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "COSMIC command contract suite")
}

type desktopContract struct {
	command string
	routes  func()
	fails   func()
}

var cosmicFakes = []string{"cosmic-settings", "cosmic-comp", "cosmic-panel", "cosmic-bg"}

const (
	testPanelList  = "com.system76.CosmicPanel"
	testPanel      = "com.system76.CosmicPanel.Panel"
	testCompositor = "com.system76.CosmicComp"
	testThemeMode  = "com.system76.CosmicTheme.Mode"
	testBackground = "com.system76.CosmicBackground"
	testBgDark     = "com.system76.CosmicBackground.Dark"
	testBgLight    = "com.system76.CosmicBackground.Light"
)

func expectedPanelTargets(configDir string) []string {
	panelDir := filepath.Join(configDir, testPanel, "v1")
	return []string{
		filepath.Join(configDir, testPanelList, "v1", "entries"),
		filepath.Join(panelDir, "output"),
		filepath.Join(panelDir, "layer"),
		filepath.Join(panelDir, "anchor"),
		filepath.Join(panelDir, "expand_to_edges"),
		filepath.Join(panelDir, "size"),
		filepath.Join(panelDir, "margin"),
		filepath.Join(panelDir, "plugins_center"),
		filepath.Join(panelDir, "plugins_wings"),
	}
}

func expectedCompTargets(configDir string) []string {
	compDir := filepath.Join(configDir, testCompositor, "v1")
	return []string{
		filepath.Join(compDir, "active_hint"),
		filepath.Join(compDir, "focus_follows_cursor"),
		filepath.Join(compDir, "cursor_follows_focus"),
	}
}

func expectedBgTargets(configDir string) []string {
	bgDir := filepath.Join(configDir, testBackground, "v1")
	return []string{
		filepath.Join(bgDir, "all"),
		filepath.Join(bgDir, "same-on-all"),
	}
}

func expectedThemeTargets(configDir string) []string {
	modeDir := filepath.Join(configDir, testThemeMode, "v1")
	return []string{
		filepath.Join(modeDir, "auto_switch"),
		filepath.Join(modeDir, "is_dark"),
	}
}

func ronEscapeForTest(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

func runCosmic(plugin *CosmicPlugin, command string, settings *CosmicSettings, items ...CosmicItem) (sdk.Response, error) {
	b := sdktest.NewRequest(command)
	if settings != nil {
		b = b.Settings(settings)
	}
	for _, item := range items {
		b = b.Item(item)
	}
	return sdktest.RunProvider(context.Background(), plugin, b.Build())
}

var _ = Describe("COSMIC command contracts", func() {
	var (
		recorder  *sdktest.Recorder
		plugin    *CosmicPlugin
		fixtures  string
		configDir string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		GinkgoT().Setenv("XDG_CONFIG_HOME", "")
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		GinkgoT().Setenv("XDG_DATA_DIRS", GinkgoT().TempDir())
		fixtures = GinkgoT().TempDir()
		configDir = filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
		plugin = NewCosmicPlugin()
	})

	noNativeCalls := func() {
		for _, fake := range append([]string{"sudo"}, cosmicFakes...) {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	}
	fixture := func(name, content string) string {
		path := filepath.Join(fixtures, name)
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		return path
	}
	pngFixture := func(name string) string {
		return fixture(name, "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	}
	cosmicFile := func(parts ...string) string {
		all := append([]string{configDir}, parts...)
		return filepath.Join(all...)
	}
	readCosmic := func(parts ...string) string {
		return settingsfiletest.Read(cosmicFile(parts...))
	}
	// A regular file where the COSMIC config directory belongs makes every write fail.
	blockConfigDir := func() {
		Expect(os.MkdirAll(filepath.Dir(configDir), 0o700)).To(Succeed())
		Expect(os.WriteFile(configDir, nil, 0o600)).To(Succeed())
	}

	contracts := []desktopContract{
		{
			command: "configure",
			routes: func() {
				var resp sdk.Response
				var err error
				output := sdktest.CaptureStdout(GinkgoT(), func() {
					resp, err = runCosmic(plugin, "configure", nil)
				})
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Changes).To(HaveLen(len(expectedPanelTargets(configDir)) + len(expectedCompTargets(configDir))))
				Expect(readCosmic(testPanelList, "v1", "entries")).To(Equal("[\"Panel\", \"Dock\"]\n"))
				Expect(readCosmic(testPanel, "v1", "size")).To(Equal("XS\n"))
				Expect(readCosmic(testPanel, "v1", "plugins_wings")).To(ContainSubstring("com.system76.CosmicPanelLauncherButton"))
				Expect(readCosmic(testCompositor, "v1", "active_hint")).To(Equal("true\n"))
				Expect(cosmicFile(testBackground)).NotTo(BeADirectory())
				Expect(cosmicFile("com.system76.CosmicPanel.ron")).NotTo(BeAnExistingFile())
				Expect(cosmicFile("com.system76.CosmicComp.ron")).NotTo(BeAnExistingFile())
				Expect(cosmicFile("com.system76.CosmicBackground.ron")).NotTo(BeAnExistingFile())
				Expect(output).NotTo(ContainSubstring("still in alpha"))
				Expect(output).NotTo(ContainSubstring("Configured COSMIC desktop"))
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				resp, err := runCosmic(plugin, "configure", nil)
				Expect(err).To(MatchError(And(
					ContainSubstring("panel"),
					ContainSubstring("compositor"),
				)))
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
				noNativeCalls()
			},
		},
		{
			command: "set-background",
			routes: func() {
				wallpaper := pngFixture("wall.png")
				_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testBackground, "v1", "all")).To(ContainSubstring(`source: Path("` + ronEscapeForTest(wallpaper) + `")`))
				Expect(readCosmic(testBackground, "v1", "same-on-all")).To(Equal("true\n"))
				Expect(cosmicFile("com.system76.CosmicBackground.ron")).NotTo(BeAnExistingFile())
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				wallpaper := pngFixture("wall.png")
				_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: wallpaper})
				Expect(err).To(MatchError(ContainSubstring("failed to set wallpaper")))
				noNativeCalls()
			},
		},
		{
			command: "configure-panel",
			routes: func() {
				_, err := runCosmic(plugin, "configure-panel", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testPanelList, "v1", "entries")).To(Equal("[\"Panel\", \"Dock\"]\n"))
				Expect(readCosmic(testPanel, "v1", "anchor")).To(Equal("Top\n"))
				Expect(readCosmic(testPanel, "v1", "expand_to_edges")).To(Equal("true\n"))
				Expect(readCosmic(testPanel, "v1", "layer")).To(Equal("Top\n"))
				Expect(readCosmic(testPanel, "v1", "margin")).To(Equal("0\n"))
				Expect(readCosmic(testPanel, "v1", "output")).To(Equal("All\n"))
				Expect(readCosmic(testPanel, "v1", "size")).To(Equal("XS\n"))
				Expect(readCosmic(testPanel, "v1", "plugins_center")).To(Equal("Some([\"com.system76.CosmicAppletTime\"])\n"))
				Expect(readCosmic(testPanel, "v1", "plugins_wings")).To(ContainSubstring("com.system76.CosmicAppletStatusArea"))
				Expect(cosmicFile("com.system76.CosmicPanel.ron")).NotTo(BeAnExistingFile())
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				_, err := runCosmic(plugin, "configure-panel", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to configure panel")))
				noNativeCalls()
			},
		},
		{
			command: "configure-comp",
			routes: func() {
				_, err := runCosmic(plugin, "configure-comp", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testCompositor, "v1", "active_hint")).To(Equal("true\n"))
				Expect(readCosmic(testCompositor, "v1", "focus_follows_cursor")).To(Equal("false\n"))
				Expect(readCosmic(testCompositor, "v1", "cursor_follows_focus")).To(Equal("false\n"))
				Expect(cosmicFile(testCompositor, "v1", "border_radius")).NotTo(BeAnExistingFile())
				Expect(cosmicFile(testCompositor, "v1", "gaps")).NotTo(BeAnExistingFile())
				Expect(cosmicFile(testCompositor, "v1", "workspaces")).NotTo(BeAnExistingFile())
				Expect(cosmicFile("com.system76.CosmicComp.ron")).NotTo(BeAnExistingFile())
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				_, err := runCosmic(plugin, "configure-comp", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to configure compositor")))
				noNativeCalls()
			},
		},
		{
			command: "apply-theme",
			routes: func() {
				_, err := runCosmic(plugin, "apply-theme", &CosmicSettings{Theme: "Dark"})
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testThemeMode, "v1", "auto_switch")).To(Equal("false\n"))
				Expect(readCosmic(testThemeMode, "v1", "is_dark")).To(Equal("true\n"))
				Expect(cosmicFile("com.system76.CosmicTheme.ron")).NotTo(BeAnExistingFile())

				_, err = runCosmic(plugin, "apply-theme", nil, CosmicItem{Theme: "light"})
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testThemeMode, "v1", "auto_switch")).To(Equal("false\n"))
				Expect(readCosmic(testThemeMode, "v1", "is_dark")).To(Equal("false\n"))
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				_, err := runCosmic(plugin, "apply-theme", &CosmicSettings{Theme: "dark"})
				Expect(err).To(MatchError(ContainSubstring("failed to apply theme")))
				noNativeCalls()
			},
		},
		{
			command: "backup",
			routes: func() {
				settingsfiletest.Write(map[string]string{
					cosmicFile(testThemeMode, "v1", "is_dark"): "true\n",
				})
				resp, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Changes).To(HaveLen(1))
				archive := resp.Results[0].Changes[0].Name
				Expect(filepath.Dir(archive)).To(Equal(fixtures))
				Expect(filepath.Base(archive)).To(MatchRegexp(`^cosmic-settings-\d{4}-\d{2}-\d{2}-\d{6}\.tar\.gz$`))
				Expect(archive).To(BeAnExistingFile())

				resp, err = runCosmic(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				defaultArchive := resp.Results[0].Changes[0].Name
				Expect(filepath.Dir(defaultArchive)).To(Equal(filepath.Join(sdk.PathsForHome("").Backups(), "cosmic")))
				Expect(defaultArchive).To(HavePrefix(os.Getenv("HOME")))
				noNativeCalls()
			},
			fails: func() {
				_, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: fixtures})
				Expect(err).To(MatchError(ContainSubstring("failed to create backup")))
				noNativeCalls()
			},
		},
		{
			command: "restore",
			routes: func() {
				modeFile := cosmicFile(testThemeMode, "v1", "is_dark")
				settingsfiletest.Write(map[string]string{modeFile: "true\n"})
				backupResp, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				archive := backupResp.Results[0].Changes[0].Name

				settingsfiletest.Write(map[string]string{modeFile: "false\n"})
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				resp, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: archive})
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testThemeMode, "v1", "is_dark")).To(Equal("true\n"))
				Expect(resp.Results[0].Changes).To(HaveLen(1))
				Expect(resp.Results[0].Changes[0].Detail).To(HaveKey("backup"))
				saved, ok := resp.Results[0].Changes[0].Detail["backup"].(string)
				Expect(ok).To(BeTrue())
				Expect(saved).To(BeAnExistingFile())
				noNativeCalls()
			},
			fails: func() {
				badArchive := fixture("corrupt.tar.gz", "not a valid gzip archive")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				_, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: badArchive})
				Expect(err).To(MatchError(ContainSubstring("failed to restore settings")))
				noNativeCalls()
			},
		},
	}

	It("declares protocol v2 metadata with accurate command text", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"cosmic"}))
		Expect(info.Roles).To(Equal([]string{"desktop"}))
		Expect(info.Requires).To(BeEmpty())
		Expect(info.Schemas).To(BeEmpty())
		for _, cmd := range info.Commands {
			if cmd.Name == "set-background" {
				Expect(cmd.Usage).NotTo(ContainSubstring("URL"))
			}
		}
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

	It("honors dry_run by naming the real files without creating them", func() {
		wallpaper := pngFixture("wall.png")
		cases := []struct {
			command  string
			settings *CosmicSettings
			want     []string
		}{
			{"configure", nil, append(expectedPanelTargets(configDir), expectedCompTargets(configDir)...)},
			{"configure-panel", nil, expectedPanelTargets(configDir)},
			{"configure-comp", nil, expectedCompTargets(configDir)},
			{"set-background", &CosmicSettings{Wallpaper: wallpaper}, expectedBgTargets(configDir)},
			{"apply-theme", &CosmicSettings{Theme: "dark"}, expectedThemeTargets(configDir)},
		}
		for _, tc := range cases {
			var resp sdk.Response
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				b := sdktest.NewRequest(tc.command).DryRun(true)
				if tc.settings != nil {
					b = b.Settings(tc.settings)
				}
				resp, err = sdktest.RunProvider(context.Background(), plugin, b.Build())
			})
			Expect(err).NotTo(HaveOccurred(), tc.command)
			Expect(resp.Results).To(HaveLen(1), tc.command)
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned), tc.command)
			for _, p := range tc.want {
				Expect(output).To(ContainSubstring(p), tc.command)
			}
			Expect(output).NotTo(ContainSubstring(".ron"), tc.command)
		}
		Expect(configDir).NotTo(BeADirectory())
		noNativeCalls()
	})

	It("describes commands with the exact files written without creating them", func() {
		cases := []struct {
			command string
			want    []string
		}{
			{"configure", append(expectedPanelTargets(configDir), expectedCompTargets(configDir)...)},
			{"configure-panel", expectedPanelTargets(configDir)},
			{"configure-comp", expectedCompTargets(configDir)},
			{"set-background", expectedBgTargets(configDir)},
			{"apply-theme", expectedThemeTargets(configDir)},
		}
		for _, tc := range cases {
			desc, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(sdk.CommandDescribe).TargetCommand(tc.command).Build())
			Expect(err).NotTo(HaveOccurred(), tc.command)
			Expect(desc.Plugin).To(Equal("desktop-cosmic"))
			targets := make([]string, 0, len(desc.Actions))
			for _, a := range desc.Actions {
				targets = append(targets, a.Target)
			}
			Expect(targets).To(Equal(tc.want), tc.command)
		}
		Expect(configDir).NotTo(BeADirectory())
		noNativeCalls()
	})

	Describe("missing COSMIC programs", func() {
		withPrograms := func(names ...string) string {
			sdktest.NewRecorder(GinkgoT(), names...)
			GinkgoT().Setenv("CI", "")
			GinkgoT().Setenv("DEVEX_UNATTENDED", "")
			GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
			GinkgoT().Setenv("XDG_CONFIG_HOME", "")
			GinkgoT().Setenv("XDG_DATA_HOME", GinkgoT().TempDir())
			GinkgoT().Setenv("XDG_DATA_DIRS", GinkgoT().TempDir())
			return filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
		}

		It("fails set-background when cosmic-bg is not installed", func() {
			dir := withPrograms("cosmic-settings", "cosmic-panel", "cosmic-comp")
			wallpaper := pngFixture("wall.png")
			_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: wallpaper})
			Expect(err).To(MatchError(ContainSubstring("cosmic-bg")))
			Expect(dir).NotTo(BeADirectory())
		})

		It("fails configure-panel when cosmic-panel is not installed", func() {
			dir := withPrograms("cosmic-settings", "cosmic-comp", "cosmic-bg")
			_, err := runCosmic(plugin, "configure-panel", nil)
			Expect(err).To(MatchError(ContainSubstring("cosmic-panel")))
			Expect(dir).NotTo(BeADirectory())
		})

		It("fails configure-comp when cosmic-comp is not installed", func() {
			dir := withPrograms("cosmic-settings", "cosmic-panel", "cosmic-bg")
			_, err := runCosmic(plugin, "configure-comp", nil)
			Expect(err).To(MatchError(ContainSubstring("cosmic-comp")))
			Expect(dir).NotTo(BeADirectory())
		})

		It("still configures compositor and fails naming panel when cosmic-panel is missing", func() {
			dir := withPrograms("cosmic-settings", "cosmic-comp", "cosmic-bg")
			var resp sdk.Response
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runCosmic(plugin, "configure", nil)
			})
			Expect(err).To(MatchError(And(ContainSubstring("panel"), ContainSubstring("cosmic-panel"))))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Changes).To(HaveLen(len(expectedCompTargets(dir))))
			Expect(settingsfiletest.Read(filepath.Join(dir, testCompositor, "v1", "active_hint"))).To(Equal("true\n"))
			Expect(output).NotTo(ContainSubstring("complete!"))
		})

		It("still configures panel and fails naming compositor when cosmic-comp is missing", func() {
			dir := withPrograms("cosmic-settings", "cosmic-panel", "cosmic-bg")
			var resp sdk.Response
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runCosmic(plugin, "configure", nil)
			})
			Expect(err).To(MatchError(And(ContainSubstring("compositor"), ContainSubstring("cosmic-comp"))))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Changes).To(HaveLen(len(expectedPanelTargets(dir))))
			Expect(settingsfiletest.Read(filepath.Join(dir, testPanel, "v1", "size"))).To(Equal("XS\n"))
			Expect(output).NotTo(ContainSubstring("complete!"))
		})
	})

	Describe("configure partial and total failures", func() {
		It("fails when every part fails and preserves the filesystem error", func() {
			Expect(os.MkdirAll(cosmicFile(testPanelList, "v1", "entries"), 0o700)).To(Succeed())
			Expect(os.MkdirAll(cosmicFile(testCompositor, "v1", "active_hint"), 0o700)).To(Succeed())
			var results []sdk.Result
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				results, err = plugin.ExecuteRequest(context.Background(), sdk.NewRequest("configure"), nil)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(results).To(HaveLen(1))
			Expect(results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(results[0].Error).To(And(
				ContainSubstring("panel"),
				ContainSubstring("compositor"),
				ContainSubstring(cosmicFile(testPanelList, "v1", "entries")),
			))
			Expect(results[0].Changes).To(BeEmpty())
			Expect(output).To(ContainSubstring("Warning: Failed to configure panel"))
			Expect(output).To(ContainSubstring("Warning: Failed to configure compositor"))
			Expect(output).NotTo(ContainSubstring("configuration complete!"))
			noNativeCalls()
		})

		It("runs remaining parts, carries their changes, and fails when one part fails", func() {
			Expect(os.MkdirAll(cosmicFile(testPanelList, "v1", "entries"), 0o700)).To(Succeed())
			var resp sdk.Response
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runCosmic(plugin, "configure", nil)
			})
			Expect(err).To(MatchError(ContainSubstring("panel")))
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
			Expect(resp.Results[0].Changes).To(HaveLen(len(expectedCompTargets(configDir))))
			Expect(readCosmic(testCompositor, "v1", "active_hint")).To(Equal("true\n"))
			Expect(output).To(ContainSubstring("Warning: Failed to configure panel"))
			Expect(output).NotTo(ContainSubstring("configuration complete!"))
			noNativeCalls()
		})
	})

	Describe("XDG_CONFIG_HOME handling", func() {
		It("writes settings, describes, backs up, and restores under XDG_CONFIG_HOME", func() {
			customXDG := GinkgoT().TempDir()
			GinkgoT().Setenv("XDG_CONFIG_HOME", customXDG)
			xdgCosmic := filepath.Join(customXDG, "cosmic")

			desc, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("configure-comp").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions[0].Target).To(HavePrefix(xdgCosmic))

			_, err = runCosmic(plugin, "configure-comp", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(settingsfiletest.Read(filepath.Join(xdgCosmic, testCompositor, "v1", "active_hint"))).To(Equal("true\n"))
			Expect(configDir).NotTo(BeADirectory())

			backupResp, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: fixtures})
			Expect(err).NotTo(HaveOccurred())
			archive := backupResp.Results[0].Changes[0].Name

			settingsfiletest.Write(map[string]string{
				filepath.Join(xdgCosmic, testCompositor, "v1", "active_hint"): "false\n",
			})
			sdktest.ProvideStdin(GinkgoT(), "y\n")
			_, err = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: archive})
			Expect(err).NotTo(HaveOccurred())
			Expect(settingsfiletest.Read(filepath.Join(xdgCosmic, testCompositor, "v1", "active_hint"))).To(Equal("true\n"))
			Expect(configDir).NotTo(BeADirectory())
		})

		It("ignores a relative XDG_CONFIG_HOME and falls back to HOME/.config", func() {
			GinkgoT().Setenv("XDG_CONFIG_HOME", "relative/config")
			_, err := runCosmic(plugin, "configure-comp", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(readCosmic(testCompositor, "v1", "active_hint")).To(Equal("true\n"))
		})
	})

	Describe("partial changes kept on mid-command failure", func() {
		DescribeTable("returns StatusFailed with already-written changes when a later write fails",
			func(command string, setup func() (*CosmicSettings, string, string)) {
				settings, blockedPath, expectedWritten := setup()
				Expect(os.MkdirAll(blockedPath, 0o700)).To(Succeed())
				resp, err := runCosmic(plugin, command, settings)
				Expect(err).To(HaveOccurred())
				Expect(resp.Results).To(HaveLen(1))
				Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
				Expect(resp.Results[0].Changes).To(ContainElement(HaveField("Name", expectedWritten)))
			},
			Entry("set-background", "set-background", func() (*CosmicSettings, string, string) {
				wall := pngFixture("half.png")
				bgDir := cosmicFile(testBackground, "v1")
				return &CosmicSettings{Wallpaper: wall}, filepath.Join(bgDir, "same-on-all"), filepath.Join(bgDir, "all")
			}),
			Entry("configure-panel", "configure-panel", func() (*CosmicSettings, string, string) {
				return nil, cosmicFile(testPanel, "v1", "layer"), cosmicFile(testPanel, "v1", "output")
			}),
			Entry("configure-comp", "configure-comp", func() (*CosmicSettings, string, string) {
				return nil, cosmicFile(testCompositor, "v1", "focus_follows_cursor"), cosmicFile(testCompositor, "v1", "active_hint")
			}),
			Entry("apply-theme", "apply-theme", func() (*CosmicSettings, string, string) {
				modeDir := cosmicFile(testThemeMode, "v1")
				return &CosmicSettings{Theme: "dark"}, filepath.Join(modeDir, "is_dark"), filepath.Join(modeDir, "auto_switch")
			}),
		)
	})

	Describe("wallpaper image validation", func() {
		DescribeTable("accepts supported COSMIC image formats and slideshow directories",
			func(name, content string, dirImage string) {
				var target string
				if dirImage != "" {
					target = filepath.Join(fixtures, name)
					imgPath := filepath.Join(target, dirImage)
					Expect(os.MkdirAll(filepath.Dir(imgPath), 0o700)).To(Succeed())
					Expect(os.WriteFile(imgPath, []byte(content), 0o600)).To(Succeed())
				} else {
					target = fixture(name, content)
				}
				_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: target})
				Expect(err).NotTo(HaveOccurred())
				Expect(readCosmic(testBackground, "v1", "all")).To(ContainSubstring(ronEscapeForTest(target)))
			},
			Entry("PNG", "a.png", "\x89PNG\r\n\x1a\n\x00\x00", ""),
			Entry("JPEG", "a.jpg", "\xff\xd8\xff\xe0\x00\x10JFIF", ""),
			Entry("WebP", "a.webp", "RIFF\x24\x00\x00\x00WEBPVP8 ", ""),
			Entry("JXL codestream", "a.jxl", "\xff\x0a\x00\x00", ""),
			Entry("JXL container", "b.jxl", "\x00\x00\x00\x0cJXL \r\n\x87\n\x00\x00\x00\x14", ""),
			Entry("AVIF major brand", "a.avif", "\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1", ""),
			Entry("AVIF compatible brand", "b.avif", "\x00\x00\x00\x1cftypmif1\x00\x00\x00\x00miafavif", ""),
			Entry("Radiance HDR", "a.hdr", "#?RADIANCE\nFORMAT=32-bit_rle_rgbe\n", ""),
			Entry("extensionless PNG", "wallpaper_file", "\x89PNG\r\n\x1a\n\x00\x00", ""),
			Entry("slideshow folder with image", "slides", "\x89PNG\r\n\x1a\n\x00\x00", "wall.png"),
		)

		DescribeTable("rejects non-images and formats cosmic-bg cannot decode",
			func(name, content string) {
				target := fixture(name, content)
				for _, dryRun := range []bool{false, true} {
					_, err := sdktest.RunProvider(context.Background(), plugin,
						sdktest.NewRequest("set-background").DryRun(dryRun).Settings(&CosmicSettings{Wallpaper: target}).Build())
					Expect(err).To(MatchError(ContainSubstring("not a supported COSMIC image")))
				}
				Expect(configDir).NotTo(BeADirectory())
			},
			Entry("plain text file", "notes.txt", "hello world\n"),
			Entry("text disguised as PNG", "fake.png", "not really a png\n"),
			Entry("empty file", "empty.png", ""),
			Entry("BMP image", "a.bmp", "BM\x36\x00\x00\x00"),
			Entry("GIF image", "a.gif", "GIF89a\x01\x00\x01\x00"),
			Entry("SVG image", "a.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
			Entry("TIFF image", "a.tiff", "II*\x00\x08\x00\x00\x00"),
		)

		DescribeTable("rejects slideshow folders with no supported images",
			func(files map[string]string) {
				dir := filepath.Join(fixtures, "empty-slides")
				Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
				for rel, body := range files {
					p := filepath.Join(dir, rel)
					Expect(os.MkdirAll(filepath.Dir(p), 0o700)).To(Succeed())
					Expect(os.WriteFile(p, []byte(body), 0o600)).To(Succeed())
				}
				for _, dryRun := range []bool{false, true} {
					_, err := sdktest.RunProvider(context.Background(), plugin,
						sdktest.NewRequest("set-background").DryRun(dryRun).Settings(&CosmicSettings{Wallpaper: dir}).Build())
					Expect(err).To(MatchError(And(
						ContainSubstring("contains no supported COSMIC images"),
						ContainSubstring("choose a folder that has images directly in it"),
					)))
				}
				Expect(configDir).NotTo(BeADirectory())
			},
			Entry("empty directory", nil),
			Entry("only non-images and unsupported formats", map[string]string{
				"readme.txt":                    "not an image\n",
				filepath.Join("sub", "old.bmp"): "BM\x36\x00\x00\x00",
			}),
			Entry("custom folder with image only in a subfolder", map[string]string{
				filepath.Join("Vacation", "wall.png"): "\x89PNG\r\n\x1a\n\x00\x00",
			}),
		)

		It("accepts a packaged backgrounds folder whose images are only in subfolders", func() {
			dataDir := GinkgoT().TempDir()
			GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
			bgDir := filepath.Join(dataDir, "backgrounds", "cosmic")
			nested := filepath.Join(bgDir, "nested", "wall.png")
			Expect(os.MkdirAll(filepath.Dir(nested), 0o700)).To(Succeed())
			Expect(os.WriteFile(nested, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

			_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: bgDir})
			Expect(err).NotTo(HaveOccurred())
			Expect(readCosmic(testBackground, "v1", "all")).To(ContainSubstring(ronEscapeForTest(bgDir)))
		})
	})

	It("rejects an unknown command without native calls", func() {
		_, err := runCosmic(plugin, "unknown", nil)
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		noNativeCalls()
	})

	It("requires a COSMIC session without contacting a live desktop", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		_, err := runCosmic(plugin, "configure", nil)
		Expect(err).To(MatchError("COSMIC desktop environment is not available on this system"))
		Expect(configDir).NotTo(BeADirectory())
		noNativeCalls()
	})

	It("detects a COSMIC Wayland session from the compositor fixture", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		GinkgoT().Setenv("XDG_SESSION_TYPE", "wayland")
		_, err := runCosmic(plugin, "configure-comp", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(readCosmic(testCompositor, "v1", "active_hint")).To(Equal("true\n"))
	})

	DescribeTable("validates input before native calls",
		func(command string, settings *CosmicSettings, message string) {
			_, err := runCosmic(plugin, command, settings)
			Expect(err).To(MatchError(ContainSubstring(message)))
			noNativeCalls()
		},
		Entry("missing wallpaper", "set-background", nil, "please provide a path"),
		Entry("absent wallpaper", "set-background", &CosmicSettings{Wallpaper: "/nonexistent/wall.png"}, "wallpaper file not found"),
		Entry("missing theme", "apply-theme", nil, "please provide a theme name"),
		Entry("missing backup", "restore", nil, "please provide path to backup file"),
		Entry("absent backup", "restore", &CosmicSettings{BackupFile: "/nonexistent/backup.tar.gz"}, "backup file not found"),
	)

	It("does not restore when the confirmation is declined, at EOF, or unattended", func() {
		backup := writeValidCosmicBackup(fixtures)
		modeFile := cosmicFile(testThemeMode, "v1", "is_dark")
		settingsfiletest.Write(map[string]string{modeFile: "false\n"})

		sdktest.ProvideStdin(GinkgoT(), "n\n")
		_, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(modeFile)).To(Equal("false\n"))

		sdktest.CloseStdin(GinkgoT())
		_, err = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
		Expect(err).To(MatchError(And(
			ContainSubstring("typed confirmation"),
			ContainSubstring("--non-interactive"),
		)))
		Expect(settingsfiletest.Read(modeFile)).To(Equal("false\n"))

		sdktest.ProvideStdin(GinkgoT(), "y\n")
		var unattendedErr error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, unattendedErr = sdktest.RunProvider(context.Background(), plugin,
				sdktest.NewRequest("restore").Unattended(true).Settings(&CosmicSettings{BackupFile: backup}).Build())
		})
		Expect(unattendedErr).To(MatchError(And(
			ContainSubstring("typed confirmation"),
			ContainSubstring("--non-interactive"),
		)))
		Expect(output).NotTo(ContainSubstring("Continue?"))
		Expect(settingsfiletest.Read(modeFile)).To(Equal("false\n"))

		// Dry-run still works unattended without asking for confirmation.
		dryResp, err := sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("restore").Unattended(true).DryRun(true).Settings(&CosmicSettings{BackupFile: backup}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results[0].Status).To(Equal(sdk.StatusPlanned))

		// A damaged archive fails before prompting, in dry runs too.
		damaged := filepath.Join(fixtures, "damaged.tar.gz")
		settingsfiletest.Write(map[string]string{damaged: "not an archive"})
		for _, dryRun := range []bool{true, false} {
			var damagedErr error
			damagedOut := sdktest.CaptureStdout(GinkgoT(), func() {
				_, damagedErr = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest("restore").DryRun(dryRun).Settings(&CosmicSettings{BackupFile: damaged}).Build())
			})
			Expect(damagedErr).To(MatchError(ContainSubstring("invalid settings backup")))
			Expect(damagedOut).NotTo(ContainSubstring("Continue?"))
		}

		// A directory given as a backup fails before prompting.
		var dirErr error
		dirOut := sdktest.CaptureStdout(GinkgoT(), func() {
			_, dirErr = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: fixtures})
		})
		Expect(dirErr).To(MatchError(ContainSubstring("not a regular file")))
		Expect(dirOut).NotTo(ContainSubstring("Continue?"))
		noNativeCalls()
	})
})
