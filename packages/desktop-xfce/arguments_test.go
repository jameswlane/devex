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

var _ = Describe("XFCE command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *XFCEPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), xfceFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "XFCE")
		dir = GinkgoT().TempDir()
		plugin = NewXFCEPlugin()
	})

	scriptBackup := func() {
		scriptBackupFixture(recorder)
	}

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runXFCE(plugin, command, nil, XFCEItem{ID: "clock"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range xfceFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "configure-wm"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(XFCEItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range xfceFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "configure-wm"),
	)

	It("reports a backup under the directory it was given", func() {
		scriptBackup()
		resp, err := runXFCE(plugin, "backup", nil, XFCEItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runXFCE(plugin, command, nil, XFCEItem{ID: dir}, XFCEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runXFCE(plugin, command, &XFCESettings{BackupDir: dir}, XFCEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
	)

	It("keeps every backup made on the same day", func() {
		scriptBackup()
		backups := map[string]bool{}
		for range 3 {
			resp, err := runXFCE(plugin, "backup", &XFCESettings{BackupDir: dir})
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
	)

	DescribeTable("refuses a second value or both an argument and a setting",
		func(command string, settings func(string) *XFCESettings, first func(string) XFCEItem, wantTwo, wantBoth string) {
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte(validBackupXML), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(XFCEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(XFCEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range xfceFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("set-background", "set-background",
			func(f string) *XFCESettings { return &XFCESettings{Wallpaper: f} },
			func(f string) XFCEItem { return XFCEItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *XFCESettings { return &XFCESettings{Theme: "Greybird"} },
			func(string) XFCEItem { return XFCEItem{ID: "Greybird"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *XFCESettings { return &XFCESettings{BackupFile: f} },
			func(f string) XFCEItem { return XFCEItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
	)
})
