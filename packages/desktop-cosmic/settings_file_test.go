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

var _ = Describe("COSMIC settings files", func() {
	var configDir string

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		GinkgoT().Setenv("XDG_CONFIG_HOME", "")
		GinkgoT().Setenv("XDG_DATA_HOME", GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_DATA_DIRS", GinkgoT().TempDir())
		configDir = filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	})

	It("saves copies and stays idempotent for configure-panel, configure-comp, configure, and apply-theme", func() {
		compFiles := map[string]string{
			filepath.Join(configDir, testCompositor, "v1", "active_hint"):          "false\n",
			filepath.Join(configDir, testCompositor, "v1", "focus_follows_cursor"): "true\n",
			filepath.Join(configDir, testCompositor, "v1", "cursor_follows_focus"): "true\n",
		}
		settingsfiletest.CheckCommand(GinkgoT(), compFiles, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "configure-comp", nil)
		})

		panelFiles := map[string]string{
			filepath.Join(configDir, testPanelList, "v1", "entries"):     `["Dock"]`,
			filepath.Join(configDir, testPanel, "v1", "output"):          "Active\n",
			filepath.Join(configDir, testPanel, "v1", "layer"):           "Bottom\n",
			filepath.Join(configDir, testPanel, "v1", "anchor"):          "Bottom\n",
			filepath.Join(configDir, testPanel, "v1", "expand_to_edges"): "false\n",
			filepath.Join(configDir, testPanel, "v1", "size"):            "L\n",
			filepath.Join(configDir, testPanel, "v1", "margin"):          "8\n",
			filepath.Join(configDir, testPanel, "v1", "plugins_center"):  "None\n",
			filepath.Join(configDir, testPanel, "v1", "plugins_wings"):   "None\n",
		}
		settingsfiletest.CheckCommand(GinkgoT(), panelFiles, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		})
		Expect(settingsfiletest.Read(filepath.Join(configDir, testPanelList, "v1", "entries"))).To(Equal(`["Dock", "Panel"]`))

		themeFiles := map[string]string{
			filepath.Join(configDir, testThemeMode, "v1", "auto_switch"): "true\n",
			filepath.Join(configDir, testThemeMode, "v1", "is_dark"):     "false\n",
		}
		settingsfiletest.CheckCommand(GinkgoT(), themeFiles, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "apply-theme", &CosmicSettings{Theme: "dark"})
		})
		Expect(settingsfiletest.Read(filepath.Join(configDir, testThemeMode, "v1", "auto_switch"))).To(Equal("false\n"))
		Expect(settingsfiletest.Read(filepath.Join(configDir, testThemeMode, "v1", "is_dark"))).To(Equal("true\n"))
	})

	It("leaves unrelated files and existing Panel entries intact during configure-panel", func() {
		otherFile := filepath.Join(configDir, testPanel, "v1", "opacity")
		entriesFile := filepath.Join(configDir, testPanelList, "v1", "entries")
		settingsfiletest.Write(map[string]string{
			otherFile:   "0.75\n",
			entriesFile: `[r#"Panel"#, "CustomBar"]`,
		})

		_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(filepath.Join(configDir, testPanel, "v1", "anchor"))).To(Equal("Top\n"))
		Expect(settingsfiletest.Read(otherFile)).To(Equal("0.75\n"))
		Expect(settingsfiletest.Read(entriesFile)).To(Equal(`[r#"Panel"#, "CustomBar"]`))
		Expect(settingsfiletest.Copies(entriesFile)).To(BeEmpty())
	})

	DescribeTable("maintains CosmicPanel entries lists cleanly",
		func(initial, want string) {
			entriesFile := filepath.Join(configDir, testPanelList, "v1", "entries")
			settingsfiletest.Write(map[string]string{entriesFile: initial})

			_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(settingsfiletest.Read(entriesFile)).To(Equal(want))
			Expect(settingsfiletest.Copies(entriesFile)).To(HaveLen(1))
		},
		Entry("appends Panel to empty list", `[]`, `["Panel"]`),
		Entry("appends Panel after trailing comma", `["Dock",]`, `["Dock", "Panel"]`),
		Entry("keeps comments while appending Panel", "[// kept\n\"Dock\"]", "[// kept\n\"Dock\", \"Panel\"]"),
	)

	It("preserves packaged default applets and skips plugins_center when already satisfied", func() {
		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
		defaultsDir := filepath.Join(dataDir, "cosmic", testPanel, "v1")
		settingsfiletest.Write(map[string]string{
			filepath.Join(defaultsDir, "plugins_center"): `Some(["com.system76.CosmicAppletTime"])` + "\n",
			filepath.Join(defaultsDir, "plugins_wings"): `Some((["com.system76.CosmicPanelWorkspacesButton", "com.system76.CosmicPanelAppButton"],` +
				`["com.system76.CosmicAppletInputSources","com.system76.CosmicAppletA11y", "com.system76.CosmicAppletStatusArea", ` +
				`"com.system76.CosmicAppletTiling", "com.system76.CosmicAppletAudio", "com.system76.CosmicAppletBluetooth", ` +
				`"com.system76.CosmicAppletNetwork", "com.system76.CosmicAppletBattery", "com.system76.CosmicAppletNotifications", ` +
				`"com.system76.CosmicAppletPower"]))` + "\n",
		})

		_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(configDir, testPanel, "v1", "plugins_center")).NotTo(BeAnExistingFile())
		wings := settingsfiletest.Read(filepath.Join(configDir, testPanel, "v1", "plugins_wings"))
		for _, kept := range []string{
			"com.system76.CosmicPanelLauncherButton",
			"com.system76.CosmicPanelWorkspacesButton",
			"com.system76.CosmicPanelAppButton",
			"com.system76.CosmicAppletInputSources",
			"com.system76.CosmicAppletA11y",
			"com.system76.CosmicAppletStatusArea",
			"com.system76.CosmicAppletTiling",
			"com.system76.CosmicAppletAudio",
			"com.system76.CosmicAppletBluetooth",
			"com.system76.CosmicAppletNetwork",
			"com.system76.CosmicAppletBattery",
			"com.system76.CosmicAppletNotifications",
			"com.system76.CosmicAppletPower",
		} {
			Expect(wings).To(ContainSubstring(kept))
		}

		// Second run changes nothing.
		resp, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		Expect(resp.Results[0].Changes).To(BeEmpty())
	})

	It("keeps user-added applets and avoids duplicates when an applet moved slots", func() {
		centerPath := filepath.Join(configDir, testPanel, "v1", "plugins_center")
		wingsPath := filepath.Join(configDir, testPanel, "v1", "plugins_wings")
		settingsfiletest.Write(map[string]string{
			centerPath: `Some(["my.CustomClock", "com.system76.CosmicPanelLauncherButton"])` + "\n",
			wingsPath:  `Some((["com.system76.CosmicPanelWorkspacesButton"], ["my.CustomTray", "com.system76.CosmicAppletPower"]))` + "\n",
		})

		_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		center := settingsfiletest.Read(centerPath)
		Expect(center).To(And(
			ContainSubstring("my.CustomClock"),
			ContainSubstring("com.system76.CosmicPanelLauncherButton"),
			ContainSubstring("com.system76.CosmicAppletTime"),
		))
		wings := settingsfiletest.Read(wingsPath)
		Expect(wings).NotTo(ContainSubstring("com.system76.CosmicPanelLauncherButton"))
		Expect(wings).To(And(
			ContainSubstring("com.system76.CosmicPanelWorkspacesButton"),
			ContainSubstring("my.CustomTray"),
			ContainSubstring("com.system76.CosmicAppletPower"),
			ContainSubstring("com.system76.CosmicAppletStatusArea"),
			ContainSubstring("com.system76.CosmicAppletNetwork"),
			ContainSubstring("com.system76.CosmicAppletBattery"),
			ContainSubstring("com.system76.CosmicAppletAudio"),
		))
	})

	DescribeTable("does not add an applet that the only configured slot already has",
		func(slot, content, otherSlot, otherContent string) {
			panelDir := filepath.Join(configDir, testPanel, "v1")
			settingsfiletest.Write(map[string]string{filepath.Join(panelDir, slot): content})

			_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(settingsfiletest.Read(filepath.Join(panelDir, slot))).To(Equal(content))
			if otherContent == "" {
				Expect(filepath.Join(panelDir, otherSlot)).NotTo(BeAnExistingFile())
				return
			}
			Expect(settingsfiletest.Read(filepath.Join(panelDir, otherSlot))).To(Equal(otherContent))
		},
		Entry("wings with the clock",
			"plugins_wings", `Some((["com.system76.CosmicPanelLauncherButton", "com.system76.CosmicPanelWorkspacesButton"], `+
				`["com.system76.CosmicAppletTime", "com.system76.CosmicAppletStatusArea", "com.system76.CosmicAppletNetwork", `+
				`"com.system76.CosmicAppletBattery", "com.system76.CosmicAppletAudio"]))`+"\n",
			"plugins_center", ""),
		Entry("center with the launcher and sound",
			"plugins_center", `Some(["com.system76.CosmicPanelLauncherButton", "com.system76.CosmicAppletTime", "com.system76.CosmicAppletAudio"])`+"\n",
			"plugins_wings", `Some((["com.system76.CosmicPanelWorkspacesButton"], ["com.system76.CosmicAppletStatusArea", `+
				`"com.system76.CosmicAppletNetwork", "com.system76.CosmicAppletBattery"]))`+"\n"),
	)

	DescribeTable("keeps scaling_mode and other fields in set-background",
		func(name string) {
			image := filepath.Join(GinkgoT().TempDir(), name)
			if err := os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600); err != nil {
				Skip("this system can't have a file with this name")
			}
			bgDir := filepath.Join(configDir, testBackground, "v1")
			allPath := filepath.Join(bgDir, "all")
			samePath := filepath.Join(bgDir, "same-on-all")
			oldAll := "(\n    output: \"all\",\n    source: Path(\"/old.png\"), // mine\n    filter_by_theme: true,\n    rotation_frequency: 3600,\n    scaling_mode: Stretch,\n)\n"
			files := map[string]string{
				allPath:  oldAll,
				samePath: "false\n",
			}
			settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
				return runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
			})
			quoted := ronEscapeForTest(image)
			Expect(settingsfiletest.Read(allPath)).To(Equal("(\n    output: \"all\",\n    source: Path(\"" + quoted + "\"), // mine\n    filter_by_theme: true,\n    rotation_frequency: 3600,\n    scaling_mode: Stretch,\n)\n"))
			Expect(settingsfiletest.Read(samePath)).To(Equal("true\n"))
		},
		Entry(nil, "wall.png"),
		Entry("with a quote in its name", `a"b.png`),
		Entry("with a backslash in its name", `a\b.png`),
	)

	It("clears per-output backgrounds list and keeps output.* files when same-on-all was false", func() {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

		bgDir := filepath.Join(configDir, testBackground, "v1")
		outputFile := filepath.Join(bgDir, "output.DP-1")
		oldOutput := "(output: \"DP-1\", source: Path(\"/old.png\"))\n"
		files := map[string]string{
			filepath.Join(bgDir, "all"):         "(output: \"all\", source: Color(Single((0.0, 0.0, 0.0))), rotation_frequency: 3600, scaling_mode: Stretch)\n",
			filepath.Join(bgDir, "same-on-all"): "false\n",
			filepath.Join(bgDir, "backgrounds"): "[\"DP-1\"]\n",
		}
		settingsfiletest.Write(map[string]string{outputFile: oldOutput})
		settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		})
		Expect(settingsfiletest.Read(filepath.Join(bgDir, "backgrounds"))).To(Equal("[]\n"))
		Expect(settingsfiletest.Read(filepath.Join(bgDir, "same-on-all"))).To(Equal("true\n"))
		Expect(settingsfiletest.Read(outputFile)).To(Equal(oldOutput))
	})

	DescribeTable("replaces an unparseable background all file after saving a copy", func(broken string) {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

		bgDir := filepath.Join(configDir, testBackground, "v1")
		files := map[string]string{
			filepath.Join(bgDir, "all"):         broken,
			filepath.Join(bgDir, "same-on-all"): "false",
		}
		settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		})
		got := settingsfiletest.Read(filepath.Join(bgDir, "all"))
		Expect(got).To(ContainSubstring(`source: Path("` + ronEscapeForTest(image) + `")`))
		Expect(got).To(ContainSubstring(`scaling_mode: Zoom`))
		Expect(got).To(HavePrefix("(\n    output: \"all\","))
		Expect(got).NotTo(ContainSubstring("junk"))
	},
		Entry("source without a value", "(source: , broken)"),
		Entry("a last field without a value", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, junk)`),
		Entry("a repeated field", `(source: Path("/old.png"), output: "all", rotation_frequency: 3600, source: Path("/junk.png"))`),
	)

	It("updates split Dark and Light background configs when present (COSMIC 1.12+)", func() {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

		darkAll := filepath.Join(configDir, testBgDark, "v1", "all")
		darkSame := filepath.Join(configDir, testBgDark, "v1", "same-on-all")
		lightAll := filepath.Join(configDir, testBgLight, "v1", "all")
		lightSame := filepath.Join(configDir, testBgLight, "v1", "same-on-all")
		sharedAll := filepath.Join(configDir, testBackground, "v1", "all")
		sharedSame := filepath.Join(configDir, testBackground, "v1", "same-on-all")

		files := map[string]string{
			sharedAll:  "(output: \"all\", source: Path(\"/old.png\"), rotation_frequency: 3600, scaling_mode: Stretch)\n",
			sharedSame: "false\n",
			darkAll:    "(output: \"all\", source: Path(\"/dark.png\"), rotation_frequency: 3600, transition_duration: 500, scaling_mode: Stretch)\n",
			darkSame:   "false\n",
			lightAll:   "(output: \"all\", source: Path(\"/light.png\"), rotation_frequency: 3600, transition_duration: 500, scaling_mode: Zoom)\n",
			lightSame:  "false\n",
		}
		settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		})
		Expect(settingsfiletest.Read(darkAll)).To(And(
			ContainSubstring(`source: Path("`+ronEscapeForTest(image)+`")`),
			ContainSubstring("transition_duration: 500"),
			ContainSubstring("scaling_mode: Stretch"),
		))
		Expect(settingsfiletest.Read(lightAll)).To(And(
			ContainSubstring(`source: Path("`+ronEscapeForTest(image)+`")`),
			ContainSubstring("scaling_mode: Zoom"),
		))
	})

	DescribeTable("rejects unreadable cosmic-bg Entry fields before writing anything",
		func(entry, badField string) {
			image := filepath.Join(GinkgoT().TempDir(), "wall.png")
			Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

			bgDir := filepath.Join(configDir, testBackground, "v1")
			allPath := filepath.Join(bgDir, "all")
			samePath := filepath.Join(bgDir, "same-on-all")
			settingsfiletest.Write(map[string]string{allPath: entry})

			_, err := runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
			Expect(err).To(MatchError(And(
				ContainSubstring(allPath),
				ContainSubstring(badField),
			)))
			Expect(settingsfiletest.Read(allPath)).To(Equal(entry))
			Expect(settingsfiletest.Copies(allPath)).To(BeEmpty())
			Expect(samePath).NotTo(BeAnExistingFile())
		},
		Entry("invalid scaling_mode variant", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, scaling_mode: Overscan)`+"\n", "scaling_mode"),
		Entry("malformed Fit color tuple", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, scaling_mode: Fit((0.0, 0.5)))`+"\n", "scaling_mode"),
		Entry("invalid filter_method", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, filter_method: Cubic)`+"\n", "filter_method"),
		Entry("invalid sampling_method", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, sampling_method: Weighted)`+"\n", "sampling_method"),
		Entry("negative rotation_frequency", `(output: "all", source: Path("/old.png"), rotation_frequency: -10)`+"\n", "rotation_frequency"),
		Entry("non-integer transition_duration", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, transition_duration: "fast")`+"\n", "transition_duration"),
		Entry("non-bool filter_by_theme", `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, filter_by_theme: yes)`+"\n", "filter_by_theme"),
		Entry("non-string output", `(output: 42, source: Path("/old.png"), rotation_frequency: 3600)`+"\n", "output"),
		Entry("missing required rotation_frequency", `(output: "all", source: Path("/old.png"), scaling_mode: Stretch)`+"\n", "rotation_frequency"),
		Entry("missing required output", `(source: Path("/old.png"), rotation_frequency: 3600, scaling_mode: Stretch)`+"\n", "output"),
	)

	DescribeTable("refuses a background all file with valid RON it cannot edit",
		func(entry string) {
			image := filepath.Join(GinkgoT().TempDir(), "wall.png")
			settingsfiletest.Write(map[string]string{image: "\x89PNG\r\n\x1a\n\x00\x00"})
			allPath := filepath.Join(configDir, testBackground, "v1", "all")
			settingsfiletest.Write(map[string]string{allPath: entry})

			_, err := runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
			Expect(err).To(MatchError(And(ContainSubstring(allPath), ContainSubstring("DevEx cannot edit"))))
			Expect(settingsfiletest.Read(allPath)).To(Equal(entry))
			Expect(settingsfiletest.Copies(allPath)).To(BeEmpty())
		},
		Entry("a comment in a comment", `(output: "all", /* a /* b */ c */ source: Path("/old.png"), rotation_frequency: 60, scaling_mode: Stretch)`),
		Entry("a raw string with three hashes", `(output: "all", source: Path(r###"/old.png"###), rotation_frequency: 60, scaling_mode: Stretch)`),
	)

	It("adds the filter_by_theme field that COSMIC 1.0.9 needs", func() {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		settingsfiletest.Write(map[string]string{image: "\x89PNG\r\n\x1a\n\x00\x00"})
		allPath := filepath.Join(configDir, testBackground, "v1", "all")
		settingsfiletest.Write(map[string]string{allPath: `(output: "all", source: Path("/old.png"), rotation_frequency: 0x3c)`})

		_, err := runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(allPath)).To(Equal("(\n    filter_by_theme: false,output: \"all\", source: Path(\"" +
			ronEscapeForTest(image) + "\"), rotation_frequency: 0x3c)"))
	})

	It("accepts valid Fit scaling_mode and warns about unknown fields in background all", func() {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

		allPath := filepath.Join(configDir, testBackground, "v1", "all")
		settingsfiletest.Write(map[string]string{
			allPath: `(output: "all", source: Path("/old.png"), rotation_frequency: 3600, scaling_mode: Fit((0.0, 0.5, 1.0)), future_opt: Custom(1))` + "\n",
		})
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err = runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Warning: kept future_opt in " + allPath))
		got := settingsfiletest.Read(allPath)
		Expect(got).To(And(
			ContainSubstring(`source: Path("`+ronEscapeForTest(image)+`")`),
			ContainSubstring(`scaling_mode: Fit((0.0, 0.5, 1.0))`),
			ContainSubstring(`future_opt: Custom(1)`),
		))
	})

	DescribeTable("starts a new wallpaper entry from the packaged one", func(packaged string, want ...string) {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())
		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
		settingsfiletest.Write(map[string]string{
			filepath.Join(dataDir, "cosmic", testBackground, "v1", "all"): packaged,
		})

		_, err := runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		Expect(err).NotTo(HaveOccurred())
		entry := settingsfiletest.Read(filepath.Join(configDir, testBackground, "v1", "all"))
		Expect(entry).To(ContainSubstring("wall.png"))
		for _, field := range want {
			Expect(entry).To(ContainSubstring(field))
		}
	},
		Entry("keeping its other fields", `(output: "all", source: Path("/usr/share/a.png"), scaling_mode: Stretch, rotation_frequency: 60)`,
			"scaling_mode: Stretch", "rotation_frequency: 60"),
		Entry("unless cosmic-bg cannot read it", `(output: "all", source: Path("/usr/share/a.png"), rotation_frequency: 60, filter_by_theme: 1)`,
			"filter_by_theme: false", "scaling_mode: Zoom"),
		Entry("unless it misses a required field", `(output: "all", source: Path("/usr/share/a.png"), scaling_mode: Stretch)`,
			"rotation_frequency: 3600", "scaling_mode: Zoom"),
	)

	It("reads packaged defaults only from the first data directory containing the component v1 folder", func() {
		dir1 := GinkgoT().TempDir()
		dir2 := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", strings.Join([]string{dir1, dir2}, string(os.PathListSeparator)))

		// Panel: dir1 has v1 with only plugins_center; dir2 has plugins_wings.
		settingsfiletest.Write(map[string]string{
			filepath.Join(dir1, "cosmic", testPanel, "v1", "plugins_center"): `Some(["com.system76.CosmicAppletTime"])` + "\n",
			filepath.Join(dir2, "cosmic", testPanel, "v1", "plugins_wings"):  `Some((["com.example.LowerLeft"], ["com.example.LowerRight"]))` + "\n",
		})
		_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(configDir, testPanel, "v1", "plugins_center")).NotTo(BeAnExistingFile())
		wings := settingsfiletest.Read(filepath.Join(configDir, testPanel, "v1", "plugins_wings"))
		Expect(wings).NotTo(ContainSubstring("com.example.LowerLeft"))
		Expect(wings).NotTo(ContainSubstring("com.example.LowerRight"))

		// Background: dir1 has v1 with only all; dir2 has non-empty backgrounds.
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())
		settingsfiletest.Write(map[string]string{
			filepath.Join(dir1, "cosmic", testBackground, "v1", "all"):         `(output: "all", source: Path("/usr/share/a.png"), rotation_frequency: 60, scaling_mode: Stretch)` + "\n",
			filepath.Join(dir2, "cosmic", testBackground, "v1", "backgrounds"): `["DP-1"]` + "\n",
		})
		_, err = runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(filepath.Join(configDir, testBackground, "v1", "all"))).To(ContainSubstring("scaling_mode: Stretch"))
		Expect(filepath.Join(configDir, testBackground, "v1", "backgrounds")).NotTo(BeAnExistingFile())
	})

	It("clears backgrounds when packaged system defaults list outputs and no user file exists", func() {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
		settingsfiletest.Write(map[string]string{
			filepath.Join(dataDir, "cosmic", testBackground, "v1", "backgrounds"): `["DP-1"]` + "\n",
		})

		plugin := NewCosmicPlugin()
		bgListPath := filepath.Join(configDir, testBackground, "v1", "backgrounds")
		desc, err := sdktest.DescribeProvider(context.Background(), plugin,
			sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("set-background").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(ContainElement(HaveField("Target", bgListPath)))

		_, err = runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: image})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(bgListPath)).To(Equal("[]\n"))
	})

	DescribeTable("fails without changing a panel list it cannot parse", func(content string) {
		entries := filepath.Join(configDir, testPanelList, "v1", "entries")
		settingsfiletest.Write(map[string]string{entries: content})
		for _, dryRun := range []bool{true, false} {
			_, err := sdktest.RunProvider(context.Background(), NewCosmicPlugin(),
				sdktest.NewRequest("configure-panel").DryRun(dryRun).Build())
			Expect(err).To(MatchError(And(
				ContainSubstring("cannot parse COSMIC panel list"),
				ContainSubstring(entries),
			)))
		}
		Expect(settingsfiletest.Read(entries)).To(Equal(content))
		Expect(filepath.Join(configDir, testPanel)).NotTo(BeADirectory())
	},
		Entry("not a list", "not a list\n"),
		Entry("non-string items", `[1, "Dock"]`),
		Entry("an unclosed list", `["Dock"`),
	)

	It("preserves packaged CosmicPanel entries on first run instead of replacing them", func() {
		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
		sysEntries := filepath.Join(dataDir, "cosmic", testPanelList, "v1", "entries")
		settingsfiletest.Write(map[string]string{sysEntries: `["Custom", "Dock"]` + "\n"})

		_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(filepath.Join(configDir, testPanelList, "v1", "entries"))).To(Equal(`["Custom", "Dock", "Panel"]` + "\n"))

		// When packaged defaults already contain Panel, do not shadow them.
		home2 := GinkgoT().TempDir()
		GinkgoT().Setenv("HOME", home2)
		settingsfiletest.Write(map[string]string{sysEntries: `["Panel", "Custom"]` + "\n"})
		_, err = runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(home2, ".config", "cosmic", testPanelList, "v1", "entries")).NotTo(BeAnExistingFile())
	})

	It("fails when a user setting path is not a regular file instead of using packaged defaults", func() {
		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
		settingsfiletest.Write(map[string]string{
			filepath.Join(dataDir, "cosmic", testPanel, "v1", "plugins_wings"): `Some((["com.system76.CosmicPanelWorkspacesButton"], ["com.system76.CosmicAppletPower"]))` + "\n",
		})
		wingsPath := filepath.Join(configDir, testPanel, "v1", "plugins_wings")
		Expect(os.MkdirAll(wingsPath, 0o700)).To(Succeed())

		plugin := NewCosmicPlugin()
		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(And(
			ContainSubstring(wingsPath),
			ContainSubstring("not a regular file"),
		)))
		_, err = sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("configure-panel").DryRun(true).Build())
		Expect(err).To(MatchError(ContainSubstring(wingsPath)))
		_, err = sdktest.DescribeProvider(context.Background(), plugin,
			sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("configure-panel").Build())
		Expect(err).To(MatchError(ContainSubstring(wingsPath)))
	})

	It("keeps escaped applet tokens byte-for-byte and fails without overwriting unparseable lists", func() {
		centerPath := filepath.Join(configDir, testPanel, "v1", "plugins_center")
		wingsPath := filepath.Join(configDir, testPanel, "v1", "plugins_wings")
		settingsfiletest.Write(map[string]string{
			centerPath: `Some(["org.example.\u{43}lock"])` + "\n",
			wingsPath:  `Some((["com.system76.CosmicPanelWorkspacesButton"], ["com.system76.CosmicAppletPower"]))` + "\n",
		})

		_, err := runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(centerPath)).To(Equal(`Some(["org.example.\u{43}lock", "com.system76.CosmicAppletTime"])` + "\n"))

		// Escaped form of DevEx's own applet is recognized without duplicating it.
		settingsfiletest.Write(map[string]string{
			centerPath: `Some(["com.system76.\u{43}osmicAppletTime"])` + "\n",
		})
		_, err = runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(centerPath)).To(Equal(`Some(["com.system76.\u{43}osmicAppletTime"])` + "\n"))

		// Unparseable applet list fails naming the file and leaves it untouched.
		corrupt := "not a valid option list\n"
		settingsfiletest.Write(map[string]string{wingsPath: corrupt})
		beforeCopies := len(settingsfiletest.Copies(wingsPath))
		_, err = runCosmic(NewCosmicPlugin(), "configure-panel", nil)
		Expect(err).To(MatchError(And(
			ContainSubstring("cannot parse COSMIC panel applet list"),
			ContainSubstring(wingsPath),
		)))
		Expect(settingsfiletest.Read(wingsPath)).To(Equal(corrupt))
		Expect(settingsfiletest.Copies(wingsPath)).To(HaveLen(beforeCopies))
	})

	It("fails when a Dark or Light background component path is a regular file", func() {
		image := filepath.Join(GinkgoT().TempDir(), "wall.png")
		Expect(os.WriteFile(image, []byte("\x89PNG\r\n\x1a\n\x00\x00"), 0o600)).To(Succeed())

		darkComp := filepath.Join(configDir, testBgDark)
		settingsfiletest.Write(map[string]string{darkComp: "not a dir\n"})

		plugin := NewCosmicPlugin()
		_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: image})
		Expect(err).To(MatchError(And(
			ContainSubstring(darkComp),
			ContainSubstring("not a directory"),
		)))
		Expect(filepath.Join(configDir, testBackground, "v1", "all")).NotTo(BeAnExistingFile())

		_, err = sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("set-background").DryRun(true).Settings(&CosmicSettings{Wallpaper: image}).Build())
		Expect(err).To(MatchError(ContainSubstring(darkComp)))
	})
})

var _ = Describe("setRONField", func() {
	DescribeTable("edits top-level RON fields while preserving formatting and comments",
		func(content, name, value, want string, wantOK bool) {
			got, ok := setRONField(content, name, value)
			Expect(ok).To(Equal(wantOK))
			Expect(got).To(Equal(want))
		},
		Entry("replaces value keeping trailing line and block comments",
			"(\n    source: Path(\"/old.png\") /* inline */, // line\n    scaling_mode: Stretch,\n)",
			"source", `Path("/new.png")`,
			"(\n    source: Path(\"/new.png\") /* inline */, // line\n    scaling_mode: Stretch,\n)",
			true,
		),
		Entry("ignores strings, raw strings and char literals holding brackets, commas and field name",
			"(\n    note: \"source: Path(\\\"/fake.png\\\"), (a, b)\",\n    raw: r#\"source: Path(\"/fake.png\"), )\"#,\n    raw0: r\"source: ), (\",\n    ch: ')',\n    source: Path(\"/old.png\"),\n)",
			"source", `Path("/new.png")`,
			"(\n    note: \"source: Path(\\\"/fake.png\\\"), (a, b)\",\n    raw: r#\"source: Path(\"/fake.png\"), )\"#,\n    raw0: r\"source: ), (\",\n    ch: ')',\n    source: Path(\"/new.png\"),\n)",
			true,
		),
		Entry("ignores commented-out field and inserts right after outer paren",
			"(\n    // source: Path(\"/comment.png\"),\n    /* source: Path(\"/block.png\"), */\n    scaling_mode: Zoom,\n)",
			"source", `Path("/new.png")`,
			"(\n    source: Path(\"/new.png\"),\n    // source: Path(\"/comment.png\"),\n    /* source: Path(\"/block.png\"), */\n    scaling_mode: Zoom,\n)",
			true,
		),
		Entry("leaves nested fields of the same name untouched",
			"(\n    nested: (\n        source: Path(\"/nested.png\"),\n    ),\n    source: Path(\"/top.png\"),\n)",
			"source", `Path("/new.png")`,
			"(\n    nested: (\n        source: Path(\"/nested.png\"),\n    ),\n    source: Path(\"/new.png\"),\n)",
			true,
		),
		Entry("replaces last field without trailing comma",
			"(scaling_mode: Zoom, source: Color(Single((0.0, 0.0, 0.0))) // tail\n)",
			"source", `Path("/new.png")`,
			"(scaling_mode: Zoom, source: Path(\"/new.png\") // tail\n)",
			true,
		),
		Entry("keeps an enable line",
			"#![enable(implicit_some)]\n(source: Path(\"/a.png\"))", "source", `Path("/b.png")`,
			"#![enable(implicit_some)]\n(source: Path(\"/b.png\"))", true,
		),
		Entry("rejects a field without a value", "(source:, other: 1)", "source", `Path("/a.png")`, "", false),
		Entry("rejects a raw string it can't read", "(note: r###\"a\"b\"###, source: Path(\"/a.png\"))", "source", `Path("/b.png")`, "", false),
		Entry("rejects a comment in a comment", "(source: Path(\"/a.png\"), /* a /* b */ source: Path(\"/a.png\"), // */\n)", "source", `Path("/b.png")`, "", false),
		Entry("rejects empty input", "", "source", `Path("/a.png")`, "", false),
		Entry("rejects unclosed outer struct", "(source: Path(\"/a.png\")", "source", `Path("/b.png")`, "", false),
		Entry("rejects extra closing paren", "(source: Path(\"/a.png\")))", "source", `Path("/b.png")`, "", false),
		Entry("rejects mismatched inner bracket", "(items: [1, 2), source: Path(\"/a.png\"))", "source", `Path("/b.png")`, "", false),
		Entry("rejects unclosed string", "(note: \"unclosed, source: Path(\"/a.png\"))", "source", `Path("/b.png")`, "", false),
		Entry("rejects unclosed block comment", "(/* unclosed, source: Path(\"/a.png\"))", "source", `Path("/b.png")`, "", false),
		Entry("rejects non-struct outer array", "[1, 2, 3]", "source", `Path("/b.png")`, "", false),
	)
})
