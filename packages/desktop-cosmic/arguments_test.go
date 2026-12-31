package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

// writeCosmicBackup makes a backup of a dark theme setting, with these modes in it.
func writeCosmicBackup(path string, dirMode, fileMode int64) {
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	body := []byte("true\n")
	Expect(tw.WriteHeader(&tar.Header{Name: "cosmic/", Typeflag: tar.TypeDir, Mode: dirMode})).To(Succeed())
	Expect(tw.WriteHeader(&tar.Header{
		Name:     "cosmic/" + testThemeMode + "/v1/is_dark",
		Typeflag: tar.TypeReg,
		Mode:     fileMode,
		Size:     int64(len(body)),
	})).To(Succeed())
	_, err := tw.Write(body)
	Expect(err).NotTo(HaveOccurred())
	Expect(tw.Close()).To(Succeed())
	Expect(gz.Close()).To(Succeed())
	settingsfiletest.Write(map[string]string{path: archive.String()})
}

func writeValidCosmicBackup(dir string) string {
	path := filepath.Join(dir, "backup.tar.gz")
	writeCosmicBackup(path, 0o700, 0o600)
	return path
}

var _ = Describe("COSMIC command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *CosmicPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		GinkgoT().Setenv("XDG_CONFIG_HOME", "")
		GinkgoT().Setenv("XDG_DATA_HOME", GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_DATA_DIRS", GinkgoT().TempDir())
		dir = GinkgoT().TempDir()
		plugin = NewCosmicPlugin()
	})

	DescribeTable("refuses a name for a command that covers the whole desktop",
		func(command string) {
			_, err := runCosmic(plugin, command, nil, CosmicItem{ID: "clock"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range cosmicFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "configure-comp"),
	)

	DescribeTable("refuses a name when describing a command that covers the whole desktop",
		func(command string) {
			_, err := sdktest.DescribeProvider(context.Background(), plugin,
				sdktest.NewRequest(command).Item(CosmicItem{ID: "clock"}).Build())
			Expect(err).To(MatchError(ContainSubstring(command + " takes no arguments")))
			for _, fake := range cosmicFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
		},
		Entry(nil, "configure"),
		Entry(nil, "configure-panel"),
		Entry(nil, "configure-comp"),
	)

	It("reports a backup under the directory it was given", func() {
		settingsfiletest.Write(map[string]string{
			filepath.Join(os.Getenv("HOME"), ".config", "cosmic", testThemeMode, "v1", "is_dark"): "true\n",
		})
		resp, err := runCosmic(plugin, "backup", nil, CosmicItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runCosmic(plugin, command, nil, CosmicItem{ID: dir}, CosmicItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory, as an argument or with --backup-dir")))
			_, err = runCosmic(plugin, command, &CosmicSettings{BackupDir: dir}, CosmicItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " got a directory as an argument and another from --backup-dir or your config; give only one")))
		},
		Entry(nil, "backup"),
	)

	It("keeps every backup made on the same day", func() {
		settingsfiletest.Write(map[string]string{
			filepath.Join(os.Getenv("HOME"), ".config", "cosmic", testThemeMode, "v1", "is_dark"): "true\n",
		})
		backups := map[string]bool{}
		for range 3 {
			resp, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: dir})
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
		func(command string, settings func(string) *CosmicSettings, first func(string) CosmicItem, wantTwo, wantBoth string) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			configDir := filepath.Join(home, ".config", "cosmic")
			Expect(os.MkdirAll(configDir, 0o700)).To(Succeed())
			file := filepath.Join(dir, "fixture")
			Expect(os.WriteFile(file, []byte("archive"), 0o600)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Item(first(file)).Item(CosmicItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantTwo)))

				if command == "restore" && !dryRun {
					sdktest.ProvideStdin(GinkgoT(), "y\n")
				}
				_, err = sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest(command).DryRun(dryRun).Settings(settings(file)).Item(CosmicItem{ID: "second"}).Build())
				Expect(err).To(MatchError(ContainSubstring(wantBoth)))
			}
			for _, fake := range cosmicFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
			entries, err := os.ReadDir(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())
		},
		Entry("set-background", "set-background",
			func(f string) *CosmicSettings { return &CosmicSettings{Wallpaper: f} },
			func(f string) CosmicItem { return CosmicItem{ID: f} },
			"set-background takes one image, as an argument or with --wallpaper",
			"set-background got an image as an argument and another from --wallpaper or your config; give only one",
		),
		Entry("apply-theme", "apply-theme",
			func(string) *CosmicSettings { return &CosmicSettings{Theme: "dark"} },
			func(string) CosmicItem { return CosmicItem{ID: "dark"} },
			"apply-theme takes one theme, as an argument or with --theme",
			"apply-theme got a theme as an argument and another from --theme or your config; give only one",
		),
		Entry("restore", "restore",
			func(f string) *CosmicSettings { return &CosmicSettings{BackupFile: f} },
			func(f string) CosmicItem { return CosmicItem{ID: f} },
			"restore takes one backup file, as an argument or with --backup-file",
			"restore got a backup file as an argument and another from --backup-file or your config; give only one",
		),
	)

	DescribeTable("skips restore without changes when confirmation is declined",
		func(answer string) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			backup := writeValidCosmicBackup(dir)
			sdktest.ProvideStdin(GinkgoT(), answer)
			resp, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: backup})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Item).To(Equal(backup))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusSkipped))
			Expect(resp.Results[0].Changes).To(BeEmpty())
			for _, fake := range cosmicFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
			Expect(filepath.Join(home, ".config")).NotTo(BeADirectory())
		},
		Entry("n", "n\n"),
		Entry("Enter", "\n"),
		Entry("no thanks", "no thanks\n"),
	)

	DescribeTable("applies matching COSMIC themes and reports the exact given name",
		func(name, wantIsDark string) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			modeFile := filepath.Join(home, ".config", "cosmic", testThemeMode, "v1", "is_dark")

			dryResp, err := sdktest.RunProvider(context.Background(), plugin,
				sdktest.NewRequest("apply-theme").DryRun(true).Item(CosmicItem{ID: name}).Build())
			Expect(err).NotTo(HaveOccurred())
			dryRes, ok := dryResp.ResultFor(name)
			Expect(ok).To(BeTrue(), "%+v", dryResp.Results)
			Expect(dryRes.Status).To(Equal(sdk.StatusPlanned))
			Expect(modeFile).NotTo(BeAnExistingFile())

			resp, err := runCosmic(plugin, "apply-theme", nil, CosmicItem{ID: name})
			Expect(err).NotTo(HaveOccurred())
			res, ok := resp.ResultFor(name)
			Expect(ok).To(BeTrue(), "%+v", resp.Results)
			Expect(res.Status).To(Equal(sdk.StatusInstalled))
			Expect(settingsfiletest.Read(modeFile)).To(Equal(wantIsDark + "\n"))
			Expect(settingsfiletest.Read(filepath.Join(filepath.Dir(modeFile), "auto_switch"))).To(Equal("false\n"))
		},
		Entry("Light", "Light", "false"),
		Entry("Dark", "Dark", "true"),
		Entry("Cosmic-Light", "Cosmic-Light", "false"),
		Entry("COSMIC-Dark", "COSMIC-Dark", "true"),
	)

	DescribeTable("refuses unsupported themes before dry-run or writing",
		func(name string) {
			home := GinkgoT().TempDir()
			GinkgoT().Setenv("HOME", home)
			configDir := filepath.Join(home, ".config", "cosmic")
			Expect(os.MkdirAll(configDir, 0o700)).To(Succeed())
			for _, dryRun := range []bool{false, true} {
				_, err := sdktest.RunProvider(context.Background(), plugin,
					sdktest.NewRequest("apply-theme").DryRun(dryRun).Item(CosmicItem{ID: name}).Build())
				Expect(err).To(MatchError(ContainSubstring("light, dark, cosmic-light, or cosmic-dark")))
			}
			for _, fake := range cosmicFakes {
				Expect(recorder.Calls(fake)).To(BeEmpty(), fake)
			}
			entries, err := os.ReadDir(configDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(BeEmpty())
		},
		Entry("unknown name", "Nord"),
		Entry("non-cosmic dark theme", "Adwaita-dark"),
	)
})
