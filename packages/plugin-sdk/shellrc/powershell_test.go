package shellrc_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"

	rc "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	psShell     = "powershell"
	homeBin     = `~/.tool/bin`
	listCommand = "ls -Force"
)

var _ = Describe("PowerShell startup lines", func() {
	dialect := rc.ForPath(profileName)
	It("recognises existing aliases, scoped functions and environment variables only in profiles", func() {
		alias, err := rc.PowerShellAlias("ls", listCommand)
		Expect(err).NotTo(HaveOccurred())
		for _, own := range []string{`Function GLOBAL:Ls { }`, `function script:ls() {}`, `function ls{}`, `sal LS Get-Item`, `Set-Alias -Name 'LS' -Value dir`, `New-Alias "ls" dir`, `nal -Value dir -Name ls`, `Set-Alias -Option AllScope ls dir`, `Set-Alias -Force:$true ls dir`, `sal -Force -Scope:Global -Description 'my list' 'ls' dir`} {
			Expect(dialect.Conflicts(own, alias)).To(BeTrue(), own)
			Expect(rc.Conflicts(own, alias)).To(BeFalse())
		}
		Expect(dialect.Conflicts("# function ls\nfunction lsd {}", alias)).To(BeFalse())
		Expect(dialect.Conflicts("Set-Alias -Option AllScope list ls", alias)).To(BeFalse())
		Expect(dialect.Conflicts("$ENV:foo=2", firstEntry)).To(BeTrue())
		for _, name := range []string{"Path", "PSModulePath"} {
			Expect(dialect.Conflicts("$env:"+name+"=2", "$env:"+name+"=3")).To(BeFalse())
		}
	})
	It("writes a profile in a folder with a bracket, with one backup", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "Documents [personal")
		path := filepath.Join(dir, profileName)
		Expect(os.Mkdir(dir, 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte("# mine\r\n"), 0o600)).To(Succeed())
		Expect(rc.Merge(path, []string{"$env:A = 1"})).To(BeTrue())
		Expect(rc.Merge(path, []string{"$env:B = 2"})).To(BeTrue())
		Expect(os.ReadDir(dir)).To(HaveLen(2))
	})
	It("keeps the block where the user put it", func() {
		path := filepath.Join(GinkgoT().TempDir(), profileName)
		block := func(lines ...string) string {
			return strings.Join(append(append([]string{rc.Start, rc.Comment}, lines...), rc.End, ""), "\r\n")
		}
		const before, after = "\ufeff# first\r\n", "Use-Tool\r\n"
		Expect(os.WriteFile(path, []byte(before+block("$env:A = 1")+after), 0o600)).To(Succeed())
		Expect(rc.MergeLegacy(path, []string{"$env:A = 1"}, []string{"$env:A = 1"})).To(BeFalse())
		Expect(rc.Merge(path, []string{"$env:B = 2"})).To(BeTrue())
		Expect(os.ReadFile(path)).To(BeEquivalentTo(before + block("$env:A = 1", "$env:B = 2") + after))
		Expect(rc.Apply(path, nil)).To(BeTrue())
		Expect(os.ReadFile(path)).To(BeEquivalentTo(before + after))
	})
	It("keeps alias values distinct through apply, conflict detection and removal", func() {
		one, err := rc.PowerShellAlias("demo", "echo 'a  b'")
		Expect(err).NotTo(HaveOccurred())
		two, err := rc.PowerShellAlias("demo", "echo 'a b'")
		Expect(err).NotTo(HaveOccurred())
		Expect(dialect.Key(one)).NotTo(Equal(dialect.Key(two)))
		Expect(dialect.Conflicts(one, two)).To(BeTrue())
		path := filepath.Join(GinkgoT().TempDir(), profileName)
		Expect(rc.Apply(path, []string{one})).To(BeTrue())
		Expect(rc.RemoveEntries(path, []string{two}, nil, false)).To(BeEmpty())
		Expect(rc.RemoveEntries(path, []string{one}, nil, false)).To(Equal([]string{one}))
	})
	It("ignores spacing outside quotes only", func() {
		for one, two := range map[string]string{
			"$env:A  =\t'x y'":             "$env:A = 'x y'",
			"Use-Tool   -Name \"a`\"  b\"": "Use-Tool -Name \"a`\"  b\"",
			"Use-Tool ’it''s’   -All":      "Use-Tool ’it''s’ -All",
		} {
			Expect(dialect.Key(one)).To(Equal(dialect.Key(two)))
		}
		for one, two := range map[string]string{
			"$env:A = 'x  y'":              "$env:A = 'x y'",
			"$env:A = \"it's  on\"":        "$env:A = \"it's on\"",
			"$env:A = \"a`\"  b\"":         "$env:A = \"a`\" b\"",
			"$env:A = “x  y”":              "$env:A = “x y”",
			"Use-Tool 'C:\\a`'  -All '  '": "Use-Tool 'C:\\a`' -All ' '",
		} {
			Expect(dialect.Key(one)).NotTo(Equal(dialect.Key(two)))
		}
	})
	It("updates and removes an entry whose quoted spaces changed", func() {
		path := filepath.Join(GinkgoT().TempDir(), profileName)
		const wide, narrow = "$env:A = 'x  y'", "$env:A = 'x y'"
		Expect(rc.Apply(path, []string{wide})).To(BeTrue())
		Expect(rc.RemoveEntries(path, []string{narrow}, nil, false)).To(BeEmpty())
		Expect(rc.Apply(path, []string{narrow})).To(BeTrue())
		Expect(rc.Merge(path, []string{"$env:A   = 'x y'"})).To(BeFalse())
		Expect(rc.RemoveEntries(path, []string{"$env:A  = 'x y'"}, nil, false)).To(Equal([]string{narrow}))
	})
	It("rejects uncallable names without excluding command-like names", func() {
		for _, name := range strings.Fields("1 1kb 0x1f 1e3 5d .5 1,2 @at begin process end data filter trap throw try class enum using from define var dynamicparam clean workflow parallel sequence configuration do exit return switch x;echo") {
			_, err := rc.PowerShellAlias(name, "echo hello")
			Expect(err).To(MatchError(ContainSubstring("cannot call")), name)
		}
		for _, name := range strings.Fields("a:b %a a% a@b 7z .. ... g.s gp x+y catch param in default hidden static until elseif finally 2x") {
			_, err := rc.PowerShellAlias(name, "echo hello")
			Expect(err).NotTo(HaveOccurred(), name)
		}
	})
	It("quotes paths and guards the same directory regardless of the home spelling", func() {
		const want = `if (($env:PATH -split ';') -notcontains ($env:USERPROFILE + '\.tool\bin')) { $env:PATH = $env:USERPROFILE + '\.tool\bin;' + $env:PATH }`
		home, err := os.UserHomeDir()
		Expect(err).NotTo(HaveOccurred())
		for _, dir := range []string{homeBin, `$HOME/.tool/bin`, `${HOME}/.tool/bin`, `$env:USERPROFILE\.tool\bin`} {
			Expect(rc.PathEntry(psShell, dir)).To(Equal(want))
			line := `$ENV:Path = "` + strings.ToUpper(dir) + `;$env:PATH"`
			Expect(dialect.HasPath(line, homeBin)).To(BeTrue(), dir)
			Expect(dialect.Conflicts(line, want)).To(BeTrue(), dir)
			Expect(dialect.HasPath(line, filepath.Join(home, ".tool", "bin"))).To(BeTrue(), dir)
		}
		Expect(dialect.HasPath(`$env:Path = $HOME + '\.tool\bin;' + $env:Path`, homeBin)).To(BeTrue())
		Expect(dialect.HasPath(`if (Test-Path "$HOME\.tool\bin") { $env:PATH = "$HOME\.tool\bin;$env:PATH" }`, homeBin)).To(BeTrue())
		Expect(dialect.HasPath(`$env:PATH = "$env:PATH;" + $env:USERPROFILE + '\.tool\bin'`, homeBin)).To(BeTrue())
		Expect(dialect.HasPath(`if (Test-Path "$HOME\.tool\bin") { $env:PATH = "C:\tools;$env:PATH" }`, homeBin)).To(BeFalse())
		for _, line := range []string{
			`Write-Host 'set $env:PATH = "$HOME\.tool\bin;"'`,
			`Write-Host "set ` + "`" + `$env:PATH = $HOME\.tool\bin;"`,
			`Get-Date # $env:PATH = "$HOME\.tool\bin;"`,
			`$env:PATH = "C:\tools;$env:PATH" # "$HOME\.tool\bin"`,
		} {
			Expect(dialect.HasPath(line, homeBin)).To(BeFalse(), line)
		}
		for _, example := range [][2]string{{"<#", "#>"}, {"$a = @'", "'@"}, {`$a = @"`, `"@`}} {
			text := example[0] + "\r\n$env:PATH = '~\\.tool\\bin;'\r\nfunction ls {}\r\n" + example[1] + "\r\n"
			Expect(dialect.HasPath(text, homeBin)).To(BeFalse(), text)
			Expect(dialect.Conflicts(text, "function ls { dir }")).To(BeFalse(), text)
			Expect(dialect.HasPath(text+"$env:PATH = '~\\.tool\\bin;'", homeBin)).To(BeTrue(), text)
		}
		Expect(dialect.HasPath(`Write-Host '$env:PATH = 1'; $env:PATH += ';' + "$HOME\.tool\bin"`, homeBin)).To(BeTrue())
		Expect(dialect.HasPath(`# $env:PATH = "$HOME\.tool\bin;$env:PATH"`, homeBin)).To(BeFalse())
		Expect(dialect.HasPath(`$env:Path = "$HOME\.tool\bin-extra"`, homeBin)).To(BeFalse())
		Expect(dialect.HasPath(`$env:Path = "$HOME\.tool\bin extra"`, homeBin)).To(BeFalse())
		Expect(dialect.HasPath(wide(`$env:Path = "$HOME\.tool\bin"`, binary.LittleEndian), homeBin)).To(BeTrue())
		Expect(dialect.HasPath(rc.Start+"\n"+`$env:Path = "$HOME\.tool\bin"`+"\n"+rc.End, homeBin)).To(BeFalse())
		Expect(rc.PathEntry(psShell, "C:/It's ’me")).To(ContainSubstring(`'C:\It''s ’’me'`))
		for _, dir := range []string{"a;b", "a\nb", "a\rb"} {
			_, err := rc.PathEntry(psShell, dir)
			Expect(err).To(HaveOccurred())
		}
	})
	It("plans PowerShell merge additions without writing or repeating existing or conflicting entries", func() {
		ll, err := rc.PowerShellAlias("ll", "Get-ChildItem")
		Expect(err).NotTo(HaveOccurred())
		la, err := rc.PowerShellAlias("la", "Get-ChildItem -Force")
		Expect(err).NotTo(HaveOccurred())
		path := filepath.Join(GinkgoT().TempDir(), profileName)

		planned, err := rc.PlanMergeLegacy(path, []string{ll, la}, []string{ll, la})
		Expect(err).NotTo(HaveOccurred())
		Expect(planned).To(Equal([]string{ll, la}))
		Expect(path).NotTo(BeAnExistingFile())

		Expect(os.WriteFile(path, []byte(wide("function ll { dir }\r\n", binary.LittleEndian)), 0o600)).To(Succeed())
		planned, err = rc.PlanMergeLegacy(path, []string{ll, la}, []string{ll, la})
		Expect(err).NotTo(HaveOccurred())
		Expect(planned).To(Equal([]string{la}))

		changed, err := rc.MergeLegacy(path, []string{ll, la}, []string{ll, la})
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).To(BeTrue())
		Expect(rc.PlanMergeLegacy(path, []string{ll, la}, []string{ll, la})).To(BeEmpty())
	})
})
