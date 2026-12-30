package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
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

var cosmicFakes = []string{"cosmic-settings", "cosmic-comp", "tar"}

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
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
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
	config := func(name string) string {
		content, err := os.ReadFile(filepath.Join(configDir, name))
		Expect(err).NotTo(HaveOccurred())
		return string(content)
	}
	// A regular file where the COSMIC config directory belongs makes every write fail.
	blockConfigDir := func() {
		Expect(os.MkdirAll(filepath.Dir(configDir), 0o700)).To(Succeed())
		Expect(os.WriteFile(configDir, nil, 0o600)).To(Succeed())
	}
	existingConfigDir := func() {
		Expect(os.MkdirAll(configDir, 0o700)).To(Succeed())
	}

	contracts := []desktopContract{
		{
			command: "configure",
			routes: func() {
				resp, err := runCosmic(plugin, "configure", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(resp.Results[0].Changes).To(HaveLen(3))
				Expect(config("com.system76.CosmicPanel.ron")).To(ContainSubstring(`id: "cosmic-applet-launcher"`))
				Expect(config("com.system76.CosmicBackground.ron")).To(ContainSubstring(`mode: Zoom`))
				Expect(config("com.system76.CosmicComp.ron")).To(ContainSubstring(`border_radius: 12`))
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				_, err := runCosmic(plugin, "configure", nil)
				Expect(err).To(MatchError(ContainSubstring("failed to create COSMIC config directory")))
				noNativeCalls()
			},
		},
		{
			command: "set-background",
			routes: func() {
				existingConfigDir()
				wallpaper := fixture("wall.png", "image")
				_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: wallpaper})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("com.system76.CosmicBackground.ron")).To(ContainSubstring(`wallpaper: Some("` + strings.ReplaceAll(wallpaper, `\`, `\\`) + `")`))
				noNativeCalls()
			},
			fails: func() {
				blockConfigDir()
				wallpaper := fixture("wall.png", "image")
				_, err := runCosmic(plugin, "set-background", &CosmicSettings{Wallpaper: wallpaper})
				Expect(err).To(MatchError(ContainSubstring("failed to set wallpaper")))
				noNativeCalls()
			},
		},
		{
			command: "configure-panel",
			routes: func() {
				existingConfigDir()
				_, err := runCosmic(plugin, "configure-panel", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(config("com.system76.CosmicPanel.ron")).To(ContainSubstring(`height: 32`))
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
				existingConfigDir()
				_, err := runCosmic(plugin, "configure-comp", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(config("com.system76.CosmicComp.ron")).To(ContainSubstring(`active_hint: true`))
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
				existingConfigDir()
				_, err := runCosmic(plugin, "apply-theme", &CosmicSettings{Theme: "Dark"})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("com.system76.CosmicTheme.ron")).To(ContainSubstring("theme_mode: Dark"))
				_, err = runCosmic(plugin, "apply-theme", nil, CosmicItem{Theme: "light"})
				Expect(err).NotTo(HaveOccurred())
				Expect(config("com.system76.CosmicTheme.ron")).To(ContainSubstring("theme_mode: Light"))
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
				_, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: fixtures})
				Expect(err).NotTo(HaveOccurred())
				calls := recorder.Calls("tar")
				Expect(calls).To(HaveLen(1))
				Expect(calls[0].ElevationRequested).To(BeFalse())
				Expect(calls[0].Args).To(HaveLen(5))
				Expect(calls[0].Args[0]).To(Equal("-czf"))
				Expect(filepath.Dir(calls[0].Args[1])).To(Equal(fixtures))
				Expect(filepath.Base(calls[0].Args[1])).To(MatchRegexp(`^cosmic-settings-\d{4}-\d{2}-\d{2}-\d{6}\.tar\.gz$`))
				Expect(calls[0].Args[2:]).To(Equal([]string{"-C", filepath.Join(os.Getenv("HOME"), ".config"), "cosmic"}))

				recorder.Reset()
				_, err = runCosmic(plugin, "backup", nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(filepath.Dir(recorder.Calls("tar")[0].Args[1])).To(Equal(filepath.Join(sdk.PathsForHome("").Backups(), "cosmic")))
				Expect(recorder.Calls("tar")[0].Args[1]).To(HavePrefix(os.Getenv("HOME")))
			},
			fails: func() {
				// The archive argv embeds the current time; the routes spec pins it, so any tar
				// invocation fails here.
				recorder.Fallback("tar", sdktest.Response{ExitCode: 42, Stderr: "tar failed\n"})
				_, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: fixtures})
				Expect(err).To(MatchError("failed to create backup: exit status 42"))
				Expect(recorder.Calls("tar")).To(HaveLen(1))
			},
		},
		{
			command: "restore",
			routes: func() {
				backup := fixture("backup.tar.gz", "archive")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				_, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("tar")).To(Equal([]sdktest.Call{{Args: []string{"-xzf", backup, "-C", filepath.Join(os.Getenv("HOME"), ".config")}}}))
			},
			fails: func() {
				backup := fixture("backup.tar.gz", "archive")
				sdktest.ProvideStdin(GinkgoT(), "y\n")
				recorder.Script("tar", []string{"-xzf", backup, "-C", filepath.Join(os.Getenv("HOME"), ".config")}, sdktest.Response{ExitCode: 42})
				_, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
				Expect(err).To(MatchError("failed to restore settings: exit status 42"))
			},
		},
	}

	It("declares protocol v2 metadata", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"cosmic"}))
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
		Expect(configDir).NotTo(BeADirectory())
		noNativeCalls()
	})

	It("describes configure without creating config files", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("configure").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Plugin).To(Equal("desktop-cosmic"))
		Expect(desc.Actions).To(HaveLen(3))
		Expect(configDir).NotTo(BeADirectory())
		noNativeCalls()
	})

	// Complete-failure policy (#157): configure writes its sections independently
	// and best-effort, failing only when no section could be written.
	Describe("configure section writes", func() {
		sections := []string{"com.system76.CosmicPanel.ron", "com.system76.CosmicBackground.ron", "com.system76.CosmicComp.ron"}
		// A directory where a section file belongs makes that write fail.
		blockSection := func(name string) {
			Expect(os.MkdirAll(filepath.Join(configDir, name), 0o700)).To(Succeed())
		}

		It("fails when every section write fails", func() {
			for _, section := range sections {
				blockSection(section)
			}
			var err error
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err = plugin.ExecuteRequest(context.Background(), sdk.NewRequest("configure"), nil)
			})
			Expect(err).To(MatchError(HavePrefix("cosmic configuration applied no settings: all 3 writes failed: open " + filepath.Join(configDir, sections[0]))))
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
				_, err = runCosmic(plugin, "configure", nil)
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Warning: Failed to configure panel"))
			Expect(output).To(ContainSubstring("Warning: Failed to configure desktop"))
			Expect(output).To(ContainSubstring("configuration complete!"))
			Expect(filepath.Join(configDir, sections[2])).To(BeARegularFile())
			noNativeCalls()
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
		Expect(configDir).NotTo(BeAnExistingFile())
		noNativeCalls()
	})

	It("detects a COSMIC Wayland session from the compositor fixture", func() {
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "")
		GinkgoT().Setenv("XDG_SESSION_TYPE", "wayland")
		existingConfigDir()
		_, err := runCosmic(plugin, "configure-comp", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(config("com.system76.CosmicComp.ron")).To(ContainSubstring("active_hint: true"))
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

	It("does not restore when the confirmation is declined or unreadable", func() {
		backup := fixture("backup.tar.gz", "archive")
		sdktest.ProvideStdin(GinkgoT(), "n\n")
		_, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
		Expect(err).NotTo(HaveOccurred())
		sdktest.CloseStdin(GinkgoT())
		_, err = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
		Expect(err).To(MatchError(ContainSubstring("failed to read user input")))
		noNativeCalls()
	})
})
