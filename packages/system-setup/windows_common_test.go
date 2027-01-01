package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("The check for WSL", func() {
	It("reads the UTF-16 output of wsl.exe", func() {
		output := "Default Version: 2\r\n"
		Expect(reportsWSL(output)).To(BeTrue())
		Expect(reportsWSL(strings.Join(strings.Split(output, ""), "\x00") + "\x00")).To(BeTrue())
		Expect(reportsWSL("U\x00s\x00a\x00g\x00e\x00")).To(BeFalse())
	})
	It("installs WSL without a distribution and says so", func() {
		if runtime.GOOS == "windows" {
			Skip("The recorder stands in for sudo")
		}
		recorder := sdktest.NewRecorder(GinkgoT(), "wsl")
		plugin := &SystemSetupPlugin{}
		Expect(plugin.applyWSL()).To(Succeed())
		Expect(recorder.Calls("wsl")).To(HaveExactElements(HaveField("Args", []string{"--install", "--no-distribution"})))
		Expect(plugin.windowsConfigs()).To(ContainElement(And(HaveField("ID", "wsl"), HaveField("Description", ContainSubstring("without Ubuntu")))))
	})
})

var _ = Describe("Windows records", func() {
	It("replaces the record instead of writing through a link", func() {
		home := isolateHome()
		path, err := newWindowsRecord(sdk.PathsForHome(home), featuresCommand, windowsRecordHead{Version: 1})
		Expect(err).NotTo(HaveOccurred())
		// A hard link needs no administrator rights on Windows.
		other := filepath.Join(home, "other.txt")
		Expect(os.WriteFile(other, []byte("keep"), 0o600)).To(Succeed())
		Expect(os.Remove(path)).To(Succeed())
		Expect(os.Link(other, path)).To(Succeed())

		Expect(saveWindowsRecord(path, featuresCommand, windowsRecordHead{Version: 1, Command: featuresCommand})).To(Succeed())
		Expect(fs.ReadFile(os.DirFS(home), "other.txt")).To(Equal([]byte("keep")))
		var head windowsRecordHead
		Expect(readWindowsRecord(path, featuresCommand, &head, &head)).To(Succeed())
		entries, err := os.ReadDir(filepath.Dir(path))
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveLen(1), "no temporary file is left")
	})

	It("reports a record it can't write", func() {
		path := filepath.Join(GinkgoT().TempDir(), "missing", "record.json")
		Expect(saveWindowsRecord(path, featuresCommand, windowsRecordHead{})).To(MatchError(ContainSubstring("write the features record")))
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			Expect(finishWindowsRecord(path, featuresCommand, windowsRecordHead{Command: featuresCommand}, false, true)).NotTo(Succeed())
		})
		Expect(output).To(ContainSubstring(`{"version":0,"command":"features"}`))
	})

	It("does not print a terminal record it can't write, because it can hold passwords", func() {
		path := filepath.Join(GinkgoT().TempDir(), "missing", "record.json")
		record := terminalRecord{Files: []terminalFileRecord{{Changes: []terminalChange{
			{Section: "defaults", Key: []string{"environment"}, New: `{"TOKEN":"secret"}`},
		}}}}
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			Expect(finishWindowsRecord(path, terminalCommand, record, false, false)).To(MatchError(Not(ContainSubstring("secret"))))
		})
		Expect(output).To(And(ContainSubstring("--restore='"+path+"'"), Not(ContainSubstring("secret"))))
	})
})
