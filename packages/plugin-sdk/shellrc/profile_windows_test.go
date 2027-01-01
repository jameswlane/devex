package shellrc_test

import (
	"os"
	"path/filepath"

	rc "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PowerShell download marks", func() {
	It("never removes an Internet or restricted zone stream by replacing the profile", func() {
		path := filepath.Join(GinkgoT().TempDir(), profileName)
		Expect(rc.Apply(path, []string{firstEntry})).To(BeTrue())
		before := contents(path)
		stream := path + ":Zone.Identifier"
		for _, zone := range []string{"3", "4"} {
			mark := "[ZoneTransfer]\r\nZoneId=" + zone + "\r\n"
			Expect(os.WriteFile(stream, []byte(mark), 0600)).To(Succeed())
			_, err := rc.Merge(path, []string{secondEntry})
			Expect(err).To(MatchError(ContainSubstring("Unblock-File")))
			_, err = rc.PlanMergeLegacy(path, []string{secondEntry}, nil)
			Expect(err).To(MatchError(ContainSubstring("Unblock-File")))
			Expect(rc.PlanMergeLegacy(path, []string{firstEntry}, nil)).To(BeEmpty())
			for _, dryRun := range []bool{false, true} {
				_, err = rc.RemoveEntries(path, []string{firstEntry}, nil, dryRun)
				Expect(err).To(MatchError(ContainSubstring("Unblock-File")))
			}
			Expect(contents(path)).To(Equal(before))
			data, err := os.ReadFile(stream)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(Equal(mark))
		}
	})

	It("leaves no backup when it can't replace a read-only profile", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, profileName)
		Expect(os.WriteFile(path, []byte("# mine\r\n"), 0400)).To(Succeed())
		_, err := rc.Merge(path, []string{firstEntry})
		Expect(err).To(MatchError(os.ErrPermission))
		Expect(os.ReadDir(dir)).To(HaveExactElements(HaveField("Name()", profileName)))
		Expect(os.Chmod(path, 0600)).To(Succeed())
		Expect(rc.Merge(path, []string{firstEntry})).To(BeTrue())
		Expect(filepath.Glob(path + ".devex-bak-*")).To(HaveLen(1))
	})
})
