package main

import (
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func sortedDirNames(dir string) []string {
	entries, err := os.ReadDir(dir)
	Expect(err).NotTo(HaveOccurred())
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

func backupFilesFor(dir, base string) []string {
	prefix := base + ".devex-backup-"
	var found []string
	for _, name := range sortedDirNames(dir) {
		if strings.HasPrefix(name, prefix) {
			found = append(found, filepath.Join(dir, name))
		}
	}
	return found
}

func tempFilesIn(dir string) []string {
	var found []string
	for _, name := range sortedDirNames(dir) {
		if strings.Contains(name, ".devex-tmp-") {
			found = append(found, name)
		}
	}
	return found
}

var _ = Describe("COSMIC settings file safety", func() {
	var (
		plugin    *CosmicPlugin
		fixtures  string
		cosmicDir string
		wallpaper string
	)

	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		fixtures = GinkgoT().TempDir()
		cosmicDir = filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
		wallpaper = filepath.Join(fixtures, "wall.png")
		Expect(os.WriteFile(wallpaper, []byte("png"), 0o600)).To(Succeed())
		plugin = NewCosmicPlugin()
	})

	seedFile := func(path, content string, perm os.FileMode) {
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), perm)).To(Succeed())
	}

	readFile := func(path string) string {
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	type commandCase struct {
		command string
		setup   func() (files map[string]string, settings *CosmicSettings)
		verify  func()
	}

	DescribeTable("backs up existing files and is idempotent on a second run",
		func(tc commandCase) {
			files, settings := tc.setup()

			var (
				resp sdk.Response
				err  error
			)
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runCosmic(plugin, tc.command, settings)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
			Expect(resp.Results[0].Changes).To(HaveLen(len(files)))

			changeBackups := make(map[string]string, len(files))
			for _, ch := range resp.Results[0].Changes {
				Expect(ch.Kind).To(Equal("file"))
				Expect(ch.Action).To(Equal("write"))
				Expect(ch.Detail).To(HaveKey("backup"))
				changeBackups[ch.Name] = ch.Detail["backup"].(string)
			}

			beforeSecond := make(map[string]string, len(files))
			dirsBeforeSecond := make(map[string][]string)
			for path, oldContent := range files {
				dir := filepath.Dir(path)
				base := filepath.Base(path)
				backups := backupFilesFor(dir, base)
				Expect(backups).To(HaveLen(1), path)
				Expect(readFile(backups[0])).To(Equal(oldContent))
				if runtime.GOOS != "windows" {
					info, statErr := os.Stat(backups[0])
					Expect(statErr).NotTo(HaveOccurred())
					Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
				}
				Expect(output).To(ContainSubstring("  Previous " + base + " saved as: " + backups[0]))
				Expect(changeBackups[path]).To(Equal(backups[0]))
				Expect(tempFilesIn(dir)).To(BeEmpty())

				beforeSecond[path] = readFile(path)
				dirsBeforeSecond[dir] = sortedDirNames(dir)
			}
			if tc.verify != nil {
				tc.verify()
			}

			// Second run must leave files untouched and report already_installed.
			secondOut := sdktest.CaptureStdout(GinkgoT(), func() {
				resp, err = runCosmic(plugin, tc.command, settings)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			Expect(secondOut).NotTo(ContainSubstring("Previous "))
			for path, expected := range beforeSecond {
				Expect(readFile(path)).To(Equal(expected))
			}
			for dir, expected := range dirsBeforeSecond {
				Expect(sortedDirNames(dir)).To(Equal(expected))
			}
		},
		Entry("configure", commandCase{
			command: "configure",
			setup: func() (map[string]string, *CosmicSettings) {
				files := map[string]string{
					filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron"):      "(output: \"user\")\n",
					filepath.Join(cosmicDir, "com.system76.CosmicBackground.ron"): "(mode: Fit)\n",
					filepath.Join(cosmicDir, "com.system76.CosmicComp.ron"):       "(border_radius: 4)\n",
				}
				for path, content := range files {
					seedFile(path, content, 0o644)
				}
				return files, nil
			},
		}),
		Entry("configure-panel", commandCase{
			command: "configure-panel",
			setup: func() (map[string]string, *CosmicSettings) {
				p := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
				old := "(output: \"user\")\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, nil
			},
		}),
		Entry("configure-comp", commandCase{
			command: "configure-comp",
			setup: func() (map[string]string, *CosmicSettings) {
				p := filepath.Join(cosmicDir, "com.system76.CosmicComp.ron")
				old := "(border_radius: 4)\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, nil
			},
		}),
		Entry("set-background", commandCase{
			command: "set-background",
			setup: func() (map[string]string, *CosmicSettings) {
				p := filepath.Join(cosmicDir, "com.system76.CosmicBackground.ron")
				old := "// user background\n(\n    wallpaper: Some(\"/old.png\"), // keep note\n    mode: Fit,\n    color_background: (0.1, 0.2, 0.3, 1.0),\n)\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, &CosmicSettings{Wallpaper: wallpaper}
			},
			verify: func() {
				got := readFile(filepath.Join(cosmicDir, "com.system76.CosmicBackground.ron"))
				Expect(got).To(Equal("// user background\n(\n    wallpaper: Some(\"" + wallpaper + "\"), // keep note\n    mode: Fit,\n    color_background: (0.1, 0.2, 0.3, 1.0),\n)\n"))
			},
		}),
		Entry("apply-theme", commandCase{
			command: "apply-theme",
			setup: func() (map[string]string, *CosmicSettings) {
				p := filepath.Join(cosmicDir, "com.system76.CosmicTheme.ron")
				old := "// user theme\n(\n    theme_mode: Light,\n    accent_color: Some((0.9, 0.1, 0.2, 1.0)), // custom accent\n    window_hint: Some((1.0, 1.0, 1.0, 0.9)),\n    custom_flag: true,\n)\n"
				seedFile(p, old, 0o644)
				return map[string]string{p: old}, &CosmicSettings{Theme: "dark"}
			},
			verify: func() {
				got := readFile(filepath.Join(cosmicDir, "com.system76.CosmicTheme.ron"))
				Expect(got).To(Equal("// user theme\n(\n    theme_mode: Dark,\n    accent_color: Some((0.9, 0.1, 0.2, 1.0)), // custom accent\n    window_hint: Some((0.1, 0.1, 0.1, 0.9)),\n    custom_flag: true,\n)\n"))
			},
		}),
	)

	It("falls back to the template and saves a copy when RON input is unbalanced", func() {
		p := filepath.Join(cosmicDir, "com.system76.CosmicTheme.ron")
		broken := "(theme_mode: Light\n"
		seedFile(p, broken, 0o644)

		_, err := runCosmic(plugin, "apply-theme", &CosmicSettings{Theme: "dark"})
		Expect(err).NotTo(HaveOccurred())
		Expect(readFile(p)).To(ContainSubstring("theme_mode: Dark"))
		Expect(readFile(p)).To(ContainSubstring("accent_color: Some((0.2, 0.6, 1.0, 1.0))"))
		backups := backupFilesFor(cosmicDir, "com.system76.CosmicTheme.ron")
		Expect(backups).To(HaveLen(1))
		Expect(readFile(backups[0])).To(Equal(broken))
	})

	It("keeps status installed for configure when one file is unchanged and others fail", func() {
		_, err := runCosmic(plugin, "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron"))).To(Succeed())
		Expect(os.Mkdir(filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron"), 0o700)).To(Succeed())
		Expect(os.Remove(filepath.Join(cosmicDir, "com.system76.CosmicBackground.ron"))).To(Succeed())
		Expect(os.Mkdir(filepath.Join(cosmicDir, "com.system76.CosmicBackground.ron"), 0o700)).To(Succeed())

		resp, err := runCosmic(plugin, "configure", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Changes).To(BeEmpty())
	})

	It("replaces atomically instead of writing in place", func() {
		panelPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		old := "(output: \"hardlink\")\n"
		seedFile(panelPath, old, 0o644)

		hardlink := filepath.Join(cosmicDir, "panel.ron.inode-check")
		Expect(os.Link(panelPath, hardlink)).To(Succeed())

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(readFile(panelPath)).To(ContainSubstring("height: 32"))
		Expect(readFile(hardlink)).To(Equal(old))
	})

	It("fails without changing the file when its folder is read-only", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("requires non-root Unix permissions")
		}
		panelPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		old := "(output: \"keep\")\n"
		seedFile(panelPath, old, 0o644)
		Expect(os.Chmod(cosmicDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(cosmicDir, 0o700) })

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(HaveOccurred())
		Expect(readFile(panelPath)).To(Equal(old))
		Expect(backupFilesFor(cosmicDir, "com.system76.CosmicPanel.ron")).To(BeEmpty())
		Expect(tempFilesIn(cosmicDir)).To(BeEmpty())
	})

	It("doesn't replace a linked file when the copy next to the link can't be saved", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("requires non-root Unix permissions")
		}
		target := filepath.Join(fixtures, "com.system76.CosmicPanel.ron")
		old := "(output: \"mine\")\n"
		seedFile(target, old, 0o644)
		Expect(os.MkdirAll(cosmicDir, 0o755)).To(Succeed())
		Expect(os.Symlink(target, filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron"))).To(Succeed())
		Expect(os.Chmod(cosmicDir, 0o500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(cosmicDir, 0o700) })

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring("save a copy of")))
		Expect(readFile(target)).To(Equal(old))
		Expect(tempFilesIn(fixtures)).To(BeEmpty())
	})

	It("keeps a symlink as a link, updates its target, and puts the backup next to the link", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks")
		}
		Expect(os.MkdirAll(cosmicDir, 0o755)).To(Succeed())
		dotsDir := filepath.Join(fixtures, "dotfiles")
		target := filepath.Join(dotsDir, "real-panel.ron")
		old := "(output: \"dotfile\")\n"
		seedFile(target, old, 0o644)

		linkPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		relTarget, err := filepath.Rel(cosmicDir, target)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Symlink(relTarget, linkPath)).To(Succeed())

		_, err = runCosmic(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())

		info, err := os.Lstat(linkPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
		Expect(readFile(target)).To(ContainSubstring("height: 32"))

		backups := backupFilesFor(cosmicDir, "com.system76.CosmicPanel.ron")
		Expect(backups).To(HaveLen(1))
		Expect(readFile(backups[0])).To(Equal(old))
		Expect(backupFilesFor(dotsDir, "real-panel.ron")).To(BeEmpty())
		Expect(tempFilesIn(dotsDir)).To(BeEmpty())
		Expect(tempFilesIn(cosmicDir)).To(BeEmpty())
	})

	It("creates the target of a dangling symlink and keeps the link", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks")
		}
		Expect(os.MkdirAll(cosmicDir, 0o755)).To(Succeed())
		dotsDir := filepath.Join(fixtures, "dotfiles")
		Expect(os.MkdirAll(dotsDir, 0o755)).To(Succeed())
		target := filepath.Join(dotsDir, "new-panel.ron")
		linkPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		Expect(os.Symlink(target, linkPath)).To(Succeed())

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())

		info, err := os.Lstat(linkPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
		Expect(readFile(target)).To(ContainSubstring("height: 32"))
		Expect(backupFilesFor(cosmicDir, "com.system76.CosmicPanel.ron")).To(BeEmpty())
	})

	It("refuses a non-regular symlink target such as /dev/null", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks and /dev/null")
		}
		Expect(os.MkdirAll(cosmicDir, 0o755)).To(Succeed())
		linkPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		Expect(os.Symlink("/dev/null", linkPath)).To(Succeed())

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring("not a regular file")))
		info, lstatErr := os.Lstat(linkPath)
		Expect(lstatErr).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
	})

	It("rejects a symlink loop", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix symlinks")
		}
		Expect(os.MkdirAll(cosmicDir, 0o755)).To(Succeed())
		a := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		b := filepath.Join(cosmicDir, "loop.ron")
		Expect(os.Symlink(b, a)).To(Succeed())
		Expect(os.Symlink(a, b)).To(Succeed())

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring("too many symbolic links")))
	})

	It("refuses a read-only file without replacing it", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("requires non-root Unix permissions")
		}
		panelPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		old := "(output: \"readonly\")\n"
		seedFile(panelPath, old, 0o444)
		DeferCleanup(func() { _ = os.Chmod(panelPath, 0o600) })

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(HaveOccurred())
		Expect(readFile(panelPath)).To(Equal(old))
		Expect(backupFilesFor(cosmicDir, "com.system76.CosmicPanel.ron")).To(BeEmpty())
		Expect(tempFilesIn(cosmicDir)).To(BeEmpty())
	})

	It("preserves mode 0600 on an existing file", func() {
		if runtime.GOOS == "windows" {
			Skip("requires Unix permissions")
		}
		panelPath := filepath.Join(cosmicDir, "com.system76.CosmicPanel.ron")
		seedFile(panelPath, "(output: \"private\")\n", 0o600)

		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).NotTo(HaveOccurred())
		info, err := os.Stat(panelPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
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
		Entry("rejects empty input", "", "theme_mode", "Dark", "", false),
		Entry("rejects unclosed outer struct", "(theme_mode: Light", "theme_mode", "Dark", "", false),
		Entry("rejects extra closing paren", "(theme_mode: Light))", "theme_mode", "Dark", "", false),
		Entry("rejects mismatched inner bracket", "(items: [1, 2), theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects unclosed string", "(note: \"unclosed, theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects unclosed block comment", "(/* unclosed, theme_mode: Light)", "theme_mode", "Dark", "", false),
		Entry("rejects non-struct outer array", "[1, 2, 3]", "theme_mode", "Dark", "", false),
	)
})
