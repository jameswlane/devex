package main

import (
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
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
			_, err = runXFCE(plugin, command, &XFCESettings{BackupDir: dir}, XFCEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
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
})
