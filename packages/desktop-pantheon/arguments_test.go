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

var _ = Describe("Pantheon command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *PantheonPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), pantheonFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "Pantheon")
		dir = GinkgoT().TempDir()
		plugin = NewPantheonPlugin()
	})

	scriptBackup := func() {
		recorder.Fallback("dconf", sdktest.Response{Stdout: "[group]\nkey=1\n"})
	}

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runPantheon(plugin, command, nil, PantheonItem{ID: "clock"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range pantheonFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-dock"),
		Entry(nil, "configure-wingpanel"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(PantheonItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range pantheonFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-dock"),
		Entry(nil, "configure-wingpanel"),
	)

	It("reports a backup under the directory it was given", func() {
		scriptBackup()
		resp, err := runPantheon(plugin, "backup", nil, PantheonItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runPantheon(plugin, command, nil, PantheonItem{ID: dir}, PantheonItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runPantheon(plugin, command, &PantheonSettings{BackupDir: dir}, PantheonItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
	)

	It("keeps every backup made on the same day", func() {
		scriptBackup()
		backups := map[string]bool{}
		for range 3 {
			resp, err := runPantheon(plugin, "backup", &PantheonSettings{BackupDir: dir})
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
		func(command string, settings func(string) *PantheonSettings, first func(string) PantheonItem, wantTwo, wantBoth string) {
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte("# Schema: /org/gnome/desktop/\n[interface]\ngtk-theme='elementary'\n"), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(PantheonItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(PantheonItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range pantheonFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("set-background", "set-background",
			func(f string) *PantheonSettings { return &PantheonSettings{Wallpaper: f} },
			func(f string) PantheonItem { return PantheonItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *PantheonSettings { return &PantheonSettings{Theme: "elementary"} },
			func(string) PantheonItem { return PantheonItem{ID: "elementary"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *PantheonSettings { return &PantheonSettings{BackupFile: f} },
			func(f string) PantheonItem { return PantheonItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
	)

	DescribeTable("skips restore without changes when confirmation is declined",
		func(answer string) {
			backup := filepath.Join(dir, "backup.conf")
			Expect(os.WriteFile(backup, []byte("# Schema: /org/gnome/desktop/\n[interface]\ngtk-theme='elementary'\n"), 0o600)).To(Succeed())
			sdktest.ProvideStdin(GinkgoT(), answer)
			resp, err := runPantheon(plugin, "restore", &PantheonSettings{BackupFile: backup})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal(backup))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			for _, fake := range pantheonFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("n", "n\n"),
		Entry("Enter", "\n"),
		Entry("no thanks", "no thanks\n"),
	)
})
