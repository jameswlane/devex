package main

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("KDE command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *KDEPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), kdeFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "KDE")
		dir = GinkgoT().TempDir()
		plugin = NewKDEPlugin()
	})

	scriptBackup := func() {
		testhost.SkipOnWindows(GinkgoT(), "the backup archives need GNU tar, gzip and POSIX paths and modes")
		requireHostTar()
		useHostTar(hostTar, hostGzip)
		config := filepath.Join(os.Getenv("HOME"), ".config")
		Expect(os.MkdirAll(config, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(config, "kdeglobals"), []byte("[General]\n"), 0o600)).To(Succeed())
	}

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runKDE(plugin, command, nil, KDEItem{ID: "clock"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range kdeFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "install-widgets"),
		Entry(nil, "list-widgets"),
		Entry(nil, "configure-widget"),
		Entry(nil, "list-themes"),
		Entry(nil, "restart-plasma"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(KDEItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range kdeFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
	)

	It("reports a backup under the directory it was given", func() {
		scriptBackup()
		resp, err := runKDE(plugin, "backup", nil, KDEItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runKDE(plugin, command, nil, KDEItem{ID: dir}, KDEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runKDE(plugin, command, &KDESettings{BackupDir: dir}, KDEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
		Entry(nil, "list-backups"),
	)

	It("reports listed backups under the directory it was given", func() {
		resp, err := runKDE(plugin, "list-backups", nil, KDEItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		_, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
	})

	It("keeps every backup made on the same day", func() {
		scriptBackup()
		backups := map[string]bool{}
		for range 3 {
			resp, err := runKDE(plugin, "backup", &KDESettings{BackupDir: dir})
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
		Entry(nil, "remove-widget"),
	)

	DescribeTable("refuses a second value or both an argument and a setting",
		func(command string, settings func(string) *KDESettings, first func(string) KDEItem, wantTwo, wantBoth string) {
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte("archive"), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(KDEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(KDEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range kdeFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("set-background", "set-background",
			func(f string) *KDESettings { return &KDESettings{Wallpaper: f} },
			func(f string) KDEItem { return KDEItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("remove-widget", "remove-widget",
			func(string) *KDESettings { return &KDESettings{Widget: "org.kde.plasma.notes"} },
			func(string) KDEItem { return KDEItem{ID: "org.kde.plasma.notes"} },
			"remove-widget takes one widget, as an argument or with --widget",
			"remove-widget got a widget as an argument and another from --widget or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *KDESettings { return &KDESettings{Theme: "BreezeDark"} },
			func(string) KDEItem { return KDEItem{ID: "BreezeDark"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *KDESettings { return &KDESettings{BackupFile: f} },
			func(f string) KDEItem { return KDEItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
		Entry("configure-fonts", "configure-fonts",
			func(string) *KDESettings { return &KDESettings{Fonts: []string{"Fira Code"}} },
			func(string) KDEItem { return KDEItem{ID: "Fira Code"} },
			"configure-fonts takes one font, as an argument or with --fonts",
			"configure-fonts got a font as an argument and another from --fonts or your config; give only one",
		),
	)

	It("refuses multiple fonts in configure-fonts settings before dry-run", func() {
		for _, dryRun := range []bool{false, true} {
			_, err := sdktest.RunProvider(context.Background(), plugin,
				sdktest.NewRequest("configure-fonts").DryRun(dryRun).
					Settings(&KDESettings{Fonts: []string{"Fira Code", "Hack"}}).Build())
			Expect(err).To(MatchError(ContainSubstring("configure-fonts takes one font, as an argument or with --fonts")))
		}
		for _, fake := range kdeFakes {
			Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
		}
	})
})
