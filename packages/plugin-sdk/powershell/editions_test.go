package powershell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestPowerShell(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "PowerShell editions") }

const (
	remoteSigned = "RemoteSigned"
	restricted   = "Restricted"
	policyEnv    = "PSExecutionPolicyPreference"
	moduleEnv    = "PSModulePath"
	syntax       = "syntax"
)

func codes(path string) string {
	units := utf16.Encode([]rune(path))
	parts := make([]string, len(units))
	for i, n := range units {
		parts[i] = strconv.Itoa(int(n))
	}
	return strings.Join(parts, ",")
}

var _ = Describe("PowerShell queries", func() {
	It("ignores the working directory and falls back to the installed programs", func() {
		root := GinkgoT().TempDir()
		cwd := filepath.Join(root, "work")
		core := filepath.Join(root, "PowerShell", "7", "pwsh.exe")
		desktop := filepath.Join(root, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		for _, path := range []string{filepath.Join(cwd, "pwsh.exe"), core, desktop} {
			Expect(os.MkdirAll(filepath.Dir(path), 0700)).To(Succeed())
			Expect(os.WriteFile(path, nil, 0600)).To(Succeed())
		}
		GinkgoT().Chdir(cwd)
		// A file and a name no directory can have stand for PATH entries that can't be read.
		unreadable := filepath.Join(root, "bad\"<>name")
		GinkgoT().Setenv("PATH", strings.Join([]string{".", cwd, core, unreadable}, string(os.PathListSeparator)))
		GinkgoT().Setenv("ProgramFiles", root)
		GinkgoT().Setenv("SystemRoot", root)
		Expect(installed()).To(HaveExactElements(HaveField("Program", core), HaveField("Program", desktop)))
		GinkgoT().Chdir(filepath.Dir(core))
		GinkgoT().Setenv("PATH", filepath.Dir(core))
		Expect(installed()).To(HaveExactElements(HaveField("Program", core), HaveField("Program", desktop)))
		GinkgoT().Chdir(cwd)
		GinkgoT().Setenv("PATH", cwd)
		GinkgoT().Setenv("ProgramFiles", "")
		GinkgoT().Setenv("SystemRoot", "")
		Expect(installed()).To(BeEmpty())
	})
	It("reads the edition and a Unicode path independently of the console encoding", func() {
		path := filepath.Join(GinkgoT().TempDir(), "Renée 🐚.PS1")
		e, err := parse("pwsh.exe", "7.7.1|"+codes(path)+"|RemoteSigned|no|ok\r\n")
		Expect(err).NotTo(HaveOccurred())
		Expect(e).To(Equal(Edition{Program: "pwsh.exe", Name: coreName, Version: "7.7.1", Core: true, Profile: path, Policy: remoteSigned}))
		other, err := parse("powershell.exe", "5.1.26100|"+codes(path)+"||no|ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(other.Name).To(Equal(desktopName))
		Expect(other.Blocked).To(ContainSubstring("unreadable"))
	})
	It("names a later PowerShell after its own version", func() {
		e, err := parse("pwsh.exe", "8.0.1|"+codes(filepath.Join(GinkgoT().TempDir(), "p.ps1"))+"|RemoteSigned|no|ok")
		Expect(err).NotTo(HaveOccurred())
		Expect(e).To(And(HaveField("Name", "PowerShell 8"), HaveField("Core", true)))
		_, err = parse("powershell.exe", "4.0|"+codes(filepath.Join(GinkgoT().TempDir(), "p.ps1"))+"|RemoteSigned|no|ok")
		Expect(err).To(MatchError(ContainSubstring("unsupported PowerShell version")))
	})
	It("rejects malformed answers and relative or non-profile paths", func() {
		for _, s := range []string{"", "7.0", "7.0|70000||no|ok", "7.0|" + codes("relative.ps1") + "||no|ok", "7.0|" + codes(GinkgoT().TempDir()) + "||no|ok"} {
			_, err := parse("host", s)
			Expect(err).To(HaveOccurred(), s)
		}
	})
	It("scrubs inherited process policy and module search paths", func(ctx SpecContext) {
		GinkgoT().Setenv(policyEnv, "Bypass")
		GinkgoT().Setenv(moduleEnv, "unexpected")
		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		cmd := Command(ctx, Edition{Program: exe}, "probe")
		Expect(cmd.Args).To(Equal([]string{exe, "-NoProfile", "-NonInteractive", "-Command", "probe"}))
		Expect(cmd.Stdin).To(BeNil())
		for _, pair := range cmd.Env {
			key, _, _ := strings.Cut(pair, "=")
			Expect(strings.EqualFold(key, moduleEnv) || strings.EqualFold(key, policyEnv)).To(BeFalse())
		}
	})
	It("distinguishes administrator policy from local settings and syntax errors", func() {
		for _, policy := range []string{restricted, "AllSigned", ""} {
			e := Edition{Policy: policy}
			Expect(blocked(e, true, "ok")).To(And(ContainSubstring("Group Policy"), Not(ContainSubstring("Set-ExecutionPolicy"))))
			Expect(blocked(e, false, "ok")).To(ContainSubstring("Set-ExecutionPolicy -Scope CurrentUser RemoteSigned"))
		}
		e := Edition{Policy: remoteSigned, Profile: filepath.Join(GinkgoT().TempDir(), "example.ps1")}
		Expect(blocked(e, false, syntax)).To(ContainSubstring("syntax error"))
		Expect(blocked(e, false, "blocked")).To(ContainSubstring("could not load"))
	})
	It("retries errors, isolates cached answers and rechecks after edits", func(ctx SpecContext) {
		calls := 0
		failure := errors.New("query failed")
		restore := UseForTest(func(context.Context) ([]Edition, error) {
			calls++
			if calls == 1 {
				return nil, failure
			}
			return []Edition{{Name: coreName, Core: true, Policy: strconv.Itoa(calls)}}, nil
		})
		DeferCleanup(restore)
		_, err := Editions(ctx)
		Expect(err).To(MatchError(failure))
		result, err := Editions(ctx)
		Expect(err).NotTo(HaveOccurred())
		result[0].Policy = "changed"
		Expect(Editions(ctx)).To(HaveExactElements(HaveField("Policy", "2")))
		Expect(Recheck(ctx, result[0])).To(HaveField("Policy", "3"))
		Expect(Editions(ctx)).To(HaveExactElements(HaveField("Policy", "4")))
		cache.until = cache.until.Add(-cacheLifetime)
		Expect(Editions(ctx)).To(HaveExactElements(HaveField("Policy", "5")))
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		_, err = Editions(canceled)
		Expect(err).To(MatchError(context.Canceled))
	})
	It("does not discover a host on other platforms", func(ctx SpecContext) {
		if runtime.GOOS != "windows" {
			Expect(Editions(ctx)).To(BeEmpty())
		}
	})
})
