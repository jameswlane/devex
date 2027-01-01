package shellrc_test

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	rc "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Loading a temporary PowerShell profile", func() {
	It("guards PATH and aliases twice per session without running their values at load", func(ctx SpecContext) {
		hosts, err := powershell.Editions(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(hosts).NotTo(BeEmpty())
		dir := GinkgoT().TempDir()
		guard, err := rc.PathEntry(psShell, homeBin)
		Expect(err).NotTo(HaveOccurred())
		entries := make([]string, 1, 12)
		entries[0] = guard
		shadow, err := rc.PowerShellAlias("Remove-Item", "throw 'alias ran during setup'; #")
		Expect(err).NotTo(HaveOccurred())
		entries = append(entries, shadow)
		for name, value := range map[string]string{
			"ls":           listCommand,
			"md":           "md -ErrorAction Ignore",
			"mkdir":        "mkdir -Force",
			"gci":          "gci;Write-Output done #",
			"dir":          "dir|Select-Object -First 1 #",
			"gp":           "Write-Output 'a  b'",
			"Write-Output": "Write-Output",
			"..":           "Write-Output 'safe'",
			"hostile":      `x’)) @args }; $global:escaped = 1; #`,
			"other":        `x')) @args }; throw 'escaped'; #`,
		} {
			line, err := rc.PowerShellAlias(name, value)
			Expect(err).NotTo(HaveOccurred())
			entries = append(entries, line)
		}
		files := make([]string, 0, 3)
		for name, seed := range map[string]string{
			"new.ps1": "",
			"le.ps1":  wide("# 漢\r\n", binary.LittleEndian),
			"be.ps1":  wide("# é\r\n", binary.BigEndian),
		} {
			path := filepath.Join(dir, name)
			Expect(os.WriteFile(path, []byte(seed), 0600)).To(Succeed())
			Expect(rc.Apply(path, entries)).To(BeTrue())
			files = append(files, powershell.Quote(path))
		}
		script := `
$ErrorActionPreference = 'Stop'
$global:escaped = 0
foreach ($file in @(` + strings.Join(files, ",") + `)) {
    . $file
    . $file
    if ($global:escaped) { throw 'alias ran at load' }
    if ((gp 'ok') -join ':' -ne 'a  b:ok') { throw 'argument forwarding' }
    foreach ($i in 1, 2) {
        $null = md "$file.md"
        $null = mkdir "$file.mkdir"
    }
    if (!(Test-Path "$file.md") -or !(Test-Path "$file.mkdir")) { throw 'function alias' }
    if ((gci)[-1] -ne 'done') { throw 'command with a semicolon' }
    if (@(dir).Count -ne 1) { throw 'command with a pipe' }
    if ((.. ) -ne 'safe') { throw 'dot alias' }
    if ((ls -LiteralPath $file).Name -ne (Split-Path -Leaf $file)) { throw 'recursive alias' }
    if (@($env:PATH -split ';' -eq ($env:USERPROFILE + '\.tool\bin')).Count -ne 1) { throw 'PATH guard' }
}
[Console]::WriteLine('loaded')
`
		for _, host := range hosts {
			GinkgoWriter.Printf("loading temporary profiles in %s %s\n", host.Name, host.Version)
			timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
			cmd := powershell.Command(timeout, host, script)
			cmd.Env = append(cmd.Env, "PSExecutionPolicyPreference=RemoteSigned")
			output, err := cmd.CombinedOutput()
			cancel()
			Expect(err).NotTo(HaveOccurred(), "%s: %s", host.Name, output)
			Expect(strings.TrimSpace(string(output))).To(Equal("loaded"))
		}
	})
})
