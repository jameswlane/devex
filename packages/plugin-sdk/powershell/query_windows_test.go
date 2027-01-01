package powershell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/windows"
)

var _ = Describe("Windows PowerShell hosts", func() {
	It("refuses a redirected home before discovery or recheck, except for fake queries", func(ctx SpecContext) {
		GinkgoT().Setenv("USERPROFILE", GinkgoT().TempDir())
		_, err := Editions(ctx)
		Expect(err).To(MatchError(ContainSubstring("redirected home")))
		_, err = Recheck(ctx, Edition{})
		Expect(err).To(MatchError(ContainSubstring("redirected home")))
		DeferCleanup(UseForTest(func(context.Context) ([]Edition, error) { return []Edition{{Name: coreName}}, nil }))
		Expect(Editions(ctx)).To(HaveLen(1))
	})
	It("queries installed hosts read-only and names a host that cannot start", func(ctx SpecContext) {
		all, err := Editions(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(all).NotTo(BeEmpty())
		for _, e := range all {
			GinkgoWriter.Printf("queried %s %s, policy %q\n", e.Name, e.Version, e.Policy)
			Expect(filepath.IsAbs(e.Program)).To(BeTrue())
			Expect(filepath.IsAbs(e.Profile)).To(BeTrue())
			Expect(Recheck(ctx, e)).To(Equal(e))
		}
		_, err = ask(ctx, Edition{Name: desktopName, Program: filepath.Join(GinkgoT().TempDir(), "missing.exe")})
		Expect(err).To(MatchError(ContainSubstring(desktopName)))
	})
	It("detects syntax, download marks and signing requirements without executing a temporary script", func(ctx SpecContext) {
		all, err := installed()
		Expect(err).NotTo(HaveOccurred())
		// A bracket must not select the valid script in the sibling directory.
		root := GinkgoT().TempDir()
		dir := filepath.Join(root, "dir[1] [x")
		path := filepath.Join(dir, "test ' é.ps1")
		Expect(os.MkdirAll(dir, 0700)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(root, "dir1 [x"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(root, "dir1 [x", filepath.Base(path)), nil, 0600)).To(Succeed())
		query := strings.Replace(probe, "$PROFILE.CurrentUserCurrentHost", Quote(path), 1)
		for _, host := range all {
			run := func(policy string) Edition {
				GinkgoHelper()
				timeout, cancel := context.WithTimeout(ctx, time.Minute)
				defer cancel()
				cmd := Command(timeout, host, query)
				cmd.Env = append(cmd.Env, policyEnv+"="+policy)
				output, err := cmd.Output()
				Expect(timeout.Err()).NotTo(HaveOccurred(), host.Name)
				Expect(err).NotTo(HaveOccurred(), host.Name)
				e, err := parse(host.Program, string(output))
				Expect(err).NotTo(HaveOccurred(), string(output))
				return e
			}
			Expect(os.WriteFile(path, []byte("if ("), 0600)).To(Succeed())
			broken := run(remoteSigned)
			if broken.Policy != remoteSigned {
				Skip("Group Policy overrides the process policy")
			}
			Expect(broken.Blocked).To(ContainSubstring("syntax error"), host.Name)
			Expect(os.WriteFile(path, []byte("throw 'must not run'"), 0600)).To(Succeed())
			Expect(run(remoteSigned).Blocked).To(BeEmpty(), host.Name)
			locked, err := windows.UTF16PtrFromString(path)
			Expect(err).NotTo(HaveOccurred())
			handle, err := windows.CreateFile(locked, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
			Expect(err).NotTo(HaveOccurred())
			unreadable := run(remoteSigned).Blocked
			Expect(windows.CloseHandle(handle)).To(Succeed())
			Expect(unreadable).To(ContainSubstring("could not load"), host.Name)
			Expect(run("AllSigned").Blocked).NotTo(BeEmpty(), host.Name)
			Expect(os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600)).To(Succeed())
			Expect(run(remoteSigned).Blocked).To(ContainSubstring("Unblock-File"), host.Name)
			Expect(os.Remove(path)).To(Succeed())
		}
	})
	It("reads a download mark, and finds none where Windows calls the stream name invalid", func() {
		path := filepath.Join(GinkgoT().TempDir(), "pro[f]ile.ps1")
		Expect(os.WriteFile(path, nil, 0600)).To(Succeed())
		Expect(Downloaded(path)).To(BeFalse())
		Expect(os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600)).To(Succeed())
		Expect(Downloaded(path)).To(BeTrue())
		// A drive without named streams gives this answer for every file.
		_, err := readStream(path+"|", "Zone.Identifier")
		Expect(err).To(MatchError(windows.ERROR_INVALID_NAME))
		Expect(Downloaded(path + "|")).To(BeFalse())
	})
	It("reports a download mark that can't be read", func() {
		path := filepath.Join(GinkgoT().TempDir(), "profile.ps1")
		Expect(os.WriteFile(path, nil, 0600)).To(Succeed())
		stream := path + ":Zone.Identifier"
		Expect(os.WriteFile(stream, nil, 0600)).To(Succeed())
		name, err := windows.UTF16PtrFromString(stream)
		Expect(err).NotTo(HaveOccurred())
		handle, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
		Expect(err).NotTo(HaveOccurred())
		_, err = Downloaded(path)
		Expect(windows.CloseHandle(handle)).To(Succeed())
		Expect(err).To(MatchError(ContainSubstring("check profile download mark")))
	})
})
