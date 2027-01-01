package main

import (
	"context"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// These specs use the real Windows PowerShell, and change nothing.
var _ = Describe("Windows itself", func() {
	It("reads the state of features, also from a PowerShell 7 terminal", func() {
		GinkgoT().Setenv("PSModulePath", `C:\Program Files\PowerShell\7\Modules`)
		state, err := newWindows().read(context.Background(), []string{strings.ToLower(platform), "No-Such.Feature"})
		Expect(err).NotTo(HaveOccurred())
		Expect(state.Features).To(HaveLen(2))
		Expect(state.Features[0]).To(Satisfy(func(f feature) bool { return f.on() || f.off() }))
		Expect(state.Features[1]).To(Equal(feature{Name: "No-Such.Feature"}))
		Expect(state.Build).To(BeNumerically(">=", 17763))
		Expect(state.Forbidden).To(BeFalse())
	})

	It("reads one feature as a list", func() {
		state, err := newWindows().read(context.Background(), []string{platform})
		Expect(err).NotTo(HaveOccurred())
		Expect(state.Features).To(HaveLen(1))
	})

	It("looks for WSL without installing it", func() {
		_, _, _, err := newWindows().wsl(context.Background())
		Expect(err).NotTo(HaveOccurred())
	})

	// A function wins over the command that has the same name.
	const stub = `function Get-WindowsOptionalFeature { [CmdletBinding()] param([switch]$Online, $FeatureName)
	$state = @{ Ready = 'Enabled'; Waits = 'EnablePending' }[$FeatureName];
	if (-not $state) { $state = 'Disabled' };
	[pscustomobject]@{ State = $state }
}
function Enable-WindowsOptionalFeature { [CmdletBinding()] param([switch]$Online, [switch]$NoRestart, $FeatureName)
	if (-not $Online -or -not $NoRestart) { throw 'this would ask for a restart' };
	if ($FeatureName -eq 'Broken') { throw (New-Object Runtime.InteropServices.COMException 'The source files could not be found.', 0x800F081F) };
	[Console]::Out.WriteLine($FeatureName);
	[pscustomobject]@{ RestartNeeded = ($FeatureName -eq 'Restart') }
}
`
	DescribeTable("reports how switching features went in the exit code", func(code uint32, output string, names ...string) {
		args := switchArguments(true, false, names)
		args[len(args)-1] = stub + args[len(args)-1]
		got, exit, err := newWindows().run(context.Background(), powershell(), args...)
		Expect(err).NotTo(HaveOccurred())
		Expect(uint32(exit)).To(Equal(code))
		Expect(strings.Fields(got)).To(Equal(strings.Fields(output)))
	},
		Entry("done", uint32(switchDone|2|4), "One Two", "One", "Two"),
		Entry("done after a restart", uint32(switchDone|1|2|4), "Restart Two", "Restart", "Two"),
		Entry("only what was off", uint32(switchDone|4), "Two", "Ready", "Two"),
		Entry("waiting for a restart already", uint32(switchDone|1|4), "Two", "Waits", "Two"),
		Entry("failed", uint32(0x800F081F), "One", "One", "Broken", "Two"),
	)

	It("passes the command on whole when it starts a program", func() {
		// Without RunAs there is no prompt, which a spec can't answer.
		script := strings.Replace(elevatedScript, "$start.Verb = 'runas'", "$start.WindowStyle = 'Hidden'", 1)
		Expect(script).NotTo(Equal(elevatedScript))
		args := switchArguments(true, false, []string{"Restart", "Two"})
		args[len(args)-1] = strings.Join(strings.Fields(stub), " ") + "; " + args[len(args)-1]
		var result struct{ Code int }
		Expect(runScript(context.Background(), script, map[string]string{"name": powershell(), "arguments": commandLine(args)}, &result)).To(Succeed())
		Expect(result.Code).To(Equal(switchDone | 1 | 2 | 4))
	})
})
