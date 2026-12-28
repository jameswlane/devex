package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("COSMIC command arguments", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *CosmicPlugin
		dir      string
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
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

	It("reports a backup under the directory it was given", func() {
		resp, err := runCosmic(plugin, "backup", nil, CosmicItem{ID: dir})
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(dir)
		Expect(ok).To(BeTrue(), "%+v", resp.Results)
		Expect(result.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("refuses more than one directory",
		func(command string) {
			_, err := runCosmic(plugin, command, nil, CosmicItem{ID: dir}, CosmicItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
			_, err = runCosmic(plugin, command, &CosmicSettings{BackupDir: dir}, CosmicItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
		},
		Entry(nil, "backup"),
	)

	It("keeps every backup made on the same day", func() {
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
})
