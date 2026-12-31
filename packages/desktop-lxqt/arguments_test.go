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

var _ = Describe("LXQt command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *LXQtPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), lxqtFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		dir = GinkgoT().TempDir()
		plugin = NewLXQtPlugin()
		Expect(os.MkdirAll(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "lxqt"), 0o700)).To(Succeed())
	})

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runLXQt(plugin, command, nil, LXQtItem{ID: "clock"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range lxqtFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "configure-openbox"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(LXQtItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range lxqtFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "configure-openbox"),
	)

	It("reports a backup under the directory it was given", func() {
		resp, err := runLXQt(plugin, "backup", nil, LXQtItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runLXQt(plugin, command, nil, LXQtItem{ID: dir}, LXQtItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runLXQt(plugin, command, &LXQtSettings{BackupDir: dir}, LXQtItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
	)

	It("keeps every backup made on the same day", func() {
		backups := map[string]bool{}
		for range 3 {
			resp, err := runLXQt(plugin, "backup", &LXQtSettings{BackupDir: dir})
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
		func(command string, settings func(string) *LXQtSettings, first func(string) LXQtItem, wantTwo, wantBoth string) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			configDir := filepath.Join(home, ".config", "lxqt")
			Expect(os.MkdirAll(configDir, 0o755)).To(Succeed())
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte("archive"), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(LXQtItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(LXQtItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range lxqtFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
			entries, err := os.ReadDir(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())
		},
		Entry("set-background", "set-background",
			func(f string) *LXQtSettings { return &LXQtSettings{Wallpaper: f} },
			func(f string) LXQtItem { return LXQtItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *LXQtSettings { return &LXQtSettings{Theme: "Fusion"} },
			func(string) LXQtItem { return LXQtItem{ID: "Fusion"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *LXQtSettings { return &LXQtSettings{BackupFile: f} },
			func(f string) LXQtItem { return LXQtItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
	)

	DescribeTable("skips restore without changes when confirmation is declined",
		func(answer string) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			backup := filepath.Join(dir, "backup.tar.gz")
			Expect(os.WriteFile(backup, []byte("archive"), 0o600)).To(Succeed())
			sdktest.ProvideStdin(GinkgoT(), answer)
			resp, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: backup})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal(backup))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			for _, fake := range lxqtFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
			Expect(filepath.Join(home, ".config")).NotTo(BeADirectory())
		},
		Entry("n", "n\n"),
		Entry("Enter", "\n"),
		Entry("no thanks", "no thanks\n"),
	)
})
