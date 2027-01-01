//go:build windows

package main_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-scoop"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Windows PowerShell shim exit-code forwarding", func() {
	var (
		pwshPath       string
		powershellPath string
		shimDir        string
		plugin         *main.ScoopPlugin
	)

	BeforeEach(func() {
		var err error
		powershellPath, err = exec.LookPath("powershell")
		Expect(err).NotTo(HaveOccurred(), "Windows PowerShell must be on PATH")
		pwshPath, _ = exec.LookPath("pwsh")

		tmp := GinkgoT().TempDir()
		shimDir = filepath.Join(tmp, "shims")
		binDir := filepath.Join(tmp, "bin")
		Expect(os.MkdirAll(shimDir, 0o700)).To(Succeed())
		Expect(os.MkdirAll(binDir, 0o700)).To(Succeed())

		binRoot, err := os.OpenRoot(binDir)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = binRoot.Close() }()

		// Mirrors Scoop's bin/scoop.ps1 -> libexec subcommand dispatch without exit $LASTEXITCODE.
		Expect(binRoot.WriteFile("subcmd.ps1", []byte(`
switch ($args[0]) {
    'export' {
        Write-Output '{"buckets":[{"Name":"main","Source":"https://github.com/ScoopInstaller/Main"}],"apps":[]}'
        exit 0
    }
    'search' {
        Write-Host 'WARN  No matches found.'
        exit 1
    }
    'bucket' {
        Write-Host 'ERROR bucket add failed'
        exit 1
    }
    'list' {
        Write-Output 'Installed apps:'
        exit 0
    }
    'install' {
        Write-Host 'ERROR install failed'
        exit 7
    }
    default { exit 0 }
}
`), 0o600)).To(Succeed())

		Expect(binRoot.WriteFile("scoop.ps1", []byte(`
& (Join-Path $PSScriptRoot 'subcmd.ps1') @args
`), 0o600)).To(Succeed())

		binScoop := filepath.Join(binDir, "scoop.ps1")
		shimRoot, err := os.OpenRoot(shimDir)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = shimRoot.Close() }()

		// Written like Scoop's lib/core.ps1 function shim for .ps1 targets.
		Expect(shimRoot.WriteFile("scoop.ps1", []byte(
			"# "+binScoop+"\r\n"+
				"$path = Join-Path $PSScriptRoot \"..\\bin\\scoop.ps1\"\r\n"+
				"if ($MyInvocation.ExpectingInput) { $input | & $path @args } else { & $path @args }\r\n"+
				"exit $LASTEXITCODE\r\n",
		), 0o600)).To(Succeed())

		Expect(shimRoot.WriteFile("scoop.cmd", []byte(
			"@rem "+binScoop+"\r\n"+
				"@echo off\r\n"+
				"where /q pwsh.exe\r\n"+
				"if %errorlevel% equ 0 (\r\n"+
				"    pwsh -noprofile -ex unrestricted -file \""+binScoop+"\" %*\r\n"+
				") else (\r\n"+
				"    powershell -noprofile -ex unrestricted -file \""+binScoop+"\" %*\r\n"+
				")\r\n",
		), 0o600)).To(Succeed())

		origResolver := sdk.NewPrivilegeResolver
		origAdapter := sdk.DefaultPrivilegeAdapter
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver = origResolver
			sdk.DefaultPrivilegeAdapter = origAdapter
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    false,
				CurrentUser: user.Current,
				LookupUser:  user.Lookup,
				Getenv:      os.Getenv,
			}
		}
		sdk.DefaultPrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) {
			return false, nil
		})

		plugin = main.NewScoopPlugin()
	})

	assertExitPreserved := func(engineName, pathEnv string) {
		GinkgoHelper()
		GinkgoT().Setenv("PATH", pathEnv)

		// Search with no match -> exit 1
		_, err := plugin.ExecuteRequest(context.Background(), scoopReq("search", nil, scoopItems("missing")...), nil)
		var exitErr *exec.ExitError
		Expect(errors.As(err, &exitErr)).To(BeTrue(), "%s search: expected ExitError, got %v", engineName, err)
		Expect(exitErr.ExitCode()).To(Equal(1), engineName)
		Expect(err).To(MatchError(ContainSubstring(`no Scoop package matches "missing"`)))

		// Failed bucket add -> exit 1
		_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, main.ScoopSettings{
			Buckets: []main.ScoopBucket{{Name: "extras"}},
		}, scoopItems("jq")...), nil)
		exitErr = nil
		Expect(errors.As(err, &exitErr)).To(BeTrue(), "%s bucket add: expected ExitError, got %v", engineName, err)
		Expect(exitErr.ExitCode()).To(Equal(1), engineName)

		// Failed install -> exit 7
		_, err = plugin.ExecuteRequest(context.Background(), scoopReq(sdk.CommandInstall, nil, scoopItems("jq")...), nil)
		exitErr = nil
		Expect(errors.As(err, &exitErr)).To(BeTrue(), "%s install: expected ExitError, got %v", engineName, err)
		Expect(exitErr.ExitCode()).To(Equal(7), engineName)
	}

	It("does not wait for the plugin's own input when it stays open", func() {
		GinkgoT().Setenv("PATH", shimDir+string(os.PathListSeparator)+filepath.Dir(powershellPath))
		reader, writer, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		original := os.Stdin
		os.Stdin = reader
		DeferCleanup(func() {
			os.Stdin = original
			_ = writer.Close()
			_ = reader.Close()
		})

		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		_, err = plugin.ExecuteRequest(ctx, scoopReq(sdk.CommandList, nil), nil)
		Expect(err).NotTo(HaveOccurred())
	})

	It("preserves subcommand exit codes via sibling scoop.ps1 under Windows PowerShell 5.1", func() {
		// Sanity-check that Scoop's scoop.cmd itself swallows exit 7 (exits 0).
		cmdPath := filepath.Join(shimDir, "scoop.cmd")
		checkCmd := exec.Command("cmd.exe", "/c", cmdPath, "install", "main/jq")
		checkCmd.Env = append(os.Environ(), "PATH="+shimDir+string(os.PathListSeparator)+filepath.Dir(powershellPath))
		Expect(checkCmd.Run()).To(Succeed(), "scoop.cmd without exit forwarding exits 0")

		assertExitPreserved("powershell", shimDir+string(os.PathListSeparator)+filepath.Dir(powershellPath))
	})

	It("preserves subcommand exit codes via sibling scoop.ps1 under pwsh", func() {
		if pwshPath == "" {
			Skip("pwsh is not installed on this host")
		}
		assertExitPreserved("pwsh", shimDir+string(os.PathListSeparator)+filepath.Dir(pwshPath)+string(os.PathListSeparator)+filepath.Dir(powershellPath))
	})
})
