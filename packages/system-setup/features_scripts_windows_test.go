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
$script:features = [ordered]@{ Child = 'Disabled'; Parent = 'Disabled'; Sibling = 'Disabled'; Broken = 'Disabled'; Done = 'Enabled'; Part = 'Enabled'; Whole = 'Enabled'; Last = 'Enabled'; Later = 'Enabled' }
$script:capabilities = @{ 'OpenSSH.Server~~~~0.0.1.0' = 'NotPresent'; 'Speech' = 'NotPresent'; 'Basic' = 'NotPresent' }
$script:service = $null
$script:others = @()
$script:rule = $false
$script:unreadable = $false
function Get-WindowsOptionalFeature([switch]$Online, $FeatureName) {
	if ($script:unreadable) { throw 'The RPC server is unavailable.' }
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
	if ($FeatureName -eq 'Whole') { $script:features['Part'] = 'Disabled' }
	if ($FeatureName -eq 'Last') { $script:unreadable = $true }
	if ($FeatureName -eq 'Later') { $script:features['Later'] = 'Enabled'; return [pscustomobject]@{ RestartNeeded = $true } }
	[pscustomobject]@{ RestartNeeded = $false }
}
function Get-WindowsCapability([switch]$Online, $Name) {
	foreach ($key in @($script:capabilities.Keys)) { if (-not $Name -or $Name -eq $key) { [pscustomobject]@{ Name = $key; State = $script:capabilities[$key] } } }
}
function Add-WindowsCapability([switch]$Online, $Name) {
	$script:capabilities[$Name] = 'Installed'
	if ($Name -eq 'Speech') { $script:capabilities['Basic'] = 'Installed' }
	else { $script:service = [pscustomobject]@{ Name = 'sshd'; StartMode = 'Manual'; State = 'Stopped'; PathName = $env:SystemRoot + '\System32\OpenSSH\sshd.exe' }; $script:rule = $true }
	[pscustomobject]@{ RestartNeeded = $false }
}
function Remove-WindowsCapability([switch]$Online, $Name) { $script:capabilities[$Name] = 'NotPresent'; $script:service = $null; $script:others = @(); [pscustomobject]@{ RestartNeeded = $false } }
function Get-CimInstance($ClassName) {
	if ($ClassName -eq 'Win32_Service') { return @($script:service; $script:others) }
	[pscustomobject]@{ Name = 'Child'; InstallState = [uint32]2 }
	[pscustomobject]@{ Name = 'Done'; InstallState = [uint32]1 }
	[pscustomobject]@{ Name = 'Odd'; InstallState = [uint32]4 }
}
function Set-Service($Name, $StartupType) { $script:service.StartMode = @{ Automatic = 'Auto'; Manual = 'Manual'; Disabled = 'Disabled' }[$StartupType] }
function Start-Service($Name) {
	$script:service.State = 'Running'
	foreach ($other in $script:others) { if ($other.Name -eq 'Needed') { $other.State = 'Running' } }
}
function Get-Service($Name) { [pscustomobject]@{ Name = $Name; ServicesDependedOn = @(if ($Name -eq 'sshd') { [pscustomobject]@{ Name = 'Needed' } }) } }
function Stop-Service($Name) { $script:service.State = 'Stopped' }
function Test-Path($LiteralPath) { $true }
function Get-NetFirewallRule { param($Name, $ErrorAction) if ($script:rule) { return 'rule' }; Write-Error -Message 'none' -ErrorId 'CmdletizationQuery_NotFound_InstanceID' -ErrorAction Stop }
function Remove-NetFirewallRule { param($Name, $ErrorAction) $script:rule = $false }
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
		input := map[string]any{"items": items, "rules": []string{sshFirewallRule}}
		err := runWindowsScript(GinkgoT().Context(), sdk.ScopeSystem, featuresApplyScript, input, func(line []byte) error {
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
		Expect(reports).To(HaveLen(6), "four items, the sibling and the firewall rule")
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
		Expect(reports["sshd"].Before.Start).To(BeEmpty(), "the service was not there before")
		Expect(reports["sshd"].After.Start).To(Equal(serviceAuto))
		Expect(reports["sshd"].After.Running).To(BeTrue())
		Expect(reports[sshFirewallRule].Side).To(BeTrue())
		Expect(reports[sshFirewallRule].Before.State).To(Equal("Absent"))
		Expect(reports[sshFirewallRule].After.State).To(Equal("Present"))
	})

	It("removes the firewall rule and reports the service that goes with the capability", func() {
		sdk.DefaultPrivilegeAdapter = stubbedPowerShell{stubs: featureStubs + "$null = Add-WindowsCapability -Name '" + sshServer + "'; Set-Service sshd Automatic; Start-Service sshd"}
		reports := applyItems(
			featureItem{Kind: kindFirewall, Name: sshFirewallRule, State: stateOff},
			featureItem{Kind: kindCapability, Name: sshServer, State: stateOff},
		)
		Expect(reports[sshFirewallRule].After.State).To(Equal("Absent"))
		Expect(reports[sshServer].After.State).To(Equal("NotPresent"))
		Expect(reports["sshd"].Side).To(BeTrue())
		Expect(reports["sshd"].Missing).To(BeTrue())
		Expect(reports["sshd"].Before.Start).To(Equal(serviceAuto))
		Expect(reports["sshd"].Before.Running).To(BeTrue())
	})

	It("reports sshd when Windows removes OpenSSH Server at the next restart", func() {
		sdk.DefaultPrivilegeAdapter = stubbedPowerShell{stubs: featureStubs + "$null = Add-WindowsCapability -Name '" + sshServer + "'; Set-Service sshd Automatic; Start-Service sshd\n" +
			"function Remove-WindowsCapability([switch]$Online, $Name) { $script:capabilities[$Name] = 'UninstallPending'; [pscustomobject]@{ RestartNeeded = $true } }"}
		reports := applyItems(featureItem{Kind: kindCapability, Name: sshServer, State: stateOff})
		Expect(reports[sshServer].Restart).To(BeTrue())
		Expect(reports["sshd"].Side).To(BeTrue())
		Expect(reports["sshd"].Leaves).To(BeTrue())
		Expect(reports["sshd"].Before.Start).To(Equal(serviceAuto))
		Expect(reports["sshd"].Before.Running).To(BeTrue())
	})

	It("tells the services of an item from others that change at the same time", func() {
		others := "$script:others = @([pscustomobject]@{ Name = 'Needed'; StartMode = 'Manual'; State = 'Stopped' }; [pscustomobject]@{ Name = 'Updater'; StartMode = 'Auto'; State = 'Running'; PathName = 'C:\\Program Files\\Updater\\u.exe' })"
		sdk.DefaultPrivilegeAdapter = stubbedPowerShell{stubs: featureStubs + others}
		reports := applyItems(
			featureItem{Kind: kindCapability, Name: sshServer, State: stateOn},
			featureItem{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
		)
		Expect(reports["Needed"].Side).To(BeTrue())
		Expect(reports["Needed"].After.Running).To(BeTrue())

		reports = applyItems(featureItem{Kind: kindCapability, Name: sshServer, State: stateOff}, featureItem{Kind: kindFeature, Name: "Done", State: stateOff})
		Expect(reports).NotTo(HaveKey("Updater"))
	})

	It("still reports capabilities when the features can't be read", func() {
		reports := applyItems(
			featureItem{Kind: kindFeature, Name: "Last", State: stateOff},
			featureItem{Kind: kindCapability, Name: "Speech", State: stateOn},
		)
		Expect(reports["Last"].Unread).NotTo(BeEmpty())
		Expect(reports["Speech"].Unread).To(BeEmpty())
		Expect(reports["Basic"].Side).To(BeTrue())
	})

	It("sets a service that is listed before the capability it comes with", func() {
		reports := applyItems(
			featureItem{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
			featureItem{Kind: kindCapability, Name: sshServer, State: stateOn},
		)
		Expect(reports["sshd"].After.Start).To(Equal(serviceAuto))
		Expect(reports["sshd"].After.Running).To(BeTrue())
	})

	It("compares with the state at the start, also when one item switches another", func() {
		reports := applyItems(
			featureItem{Kind: kindFeature, Name: "Whole", State: stateOff},
			featureItem{Kind: kindFeature, Name: "Part", State: stateOff},
			featureItem{Kind: kindFeature, Name: "Later", State: stateOff},
			featureItem{Kind: kindCapability, Name: "Speech", State: stateOn},
		)
		Expect(reports["Part"].Before.State).To(Equal("Enabled"))
		Expect(reports["Part"].After.State).To(Equal("Disabled"))
		Expect(reports["Basic"].Side).To(BeTrue())
		Expect(reports["Basic"].Before.State).To(Equal("NotPresent"))
		Expect(reports["Later"].Restart).To(BeTrue(), "Windows asked for a restart while the state is the same")
		Expect(reports["Later"].After.State).To(Equal("Enabled"))
	})

	It("says that the state after a change can't be read", func() {
		reports := applyItems(featureItem{Kind: kindFeature, Name: "Last", State: stateOff})
		Expect(reports["Last"].Before.State).To(Equal("Enabled"))
		Expect(reports["Last"].After.State).To(BeEmpty())
		Expect(reports["Last"].Unread).To(Equal("The RPC server is unavailable."))
	})

	It("prints a command line that PowerShell reads as written", func() {
		path := "C:\\it's ‘a’ ‚b‛ $home\\`x.yaml"
		line := windowsCommand(featuresCommand, "--apply", SystemSettings{Config: path})
		script := "function devex { Send @{ args = $args } }\n" + line
		var got struct{ Args []string }
		sdk.DefaultPrivilegeAdapter = stubbedPowerShell{}
		err := runWindowsScript(GinkgoT().Context(), sdk.ScopeSystem, script, nil, func(data []byte) error { return json.Unmarshal(data, &got) })
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Args).To(Equal([]string{"plugin", "run", "system-setup", featuresCommand, "--apply", "--config=" + path}))
	})

	It("reports a service that isn't there, and an item that already matches", func() {
		reports := applyItems(
			featureItem{Kind: kindService, Name: "sshd", Start: serviceAuto, Running: true},
			featureItem{Kind: kindFeature, Name: "Done", State: stateOn},
		)
		Expect(reports["sshd"].Missing).To(BeTrue())
		Expect(reports["Done"].Before.State).To(Equal(reports["Done"].After.State))
	})

	DescribeTable("reads the state", func(elevated bool) {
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
		Entry("with administrator rights", true),
		Entry("without them", false),
	)

	It("returns the error that stopped a script", func() {
		err := runWindowsScript(GinkgoT().Context(), sdk.ScopeSystem, "throw 'The RPC server is unavailable.'", nil, func([]byte) error { return nil })
		Expect(err).To(MatchError(ContainSubstring("The RPC server is unavailable.")))
	})
})
