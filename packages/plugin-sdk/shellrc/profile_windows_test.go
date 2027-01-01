package shellrc_test

import (
	"os"
	"path/filepath"

	rc "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/windows"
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
			Expect(os.WriteFile(path, append([]byte(before), firstEntry+"\r\n"...), 0600)).To(Succeed())
			Expect(os.WriteFile(stream, []byte(mark), 0600)).To(Succeed())
			_, err = rc.PlanMergeLegacy(path, []string{firstEntry}, nil)
			Expect(err).To(MatchError(ContainSubstring("Unblock-File")), "the run would drop the repeated entry")
			Expect(os.WriteFile(path, []byte(before), 0600)).To(Succeed())
			Expect(os.WriteFile(stream, []byte(mark), 0600)).To(Succeed())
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

	It("refuses a read-only profile in the plan and the run", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, profileName)
		Expect(os.WriteFile(path, []byte("# mine\r\n"), 0400)).To(Succeed())
		_, err := rc.PlanMergeLegacy(path, []string{firstEntry}, nil)
		Expect(err).To(MatchError(os.ErrPermission))
		_, err = rc.Merge(path, []string{firstEntry})
		Expect(err).To(MatchError(os.ErrPermission))
		Expect(os.ReadDir(dir)).To(HaveExactElements(HaveField("Name()", profileName)))
	})

	It("leaves no backup when it can't replace an open profile", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, profileName)
		Expect(os.WriteFile(path, []byte("# mine\r\n"), 0600)).To(Succeed())
		name, err := windows.UTF16PtrFromString(path)
		Expect(err).NotTo(HaveOccurred())
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, 0, 0)
		Expect(err).NotTo(HaveOccurred())
		_, err = rc.Merge(path, []string{firstEntry})
		Expect(windows.CloseHandle(handle)).To(Succeed())
		Expect(err).To(HaveOccurred())
		Expect(os.ReadDir(dir)).To(HaveExactElements(HaveField("Name()", profileName)))
		Expect(rc.Merge(path, []string{firstEntry})).To(BeTrue())
		Expect(filepath.Glob(path + ".devex-bak-*")).To(HaveLen(1))
	})
})
