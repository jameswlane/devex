package main

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// stubbedPowerShell runs the real script in the real Windows PowerShell after
// defining stand-ins for the commands that read or change Windows. Functions
// win over cmdlets, so nothing on the computer changes.
type stubbedPowerShell struct{ stubs string }

func (a stubbedPowerShell) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	script := strings.Replace(plan.Args[3], "\ntry {\n", "\n"+a.stubs+"\ntry {\n", 1)
	if script == plan.Args[3] {
		return errors.New("the stand-ins were not added")
	}
	cmd := exec.CommandContext(ctx, `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`, "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(cmd.Environ(), plan.Env...)
	cmd.Stdout, cmd.Stderr = streams.Stdout, streams.Stderr
	return cmd.Run()
}

const featureStubs = `
$script:features = [ordered]@{ Child = 'Disabled'; Parent = 'Disabled'; Sibling = 'Disabled'; Broken = 'Disabled'; Done = 'Enabled' }
$script:capabilities = @{ 'OpenSSH.Server~~~~0.0.1.0' = 'NotPresent' }
$script:service = $null
function Get-WindowsOptionalFeature([switch]$Online, $FeatureName) {
	foreach ($name in @($script:features.Keys)) {
		if (-not $FeatureName -or $FeatureName -eq $name) { [pscustomobject]@{ FeatureName = $name; State = $script:features[$name] } }
	}
}
function Enable-WindowsOptionalFeature([switch]$Online, $FeatureName, [switch]$NoRestart) {
	if (-not $NoRestart) { throw 'this would ask for a restart' }
	if ($FeatureName -eq 'Broken') { throw 'Zugriff verweigert: caf' + [char]0xE9 }
	if ($FeatureName -eq 'Child' -and $script:features['Parent'] -eq 'Disabled') { throw 'One or several parent features are disabled.' }
	$script:features[$FeatureName] = 'Enabled'
	if ($FeatureName -eq 'Parent') { $script:features['Parent'] = 'EnablePending'; $script:features['Sibling'] = 'Enabled' }
	[pscustomobject]@{ RestartNeeded = ($FeatureName -eq 'Parent') }
}
function Disable-WindowsOptionalFeature([switch]$Online, $FeatureName, [switch]$NoRestart) {
	if (-not $NoRestart) { throw 'this would ask for a restart' }
	$script:features[$FeatureName] = 'Disabled'
	[pscustomobject]@{ RestartNeeded = $false }
}
function Get-WindowsCapability([switch]$Online, $Name) {
	foreach ($key in @($script:capabilities.Keys)) { [pscustomobject]@{ Name = $key; State = $script:capabilities[$key] } }
}
function Add-WindowsCapability([switch]$Online, $Name) {
	$script:capabilities[$Name] = 'Installed'
	$script:service = [pscustomobject]@{ Name = 'sshd'; StartMode = 'Manual'; State = 'Stopped' }
	[pscustomobject]@{ RestartNeeded = $false }
}
function Remove-WindowsCapability([switch]$Online, $Name) { $script:capabilities[$Name] = 'NotPresent'; $script:service = $null; [pscustomobject]@{ RestartNeeded = $false } }
function Get-CimInstance($ClassName) {
	if ($ClassName -eq 'Win32_Service') { return $script:service }
	[pscustomobject]@{ Name = 'Child'; InstallState = [uint32]2 }
	[pscustomobject]@{ Name = 'Done'; InstallState = [uint32]1 }
	[pscustomobject]@{ Name = 'Odd'; InstallState = [uint32]4 }
}
function Set-Service($Name, $StartupType) { $script:service.StartMode = @{ Automatic = 'Auto'; Manual = 'Manual'; Disabled = 'Disabled' }[$StartupType] }
function Start-Service($Name) { $script:service.State = 'Running' }
function Stop-Service($Name) { $script:service.State = 'Stopped' }
function Test-Path($LiteralPath) { $true }
`

var _ = Describe("Windows features scripts in PowerShell", func() {
	var host *windowsHost

	BeforeEach(func() {
		host = newWindowsHost()
		host.elevated = true
		sdk.DefaultPrivilegeAdapter = stubbedPowerShell{stubs: featureStubs}
	})

	applyItems := func(items ...featureItem) map[string]featureReport {
		reports := map[string]featureReport{}
		err := runWindowsScript(GinkgoT().Context(), sdk.ScopeSystem, featuresApplyScript, map[string]any{"items": items}, func(line []byte) error {
			var report featureReport
			err := json.Unmarshal(line, &report)
			Expect(reports).NotTo(HaveKey(report.Name), "one report per item")
			reports[report.Name] = report
			return err
		})
		Expect(err).NotTo(HaveOccurred())
		return reports
	}

	It("turns on a feature after the one it belongs to, and reports the rest", func() {
		reports := applyItems(
			featureItem{Kind: kindFeature, Name: "Broken", State: stateOn},
			featureItem{Kind: kindFeature, Name: "Child", State: stateOn},
			featureItem{Kind: kindFeature, Name: "Done", State: stateOff},
			featureItem{Kind: kindFeature, Name: "Parent", State: stateOn},
		)
		Expect(reports).To(HaveLen(5))
		Expect(reports["Child"].Error).To(BeEmpty())
		Expect(reports["Child"].After.State).To(Equal("Enabled"))
		Expect(reports["Parent"].Restart).To(BeTrue())
		Expect(reports["Parent"].After.State).To(Equal("EnablePending"))
		Expect(reports["Done"].After.State).To(Equal("Disabled"))
		Expect(reports["Broken"].Error).To(Equal("Zugriff verweigert: café"))
		Expect(reports["Broken"].After.State).To(Equal("Disabled"))
		Expect(reports["Sibling"].Side).To(BeTrue())
		Expect(reports["Sibling"].Before.State).To(Equal("Disabled"))
	})

	It("installs the capability before it starts the service", func() {
		reports := applyItems(
			featureItem{Kind: kindCapability, Name: sshServer, State: stateOn},
			featureItem{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
		)
		Expect(reports[sshServer].After.State).To(Equal("Installed"))
		Expect(reports["sshd"].Before.Start).To(Equal("Manual"))
		Expect(reports["sshd"].After.Start).To(Equal(serviceAuto))
		Expect(reports["sshd"].After.Running).To(BeTrue())
	})

	It("reports a service that isn't there, and an item that already matches", func() {
		reports := applyItems(
			featureItem{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
			featureItem{Kind: kindFeature, Name: "Done", State: stateOn},
		)
		Expect(reports["sshd"].Missing).To(BeTrue())
		Expect(reports["Done"].Before.State).To(Equal(reports["Done"].After.State))
	})

	DescribeTable("reads the state", func(elevated bool, want string) {
		host.elevated = elevated
		now, err := inspectFeatures(GinkgoT().Context(), []featureItem{{Kind: kindFeature, Name: "Done", State: stateOn}, {Kind: kindService, Name: "sshd"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(now.restart).To(BeTrue())
		states := map[string]string{}
		for _, item := range now.items {
			states[item.Name] = item.State
		}
		Expect(states).To(HaveKeyWithValue("Done", "Enabled"))
		Expect(states).To(HaveKeyWithValue("Child", "Disabled"))
		if !elevated {
			Expect(states).To(HaveKeyWithValue("Odd", "Unknown"))
		}
	},
		Entry("with administrator rights", true, ""),
		Entry("without them", false, ""),
	)

	It("returns the error that stopped a script", func() {
		err := runWindowsScript(GinkgoT().Context(), sdk.ScopeSystem, "throw 'The RPC server is unavailable.'", nil, func([]byte) error { return nil })
		Expect(err).To(MatchError(ContainSubstring("The RPC server is unavailable.")))
	})
})
