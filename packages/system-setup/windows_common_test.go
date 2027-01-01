package main

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type exitError int

func (c exitError) ExitCode() int { return int(c) }
func (c exitError) Error() string { return "exit" }

var _ = Describe("The check for WSL", func() {
	DescribeTable("works in every language", func(output string, err error, installed, builtIn bool) {
		isInstalled, isBuiltIn := hasWSL(output, err)
		Expect(isInstalled).To(Equal(installed))
		Expect(isBuiltIn).To(Equal(builtIn))
	},
		Entry("installed", "WSL-Version: 2.6.3.0", nil, true, false),
		Entry("only the installer", "D\x00a\x00s\x00", exitError(1), false, false),
		Entry("broken", "W\x00s\x00l\x00/\x00S\x00", exitError(1), true, false),
		Entry("built into an older Windows", "", exitError(-1), false, true),
		Entry("no wsl.exe", "", exec.ErrNotFound, false, false),
	)
	It("installs WSL without a distribution and says so", func() {
		if runtime.GOOS == "windows" {
			Skip("The recorder stands in for sudo")
		}
		recorder := sdktest.NewRecorder(GinkgoT(), "wsl")
		plugin := &SystemSetupPlugin{}
		Expect(plugin.applyWSL(context.Background())).To(Succeed())
		Expect(recorder.Calls("wsl")).To(HaveExactElements(HaveField("Args", []string{"--install", "--no-distribution"})))
		Expect(plugin.windowsConfigs(context.Background())).To(ContainElement(And(HaveField("ID", "wsl"), HaveField("Description", ContainSubstring("without Ubuntu")), HaveField("Downloads", true))))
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
