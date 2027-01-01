//go:build windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/windows"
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
		GinkgoT().Setenv("LOCALAPPDATA", GinkgoT().TempDir())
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
		// Windows PowerShell has no profile path when the temporary home lacks a Documents folder.
		combined := `
$ErrorActionPreference = 'Stop'
$PROFILE = [PSCustomObject]@{ CurrentUserCurrentHost = 'C:\Users\tester\Documents\PowerShell\Microsoft.PowerShell_profile.ps1' }
& {
  function Get-PackageProvider { param([switch]$ListAvailable, $Name, $ErrorAction) [PSCustomObject]@{ Name = 'NuGet'; Version = '2.8.5.201' } }
  $saved = Join-Path $env:LOCALAPPDATA 'Microsoft\Windows\PowerShell\PowerShellGet'
  $null = New-Item -ItemType Directory -Force -Path $saved
  @{ PSGallery = [PSCustomObject]@{ Name = 'PSGallery'; InstallationPolicy = 'Trusted'; SourceLocation = 'https://www.powershellgallery.com/api/v2' } } | Export-Clixml -LiteralPath "$saved\PSRepositories.xml"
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

	It("reads the trust that PowerShellGet saved and leaves no folders behind", func(ctx SpecContext) {
		for _, host := range hosts {
			root := GinkgoT().TempDir()
			GinkgoT().Setenv("LOCALAPPDATA", root)
			GinkgoT().Setenv("ProgramFiles", root)
			saved := filepath.Join(root, "Microsoft", "Windows", "PowerShell", "PowerShellGet")
			Expect(os.MkdirAll(saved, 0o700)).To(Succeed())
			_, err := psRunScript(ctx, host, "[ordered]@{ PSGallery = [pscustomobject]@{ Name = 'PSGallery'; InstallationPolicy = 'Untrusted'; SourceLocation = 'https://example.test' }; Mine = [pscustomobject]@{ Name = 'Mine'; InstallationPolicy = 'Trusted'; SourceLocation = 'https://mine.test' } } | Export-Clixml -LiteralPath "+powershell.Quote(filepath.Join(saved, "PSRepositories.xml")))
			Expect(err).NotTo(HaveOccurred())
			for repo, want := range map[string]psRepoCheckResp{
				"psgallery": {RepoExists: true, InstallationPolicy: "Untrusted", SourceLocation: "https://example.test"},
				"Mine":      {RepoExists: true, InstallationPolicy: "Trusted", SourceLocation: "https://mine.test", NuGetOK: true},
				"Other":     {},
			} {
				script, err := buildCheckRepoScript(repo)
				Expect(err).NotTo(HaveOccurred())
				out, err := psRunScript(ctx, host, "function Get-PackageProvider { [pscustomobject]@{ Version = '3.0.0.1' } }\n"+script)
				Expect(err).NotTo(HaveOccurred())
				Expect(decodePSJSON[psRepoCheckResp](out)).To(Equal(want))
			}

			docs := filepath.Join(root, "Docs", "PowerShell")
			infos := powershell.Quote(filepath.Join(docs, "Scripts", "InstalledScriptInfos"))
			pretend := "$PROFILE = [pscustomobject]@{ CurrentUserCurrentHost = " + powershell.Quote(filepath.Join(docs, "profile.ps1")) + " }\n"
			create := withoutNewFolders("$null = New-Item -ItemType Directory -Force -Path " + infos + "\n")
			_, err = psRunScript(ctx, host, pretend+create)
			Expect(err).NotTo(HaveOccurred())
			Expect(filepath.Dir(docs)).NotTo(BeADirectory())
			Expect(os.MkdirAll(docs, 0o700)).To(Succeed())
			_, err = psRunScript(ctx, host, pretend+create)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.ReadDir(docs)).To(BeEmpty())
		}
	})

	It("tells a prerelease from its release", func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		GinkgoT().Setenv("PSModulePath", root)
		dir := filepath.Join(root, "Probe", "2.0.0")
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "Probe.psd1"), []byte("@{ ModuleVersion = '2.0.0'; PrivateData = @{ PSData = @{ Prerelease = 'preview1' } } }"), 0o600)).To(Succeed())
		script, err := buildListModulesScript([]string{"Probe"})
		Expect(err).NotTo(HaveOccurred())
		for _, host := range hosts {
			out, err := psRunScript(ctx, host, "$env:PSModulePath = "+powershell.Quote(root)+" + ';' + $env:PSModulePath\n"+script)
			Expect(err).NotTo(HaveOccurred())
			resp, err := decodePSJSON[psListModulesResp](out)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Modules).To(HaveExactElements(HaveField("Version", "2.0.0-preview1")))
		}
	})

	It("lets only one run manage modules at a time", func() {
		GinkgoT().Setenv("DEVEX_STATE_DIR", GinkgoT().TempDir())
		unlock, err := lockPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		_, err = lockPSModuleState()
		Expect(err).To(MatchError(ContainSubstring("another DevEx run")))
		unlock()
		unlock, err = lockPSModuleState()
		Expect(err).NotTo(HaveOccurred())
		unlock()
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

var _ = Describe("PowerShell profile backup", func() {
	It("fails and names a profile that another program keeps locked", func(ctx SpecContext) {
		root := GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), root)
		GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(root, "data"))
		core, desktop := filepath.Join(root, "core.ps1"), filepath.Join(root, "desktop.ps1")
		DeferCleanup(powershell.UseForTest(func(context.Context) ([]powershell.Edition, error) {
			return []powershell.Edition{{Name: "PowerShell 7", Core: true, Profile: core}, {Name: "Windows PowerShell 5.1", Profile: desktop}}, nil
		}))
		backup := func() (sdk.Response, error) {
			return sdktest.RunProvider(ctx, NewShellPlugin(), sdktest.NewRequest("backup").Settings(map[string]any{"shell": psShellName}).Build())
		}
		Expect(os.WriteFile(core, []byte("# core"), 0o600)).To(Succeed())
		Expect(os.WriteFile(desktop, []byte("# desktop"), 0o600)).To(Succeed())
		lock, err := os.Open(desktop)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { _ = lock.Close() })
		// An elevated Git Bash, as in CI, can read a file that is opened without sharing, but not locked bytes.
		Expect(windows.LockFileEx(windows.Handle(lock.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, new(windows.Overlapped))).To(Succeed())

		resp, err := backup()
		Expect(lock.Close()).To(Succeed())
		Expect(err).To(MatchError(And(ContainSubstring("is incomplete"), ContainSubstring(desktop))))
		Expect(resp.Results).NotTo(BeEmpty())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Changes).To(HaveLen(1), "the other profile is still copied")

		Expect(os.Remove(desktop)).To(Succeed())
		resp, err = backup()
		Expect(err).NotTo(HaveOccurred(), "a profile that doesn't exist needs no copy")
		Expect(resp.Results[0].Changes).To(HaveLen(1))
	})
})
