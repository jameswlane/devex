//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func installedWindowsPowerShellHosts() []powershell.Edition {
	var hosts []powershell.Edition
	if pwsh, err := exec.LookPath("pwsh.exe"); err == nil {
		hosts = append(hosts, powershell.Edition{Name: "PowerShell 7", Program: pwsh, Version: "7.7.1", Core: true, Policy: "RemoteSigned"})
	} else if pf := os.Getenv("ProgramFiles"); pf != "" {
		candidate := filepath.Join(pf, "PowerShell", "7", "pwsh.exe")
		if _, statErr := os.Stat(candidate); statErr == nil {
			hosts = append(hosts, powershell.Edition{Name: "PowerShell 7", Program: candidate, Version: "7.7.1", Core: true, Policy: "RemoteSigned"})
		}
	}
	if sr := os.Getenv("SystemRoot"); sr != "" {
		candidate := filepath.Join(sr, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		if _, statErr := os.Stat(candidate); statErr == nil {
			hosts = append(hosts, powershell.Edition{Name: "Windows PowerShell 5.1", Program: candidate, Version: "5.1.26100", Core: false, Policy: "RemoteSigned"})
		}
	}
	return hosts
}

var _ = Describe("Windows PowerShell script execution and syntax", func() {
	var hosts []powershell.Edition

	BeforeEach(func() {
		hosts = installedWindowsPowerShellHosts()
		Expect(hosts).NotTo(BeEmpty())
	})

	It("loads default PowerShell profile entries cleanly in both editions with zero output", func(ctx SpecContext) {
		profile := filepath.Join(GinkgoT().TempDir(), "profile.ps1")
		_, err := managed.Merge(profile, powerShellDefaultEntries())
		Expect(err).NotTo(HaveOccurred())

		script := "$ErrorActionPreference = 'Stop'\n. " + powershell.Quote(profile) + "\n" +
			"if (-not (Get-Command ll -CommandType Function -ErrorAction SilentlyContinue)) { throw 'missing ll' }\n" +
			"if (-not (Get-Command la -CommandType Function -ErrorAction SilentlyContinue)) { throw 'missing la' }\n" +
			"if (-not (Get-Command '..' -CommandType Function -ErrorAction SilentlyContinue)) { throw 'missing ..' }\n" +
			"if (-not (Get-Command '...' -CommandType Function -ErrorAction SilentlyContinue)) { throw 'missing ...' }\n"

		for _, host := range hosts {
			timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
			cmd := powershell.Command(timeout, host, script)
			cmd.Env = append(cmd.Env, "PSExecutionPolicyPreference=RemoteSigned")
			out, runErr := cmd.CombinedOutput()
			cancel()
			Expect(runErr).NotTo(HaveOccurred(), "%s: %s", host.Name, out)
			Expect(strings.TrimSpace(string(out))).To(BeEmpty(), "%s emitted unexpected output: %s", host.Name, out)
		}
	})

	It("parses all generated module scripts without syntax errors in both editions", func(ctx SpecContext) {
		quoted := make([]string, 0, 6)
		for _, build := range []func() (string, error){
			func() (string, error) { return buildListModulesScript([]string{"posh-git", "Terminal-Icons"}) },
			func() (string, error) { return buildCheckRepoScript("PSGallery") },
			func() (string, error) { return buildFindModuleScript("Terminal-Icons", "0.11.0", "PSGallery") },
			func() (string, error) { return buildInstallModuleScript("Terminal-Icons", "0.11.0", "PSGallery") },
			func() (string, error) { return buildVerifyModuleScript("Terminal-Icons", "0.11.0") },
			func() (string, error) { return buildUninstallModuleScript("Terminal-Icons", "0.11.0") },
		} {
			s, err := build()
			Expect(err).NotTo(HaveOccurred())
			quoted = append(quoted, powershell.Quote(s))
		}

		parseCheck := "$ErrorActionPreference = 'Stop'\nforeach ($s in @(" + strings.Join(quoted, ",") + ")) { $null = [scriptblock]::Create($s) }\n[Console]::WriteLine('ok')"
		for _, host := range hosts {
			timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
			out, err := psRunScript(timeout, host, parseCheck)
			cancel()
			Expect(err).NotTo(HaveOccurred(), host.Name)
			Expect(strings.TrimSpace(string(out))).To(Equal("ok"))
		}
	})

	It("runs module scripts against in-session stubs for repo check, find, install, trust flip, verify, and uninstall", func(ctx SpecContext) {
		checkScript, err := buildCheckRepoScript("PSGallery")
		Expect(err).NotTo(HaveOccurred())
		findScript, err := buildFindModuleScript("posh-git", "1.1.0", "PSGallery")
		Expect(err).NotTo(HaveOccurred())
		installScript, err := buildInstallModuleScript("posh-git", "1.1.0", "PSGallery")
		Expect(err).NotTo(HaveOccurred())
		verifyScript, err := buildVerifyModuleScript("posh-git", "1.1.0")
		Expect(err).NotTo(HaveOccurred())
		uninstallScript, err := buildUninstallModuleScript("posh-git", "1.1.0")
		Expect(err).NotTo(HaveOccurred())

		// Run all stub scenarios inside a single session per edition using isolated scriptblocks.
		combined := `
$ErrorActionPreference = 'Stop'
& {
  function Get-PackageProvider { param([switch]$ListAvailable, $Name, $ErrorAction) [PSCustomObject]@{ Name = 'NuGet'; Version = '2.8.5.201' } }
  function Get-PSRepository { param($Name, $ErrorAction) [PSCustomObject]@{ Name = $Name; InstallationPolicy = 'Trusted'; SourceLocation = 'https://www.powershellgallery.com/api/v2' } }
  ` + checkScript + `
}
& {
  function Find-Module {
    param($Name, $Repository, $RequiredVersion, [switch]$IncludeDependencies, $ErrorAction)
    @(
      [PSCustomObject]@{ Name = $Name; Version = '1.1.0'; Repository = $Repository; RepositorySourceLocation = 'https://www.powershellgallery.com/api/v2'; AdditionalMetadata = @{ PowerShellVersion = '5.0' }; Dependencies = @(@{ Name = 'DepA' }) },
      [PSCustomObject]@{ Name = 'DepA'; Version = '2.0.0'; Repository = $Repository; RepositorySourceLocation = 'https://www.powershellgallery.com/api/v2'; AdditionalMetadata = @{}; Dependencies = @() }
    )
  }
  ` + findScript + `
}
& {
  function Get-PSRepository { param($Name, $ErrorAction) [PSCustomObject]@{ Name = $Name; InstallationPolicy = 'Trusted' } }
  function Install-Module { param($Name, $RequiredVersion, $Repository, $Scope, $ErrorAction) [Console]::WriteLine("$Name|$RequiredVersion|$Repository|$Scope|$ErrorAction") }
  ` + installScript + `
}
& {
  function Get-PSRepository { param($Name, $ErrorAction) [PSCustomObject]@{ Name = $Name; InstallationPolicy = 'Untrusted' } }
  function Install-Module { throw 'Install-Module must not run when untrusted' }
  try {
    ` + installScript + `
    [Console]::WriteLine('UNEXPECTED_SUCCESS')
  } catch {
    [Console]::WriteLine(('CAUGHT:' + $_.Exception.Message))
  }
}
& {
  function Get-InstalledModule { param($Name, $RequiredVersion, $ErrorAction) [PSCustomObject]@{ Name = $Name; Version = $RequiredVersion; InstalledLocation = (Join-Path ([IO.Path]::GetDirectoryName($PROFILE.CurrentUserCurrentHost)) "Modules\$Name\$RequiredVersion") } }
  function Get-Module { param([switch]$ListAvailable, $Name, $ErrorAction) [PSCustomObject]@{ Name = $Name; Version = '1.1.0'; ModuleBase = (Join-Path ([IO.Path]::GetDirectoryName($PROFILE.CurrentUserCurrentHost)) "Modules\$Name\1.1.0") } }
  ` + verifyScript + `
}
& {
  function Uninstall-Module { param($Name, $RequiredVersion, $ErrorAction) [Console]::WriteLine("rm:$Name|$RequiredVersion|$ErrorAction") }
  ` + uninstallScript + `
}
`
		for _, host := range hosts {
			timeout, cancel := context.WithTimeout(ctx, 30*time.Second)
			out, runErr := psRunScript(timeout, host, combined)
			cancel()
			Expect(runErr).NotTo(HaveOccurred(), "%s: %s", host.Name, out)
			lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n")), "\n")
			Expect(lines).To(HaveLen(6), "%s output:\n%s", host.Name, out)

			repoResp, err := decodePSJSON[psRepoCheckResp]([]byte(lines[0]))
			Expect(err).NotTo(HaveOccurred(), lines[0])
			Expect(repoResp.NuGetOK).To(BeTrue())
			Expect(repoResp.RepoExists).To(BeTrue())
			Expect(repoResp.InstallationPolicy).To(Equal("Trusted"))

			findResp, err := decodePSJSON[psFindModuleResp]([]byte(lines[1]))
			Expect(err).NotTo(HaveOccurred(), lines[1])
			Expect(findResp.Modules).To(HaveLen(2))
			Expect(findResp.Modules[0].PowerShellVersion).To(Equal("5.0"))
			Expect(findResp.Modules[0].Dependencies).To(Equal(psJSONList[string]{"DepA"}))

			Expect(lines[2]).To(Equal("posh-git|1.1.0|PSGallery|CurrentUser|Stop"))
			Expect(lines[3]).To(And(ContainSubstring("CAUGHT:"), ContainSubstring("not trusted"), Not(ContainSubstring("must not run"))))

			verifyResp, err := decodePSJSON[psVerifyModuleResp]([]byte(lines[4]))
			Expect(err).NotTo(HaveOccurred(), lines[4])
			Expect(hasCurrentUserModule(verifyResp.Installed, verifyResp.UserRoot, "posh-git", "1.1.0")).To(BeTrue())
			Expect(hasCurrentUserModule(verifyResp.Available, verifyResp.UserRoot, "posh-git", "1.1.0")).To(BeTrue())

			Expect(lines[5]).To(Equal("rm:posh-git|1.1.0|Stop"))
		}
	})

	It("leaves zero files in redirected LOCALAPPDATA and state dir on dry run without PSRepositories.xml", func(ctx SpecContext) {
		tmpLocal := GinkgoT().TempDir()
		tmpState := GinkgoT().TempDir()
		GinkgoT().Setenv("LOCALAPPDATA", tmpLocal)
		GinkgoT().Setenv("DEVEX_STATE_DIR", tmpState)

		// Supply the real hosts with RemoteSigned policy so dry run exercises real Get-Module
		// and the PSRepositories.xml guard without touching any real user profile or trust.
		realHosts := make([]powershell.Edition, len(hosts))
		for i, h := range hosts {
			h.Policy = "RemoteSigned"
			h.Blocked = ""
			realHosts[i] = h
		}
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return realHosts, nil
		}))

		req := sdktest.NewRequest(psModulesCommand).
			Item(ShellItem{ID: "apply"}).
			Settings(map[string]any{"powershell_modules": []any{"DevEx-NonExistent-DryRun-Probe-Module"}}).
			DryRun(true).
			Build()
		_, err := sdktest.RunProvider(ctx, NewShellPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("not trusted")))

		localEntries, err := os.ReadDir(tmpLocal)
		Expect(err).NotTo(HaveOccurred())
		Expect(localEntries).To(BeEmpty(), "dry run must not create PSRepositories.xml or any other file in LOCALAPPDATA")

		stateEntries, err := os.ReadDir(tmpState)
		Expect(err).NotTo(HaveOccurred())
		Expect(stateEntries).To(BeEmpty(), "dry run must not create state files")
	})
})
