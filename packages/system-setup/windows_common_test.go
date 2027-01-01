package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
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
		Expect(finishWindowsRecord(path, featuresCommand, windowsRecordHead{}, false, true)).NotTo(Succeed())
	})
})
