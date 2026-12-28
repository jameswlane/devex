package main

import (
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
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
			_, err = runGNOME(plugin, command, map[string]any{"backup_dir": dir}, "second")
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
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
})
