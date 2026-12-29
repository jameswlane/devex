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

var _ = Describe("MATE command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *MATEPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), mateFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "MATE")
		dir = GinkgoT().TempDir()
		plugin = NewMATEPlugin()
	})

	scriptBackup := func() {
		recorder.Fallback("dconf", sdktest.Response{Stdout: "[group]\nkey=1\n"})
	}

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runMATE(plugin, command, nil, MATEItem{ID: "clock"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range mateFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "install-applets"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(MATEItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range mateFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
	)

	It("reports a backup under the directory it was given", func() {
		scriptBackup()
		resp, err := runMATE(plugin, "backup", nil, MATEItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runMATE(plugin, command, nil, MATEItem{ID: dir}, MATEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runMATE(plugin, command, &MATESettings{BackupDir: dir}, MATEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
	)

	It("keeps every backup made on the same day", func() {
		scriptBackup()
		backups := map[string]bool{}
		for range 3 {
			resp, err := runMATE(plugin, "backup", &MATESettings{BackupDir: dir})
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
		func(command string, settings func(string) *MATESettings, first func(string) MATEItem, wantTwo, wantBoth string) {
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte("[panel]\n"), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(MATEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(MATEItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range mateFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("set-background", "set-background",
			func(f string) *MATESettings { return &MATESettings{Wallpaper: f} },
			func(f string) MATEItem { return MATEItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *MATESettings { return &MATESettings{Theme: "TraditionalOk"} },
			func(string) MATEItem { return MATEItem{ID: "TraditionalOk"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *MATESettings { return &MATESettings{BackupFile: f} },
			func(f string) MATEItem { return MATEItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
	)

	DescribeTable("skips restore without changes when confirmation is declined",
		func(answer string) {
			backup := filepath.Join(dir, "backup.conf")
			Expect(os.WriteFile(backup, []byte("[panel]\n"), 0o600)).To(Succeed())
			sdktest.ProvideStdin(GinkgoT(), answer)
			resp, err := runMATE(plugin, "restore", &MATESettings{BackupFile: backup})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal(backup))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			for _, fake := range mateFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry("n", "n\n"),
		Entry("Enter", "\n"),
		Entry("no thanks", "no thanks\n"),
	)
})
