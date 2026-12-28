package main

import (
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
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
			_, err = runKDE(plugin, command, &KDESettings{BackupDir: dir}, KDEItem{ID: "second"})
			Expect(err).To(MatchError(ContainSubstring(command + " takes one directory")))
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
})
