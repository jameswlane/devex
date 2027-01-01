package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const defenderStubs = `
$script:paths = @('C:\Mine\', 'D:\More')
$script:unreadable = $false
function Get-MpPreference { if ($script:unreadable) { throw 'The RPC server is unavailable.' }; [pscustomobject]@{ ExclusionPath = $script:paths } }
function Add-MpPreference($ExclusionPath) {
	if ($ExclusionPath -eq 'C:\Denied') { throw 'Access is denied.' }
	if ($ExclusionPath -eq 'C:\Last') { $script:unreadable = $true }
	$script:paths = @($script:paths) + $ExclusionPath
}
function Remove-MpPreference($ExclusionPath) { $script:paths = @($script:paths | Where-Object { $_ -cne $ExclusionPath }) }
function Get-ItemProperty($LiteralPath, $ErrorAction) { [pscustomobject]@{ DisableLocalAdminMerge = 1 } }
`

var _ = Describe("Defender scripts in PowerShell", func() {
	BeforeEach(func() {
		newWindowsHost().elevated = true
		sdk.DefaultPrivilegeAdapter = stubbedPowerShell{stubs: defenderStubs}
	})

	change := func(remove bool, paths ...string) map[string]defenderReport {
		reports := map[string]defenderReport{}
		input := map[string]any{"paths": paths, "remove": remove}
		Expect(runWindowsScript(GinkgoT().Context(), sdk.ScopeSystem, defenderApplyScript, input, func(line []byte) error {
			var report defenderReport
			err := json.Unmarshal(line, &report)
			reports[report.Path] = report
			return err
		})).To(Succeed())
		Expect(reports).To(HaveLen(len(paths)))
		return reports
	}

	It("adds exclusions and reads them back", func() {
		reports := change(false, `C:\it's`, `C:\mine`, `C:\Denied`)
		Expect(reports[`C:\it's`]).To(Equal(defenderReport{Path: `C:\it's`, After: true}))
		Expect(reports[`C:\mine`]).To(Equal(defenderReport{Path: `C:\mine`, Before: true, After: true}))
		Expect(reports[`C:\Denied`]).To(Equal(defenderReport{Path: `C:\Denied`, Error: "Access is denied."}))
	})

	It("removes one in the spelling that Defender has", func() {
		reports := change(true, `C:\mine`, `C:\Gone`)
		Expect(reports[`C:\mine`]).To(Equal(defenderReport{Path: `C:\mine`, Before: true}))
		Expect(reports[`C:\Gone`]).To(Equal(defenderReport{Path: `C:\Gone`}))
	})

	It("says that the exclusions can't be read after a change", func() {
		Expect(change(false, `C:\Last`)[`C:\Last`].Unread).To(Equal("The RPC server is unavailable."))
	})

	It("reads the exclusions and the policy", func() {
		plan := defenderPlan{exact: true, steps: []defenderStep{{path: `C:\mine`}, {path: `C:\Code`}}, left: []string{`D:\more`, `D:\gone`}}
		Expect(plan.inspect(GinkgoT().Context())).To(Succeed())
		Expect(plan.managed).To(BeTrue())
		Expect(plan.steps).To(Equal([]defenderStep{{path: `C:\mine`, done: true}, {path: `C:\Code`}}))
		Expect(plan.left).To(Equal([]string{`D:\more`}))
	})
})

var _ = Describe("The real place of a folder", func() {
	It("follows a junction and reports what isn't a folder", func() {
		root, err := filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		folder := filepath.Join(root, "Real Folder")
		Expect(os.Mkdir(folder, 0o750)).To(Succeed())
		Expect(finalFolder(folder)).To(Equal(folder))
		Expect(checkRealFolder(strings.ToUpper(folder))).To(Succeed())

		junction := filepath.Join(root, "junction")
		Expect(exec.CommandContext(GinkgoT().Context(), "cmd", "/c", "mklink", "/J", junction, folder).Run()).To(Succeed())
		Expect(checkRealFolder(junction)).To(MatchError(ContainSubstring("leads to " + folder)))

		_, err = finalFolder(filepath.Join(root, "missing"))
		Expect(err).To(MatchError(errNoFolder))
		file := filepath.Join(root, "file.txt")
		Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
		_, err = finalFolder(file)
		Expect(err).To(MatchError(ContainSubstring("is not a folder")))
		Expect(downloadsFolder()).NotTo(BeEmpty())
	})
})
