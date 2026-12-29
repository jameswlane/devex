package main

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("GNOME command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *GNOMEPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), gnomeFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
		dir = GinkgoT().TempDir()
		plugin = NewGNOMEPlugin()
	})

	scriptBackup := func() {
		recorder.Fallback("dconf", sdktest.Response{Stdout: "[group]\nkey=1\n"})
	}

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runGNOME(plugin, command, nil, "clock")
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range gnomeFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-dock"),
		Entry(nil, "install-extensions"),
		Entry(nil, "list-themes"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(GNOMEItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range gnomeFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "install-extensions"),
	)

	It("refuses a name in plan describe for install-extensions", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("install-extensions").Item(GNOMEItem{ID: "clock"}).Build())
		Expect(err).To(MatchError(ContainSubstring("install-extensions takes no arguments")))
		for _, fake := range gnomeFakes {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	})

	It("reports a backup under the directory it was given", func() {
		scriptBackup()
		resp, err := runGNOME(plugin, "backup", nil, dir)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runGNOME(plugin, command, nil, dir, "second")
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runGNOME(plugin, command, map[string]any{"backup_dir": dir}, "second")
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
		Entry(nil, "list-backups"),
	)

	It("reports listed backups under the directory it was given", func() {
		resp, err := runGNOME(plugin, "list-backups", nil, dir)
		Expect(err).NotTo(HaveOccurred())
		_, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
	})

	It("keeps every backup made on the same day", func() {
		scriptBackup()
		backups := map[string]bool{}
		for range 3 {
			resp, err := runGNOME(plugin, "backup", map[string]any{"backup_dir": dir})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Changes).To(HaveLen(1))
			backups[resp.Results[0].Changes[0].Name] = true
		}
		Expect(backups).To(HaveLen(3))
		for backup := range backups {
			Expect(backup).To(BeAnExistingFile())
		}
	})

	DescribeTable("counts a word after -- as a second value",
		func(command string) {
			req, err := sdk.RequestFromArgs(command, []string{"--dry-run", "first", "--", "second"})
			Expect(err).NotTo(HaveOccurred())
			_, err = sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring(command + " takes one ")))
		},
		Entry(nil, "set-background"),
		Entry(nil, "apply-theme"),
		Entry(nil, "restore"),
		Entry(nil, "backup"),
		Entry(nil, "configure-fonts"),
	)

	DescribeTable("refuses a second value or both an argument and a setting",
		func(command string, settings func(string) *GNOMESettings, first func(string) GNOMEItem, wantTwo, wantBoth string) {
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte("[/]\n"), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(GNOMEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(GNOMEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range gnomeFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("set-background", "set-background",
			func(f string) *GNOMESettings { return &GNOMESettings{Wallpaper: f} },
			func(f string) GNOMEItem { return GNOMEItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *GNOMESettings { return &GNOMESettings{Theme: "Yaru-dark"} },
			func(string) GNOMEItem { return GNOMEItem{ID: "Yaru-dark"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *GNOMESettings { return &GNOMESettings{BackupFile: f} },
			func(f string) GNOMEItem { return GNOMEItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
		Entry("configure-fonts", "configure-fonts",
			func(string) *GNOMESettings { return &GNOMESettings{Fonts: []string{"Fira Code 10"}} },
			func(string) GNOMEItem { return GNOMEItem{ID: "Fira Code 10"} },
			"configure-fonts takes one font, as an argument or with --fonts",
			"configure-fonts got a font as an argument and another from --fonts or your config; give only one",
		),
	)

	It("refuses multiple fonts in configure-fonts settings before dry-run", func() {
		for _, dryRun := range []bool{false, true} {
			_, err := sdktest.RunProvider(context.Background(), plugin,
				sdktest.NewRequest("configure-fonts").DryRun(dryRun).
					Settings(&GNOMESettings{Fonts: []string{"Fira Code 10", "Hack 10"}}).Build())
			Expect(err).To(MatchError(ContainSubstring("configure-fonts takes one font, as an argument or with --fonts")))
		}
		for _, fake := range gnomeFakes {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	})
})
