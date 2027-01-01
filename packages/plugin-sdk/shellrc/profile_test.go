package shellrc_test

import (
	"encoding/binary"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	rc "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	utf8Mark    = "\xef\xbb\xbf"
	profileName = "profile.Ps1"
	firstEntry  = "$env:FOO = 'one'"
	secondEntry = "$env:BAR = 'two'"
)

func wide(text string, order binary.AppendByteOrder) string {
	var b strings.Builder
	for _, unit := range utf16.Encode([]rune("\ufeff" + text)) {
		b.Write(order.AppendUint16(nil, unit))
	}
	return b.String()
}

func contents(path string) string {
	GinkgoHelper()
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	Expect(err).NotTo(HaveOccurred())
	return string(data)
}

var _ = Describe("PowerShell profile files", func() {
	var path string
	BeforeEach(func() { path = filepath.Join(GinkgoT().TempDir(), profileName) })
	seed := func(data string) { GinkgoHelper(); Expect(os.WriteFile(path, []byte(data), 0600)).To(Succeed()) }
	block := func(eol string, entries ...string) string {
		return strings.Join([]string{rc.Start, rc.Comment, strings.Join(entries, eol), rc.End, ""}, eol)
	}
	It("creates missing and empty profiles with UTF-8 BOM and CRLF", func() {
		for _, empty := range []bool{false, true} {
			if empty {
				seed("")
			}
			Expect(rc.Apply(path, []string{firstEntry})).To(BeTrue())
			Expect(contents(path)).To(Equal(utf8Mark + block("\r\n", firstEntry)))
			Expect(rc.OnlyBlock(path)).To(BeTrue())
			Expect(rc.Apply(path, []string{firstEntry})).To(BeFalse())
		}
	})
	DescribeTable("preserves bytes around the block, encoding and dominant newlines", func(encode func(string) string, eol string) {
		original := "# José 🐚\r\n# two\n# three" + eol + "# end"
		seed(encode(original))
		const added = "$env:TOOL = 'été'"
		Expect(rc.MergeLegacy(path, []string{added}, nil)).To(BeTrue())
		Expect(contents(path)).To(Equal(encode(original + eol + block(eol, added))))
		Expect(rc.Merge(path, []string{firstEntry})).To(BeTrue())
		exists, entries, err := rc.Read(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(exists).To(BeTrue())
		Expect(entries).To(Equal([]string{added, firstEntry}))
		Expect(rc.OnlyBlock(path)).To(BeFalse())
		Expect(rc.RemoveEntries(path, entries, []string{added}, false)).To(Equal([]string{firstEntry}))
		Expect(contents(path)).To(Equal(encode(original + eol + block(eol, added))))
		Expect(rc.Apply(path, nil)).To(BeTrue())
		Expect(contents(path)).To(Equal(encode(original + eol)))
		backups, err := filepath.Glob(path + ".devex-bak-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(HaveLen(1))
		Expect(contents(backups[0])).To(Equal(encode(original)))
	},
		Entry("UTF-8", func(s string) string { return utf8Mark + s }, "\r\n"),
		Entry("UTF-16 LE", func(s string) string { return wide(s, binary.LittleEndian) }, "\r\n"),
		Entry("UTF-16 BE", func(s string) string { return wide(s, binary.BigEndian) }, "\n"),
	)
	It("keeps ANSI bytes and refuses ambiguous non-ASCII writes", func() {
		const original = "# Andr\xe9\r\n"
		seed(original)
		Expect(rc.Apply(path, []string{firstEntry})).To(BeTrue())
		before := original + block("\r\n", firstEntry)
		Expect(contents(path)).To(Equal(before))
		_, err := rc.Merge(path, []string{"echo 'é'"})
		Expect(err).To(MatchError(And(ContainSubstring("5.1"), ContainSubstring("UTF-8 with BOM"))))
		Expect(contents(path)).To(Equal(before))
	})
	DescribeTable("refuses lossy decoding", func(raw string) {
		seed(raw)
		_, _, err := rc.Read(path)
		Expect(err).To(HaveOccurred())
		_, err = rc.OnlyBlock(path)
		Expect(err).To(HaveOccurred())
		_, err = rc.RemoveEntries(path, []string{firstEntry}, nil, false)
		Expect(err).To(HaveOccurred())
		_, err = rc.Apply(path, []string{firstEntry})
		Expect(err).To(HaveOccurred())
		Expect(contents(path)).To(Equal(raw))
	},
		Entry("odd length", "\xff\xfeX"),
		Entry("lone surrogate", "\xfe\xff\xd8\x01"),
		Entry("UTF-32 LE", "\xff\xfe\x00\x00"),
		Entry("UTF-32 BE", "\x00\x00\xfe\xff"),
		Entry("malformed UTF-8", utf8Mark+"\xff"),
	)
})
