package main

import (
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
	const (
		panel      = "com.system76.CosmicPanel.ron"
		background = "com.system76.CosmicBackground.ron"
		compositor = "com.system76.CosmicComp.ron"
		theme      = "com.system76.CosmicTheme.ron"
	)
	var configDir string

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		configDir = filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
	})

	DescribeTable("are saved before a command replaces them",
		func(command string, settings *CosmicSettings, names ...string) {
			files := map[string]string{}
			for _, name := range names {
				files[filepath.Join(configDir, name)] = "(theme_mode: , window_hint: None)"
			}
			settingsfiletest.CheckCommand(GinkgoT(), files, func() (sdk.Response, error) {
				return runCosmic(NewCosmicPlugin(), command, settings)
			})
			for path := range files {
				Expect(settingsfiletest.Read(path)).To(HaveSuffix(",\n)"))
			}
		},
		Entry(nil, "configure", nil, panel, background, compositor),
		Entry(nil, "configure-panel", nil, panel),
		Entry(nil, "configure-comp", nil, compositor),
		Entry("apply-theme, for a file that isn't valid", "apply-theme", &CosmicSettings{Theme: "dark"}, theme),
	)

	It("keep the accent color and other fields in apply-theme", func() {
		path := filepath.Join(configDir, theme)
		old := "// mine\n(\n    theme_mode: Light,\n    accent_color: Some((0.9, 0.1, 0.2, 1.0)), // red\n    window_hint: None,\n    other: true,\n)\n"
		settingsfiletest.CheckCommand(GinkgoT(), map[string]string{path: old}, func() (sdk.Response, error) {
			return runCosmic(NewCosmicPlugin(), "apply-theme", &CosmicSettings{Theme: "dark"})
		})
		Expect(settingsfiletest.Read(path)).To(Equal("// mine\n(\n    theme_mode: Dark,\n    accent_color: Some((0.9, 0.1, 0.2, 1.0)), // red\n    window_hint: Some((0.1, 0.1, 0.1, 0.9)),\n    other: true,\n)\n"))
	})

	DescribeTable("keep everything but the wallpaper in set-background",
		func(name string) {
			image := filepath.Join(GinkgoT().TempDir(), name)
			if err := os.WriteFile(image, nil, 0o600); err != nil {
				Skip("this system can't have a file with this name")
			}
			path := filepath.Join(configDir, background)
			old := "(\n    wallpaper: Some(\"/old.png\"), // mine\n    mode: Fit,\n)\n"
			settingsfiletest.CheckCommand(GinkgoT(), map[string]string{path: old}, func() (sdk.Response, error) {
				return runCosmic(NewCosmicPlugin(), "set-background", &CosmicSettings{Wallpaper: image})
			})
			quoted := strings.ReplaceAll(strings.ReplaceAll(image, `\`, `\\`), `"`, `\"`)
			Expect(settingsfiletest.Read(path)).To(Equal("(\n    wallpaper: Some(\"" + quoted + "\"), // mine\n    mode: Fit,\n)\n"))
		},
		Entry(nil, "wall.png"),
		Entry("with a quote in its name", `a"b.png`),
	)

	It("report configure as installed when a file couldn't be written", func() {
		_, err := runCosmic(NewCosmicPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(filepath.Join(configDir, panel))).To(Succeed())
		Expect(os.Mkdir(filepath.Join(configDir, panel), 0o700)).To(Succeed())
		response, err := runCosmic(NewCosmicPlugin(), "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(response.Results[0].Changes).To(BeEmpty())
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
			"(\n    theme_mode: Light /* inline */, // line\n    accent_color: Some((1.0, 0.0, 0.0, 1.0)),\n)",
			"theme_mode", "Dark",
			"(\n    theme_mode: Dark /* inline */, // line\n    accent_color: Some((1.0, 0.0, 0.0, 1.0)),\n)",
			true,
		),
		Entry("ignores strings, raw strings and char literals holding brackets, commas and field name",
			"(\n    note: \"wallpaper: Some(\\\"fake\\\"), (a, b)\",\n    raw: r#\"wallpaper: Some(\"fake\"), )\"#,\n    raw0: r\"wallpaper: ), (\",\n    ch: ')',\n    wallpaper: Some(\"/old.png\"),\n)",
			"wallpaper", `Some("/new.png")`,
			"(\n    note: \"wallpaper: Some(\\\"fake\\\"), (a, b)\",\n    raw: r#\"wallpaper: Some(\"fake\"), )\"#,\n    raw0: r\"wallpaper: ), (\",\n    ch: ')',\n    wallpaper: Some(\"/new.png\"),\n)",
			true,
		),
		Entry("ignores commented-out field and inserts right after outer paren",
			"(\n    // wallpaper: Some(\"/comment.png\"),\n    /* wallpaper: Some(\"/block.png\"), */\n    mode: Zoom,\n)",
			"wallpaper", `Some("/new.png")`,
			"(\n    wallpaper: Some(\"/new.png\"),\n    // wallpaper: Some(\"/comment.png\"),\n    /* wallpaper: Some(\"/block.png\"), */\n    mode: Zoom,\n)",
			true,
		),
		Entry("leaves nested fields of the same name untouched",
			"(\n    nested: (\n        wallpaper: Some(\"/nested.png\"),\n    ),\n    wallpaper: Some(\"/top.png\"),\n)",
			"wallpaper", `Some("/new.png")`,
			"(\n    nested: (\n        wallpaper: Some(\"/nested.png\"),\n    ),\n    wallpaper: Some(\"/new.png\"),\n)",
			true,
		),
		Entry("inserts missing top-level field without touching nested field of same name",
			"(\n    nested: (\n        wallpaper: Some(\"/nested.png\"),\n    ),\n)",
			"wallpaper", `Some("/new.png")`,
			"(\n    wallpaper: Some(\"/new.png\"),\n    nested: (\n        wallpaper: Some(\"/nested.png\"),\n    ),\n)",
			true,
		),
		Entry("replaces last field without trailing comma",
			"(mode: Zoom, wallpaper: None // tail\n)",
			"wallpaper", `Some("/new.png")`,
			"(mode: Zoom, wallpaper: Some(\"/new.png\") // tail\n)",
			true,
		),
		Entry("inserts into empty struct",
			"()",
			"theme_mode", "Dark",
			"(\n    theme_mode: Dark,)",
			true,
		),
		Entry("keeps an enable line",
			"#![enable(implicit_some)]\n(theme_mode: Light)", "theme_mode", "Dark",
			"#![enable(implicit_some)]\n(theme_mode: Dark)", true,
		),
		Entry("rejects a field without a value", "(theme_mode:, other: 1)", "theme_mode", "Dark", "", false),
		Entry("rejects a raw string it can't read", "(note: r###\"a\"b\"###, theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects another field without a value", "(theme_mode: Light, other: )", "theme_mode", "Dark", "", false),
		Entry("rejects a comment in a comment", "(theme_mode: Light, /* a /* b */ theme_mode: Light, // */\n)", "theme_mode", "Dark", "", false),
		Entry("rejects empty input", "", "theme_mode", "Dark", "", false),
		Entry("rejects unclosed outer struct", "(theme_mode: Light", "theme_mode", "Dark", "", false),
		Entry("rejects extra closing paren", "(theme_mode: Light))", "theme_mode", "Dark", "", false),
		Entry("rejects mismatched inner bracket", "(items: [1, 2), theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects unclosed string", "(note: \"unclosed, theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects unclosed block comment", "(/* unclosed, theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects non-struct outer array", "[1, 2, 3]", "theme_mode", "Dark", "", false),
	)
})
