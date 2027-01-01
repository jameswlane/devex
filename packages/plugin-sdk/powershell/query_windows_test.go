package powershell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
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
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "test ' é.ps1")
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
			Expect(run("AllSigned").Blocked).NotTo(BeEmpty(), host.Name)
			Expect(os.WriteFile(path+":Zone.Identifier", []byte("[ZoneTransfer]\r\nZoneId=3\r\n"), 0600)).To(Succeed())
			Expect(run(remoteSigned).Blocked).To(ContainSubstring("Unblock-File"), host.Name)
			Expect(os.Remove(path)).To(Succeed())
		}
	})
})
