package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"golang.org/x/sys/windows/registry"
)

// These specs use the real Windows PowerShell and registry, and leave nothing changed.
var _ = Describe("Windows itself", func() {
	It("reads who signed a program, also from a PowerShell 7 terminal", func() {
		GinkgoT().Setenv("PSModulePath", `C:\Program Files\PowerShell\7\Modules`)
		program := filepath.Join(os.Getenv("SystemRoot"), "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		checksum, err := checksumOf(program, "")
		Expect(err).NotTo(HaveOccurred())
		opened, err := newWindows().open(context.Background(), VendorItem{Publisher: "Microsoft Corporation", URL: "https://vendor.test/x.exe"}, program, checksum)
		Expect(err).NotTo(HaveOccurred())
		defer opened.close()
		Expect(opened.version).To(HavePrefix("10."))
	})

	It("reports a file without a signature", func() {
		path := filepath.Join(GinkgoT().TempDir(), "O'Brien & co", "tool.exe")
		Expect(os.Mkdir(filepath.Dir(path), 0o700)).To(Succeed())
		program, err := os.ReadFile(os.Args[0])
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, program, 0o600)).To(Succeed())
		checksum, err := checksumOf(path, "")
		Expect(err).NotTo(HaveOccurred())
		_, err = newWindows().open(context.Background(), VendorItem{Publisher: "Tool Inc", URL: "https://vendor.test/x.exe"}, path, checksum)
		Expect(err).To(MatchError(ContainSubstring("Windows reports NotSigned")))
		Expect(os.Remove(path)).To(Succeed(), "the lock is released")
	})

	It("lets nobody change a file while it is open", func() {
		path := filepath.Join(GinkgoT().TempDir(), "tool.exe")
		Expect(os.WriteFile(path, []byte("tool"), 0o600)).To(Succeed())
		lock, err := lockFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(path, []byte("other"), 0o600)).NotTo(Succeed())
		Expect(os.Remove(path)).NotTo(Succeed())
		Expect(os.ReadFile(path)).To(Equal([]byte("tool")))
		Expect(lock.Close()).To(Succeed())
		Expect(os.Remove(path)).To(Succeed())
	})

	It("reads the Installed apps list", func() {
		products, err := installedProducts()
		Expect(err).NotTo(HaveOccurred())
		// Every Windows has programs for all users, each with its own key.
		Expect(products).To(ContainElement(Satisfy(func(item product) bool {
			return item.scope == sdk.ScopeSystem && item.key != "" && item.name != ""
		})))
	})

	It("asks Windows Installer who has a package", func() {
		copies, ok := packageCopies("{00000000-0000-0000-0000-000000000000}")
		Expect(ok).To(BeTrue())
		Expect(copies).To(BeEmpty())
	})

	It("takes a package's name from Windows Installer, not from a list that any program can write", func() {
		products, err := installedProducts()
		Expect(err).NotTo(HaveOccurred())
		genuine := slices.IndexFunc(products, func(item product) bool { return item.msi && item.scope == sdk.ScopeSystem })
		if genuine < 0 {
			Skip("this PC has no package for all users")
		}
		path := uninstallKey + `\` + products[genuine].key
		row, existed, err := registry.CreateKey(registry.CURRENT_USER, path, registry.SET_VALUE)
		Expect(err).NotTo(HaveOccurred())
		defer func() { _ = row.Close() }()
		if existed {
			Skip("this account already has a row for that package")
		}
		defer func() { Expect(registry.DeleteKey(registry.CURRENT_USER, path)).To(Succeed()) }()
		Expect(row.SetStringValue("DisplayName", "DevEx forged row")).To(Succeed())
		Expect(row.SetDWordValue("WindowsInstaller", 1)).To(Succeed())
		forged, err := installedProducts()
		Expect(err).NotTo(HaveOccurred())
		Expect(forged).NotTo(ContainElement(Satisfy(func(item product) bool { return item.name == "DevEx forged row" })))
		Expect(forged).To(ContainElement(Satisfy(func(item product) bool {
			return item.key == products[genuine].key && item.name == products[genuine].name && item.scope == sdk.ScopeSystem
		})))
	})

	It("returns the exit code of a program it starts", func() {
		var result struct{ Code int }
		// Without RunAs there is no prompt, which a spec can't answer.
		script := `$request | Add-Member arguments '/c exit 3010' -Force
$process = Start-Process -FilePath $request.name -ArgumentList $request.arguments -PassThru -WindowStyle Hidden
$null = $process.Handle
$process.WaitForExit()
Send @{ code = $process.ExitCode }`
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		Expect(runScript(ctx, script, map[string]string{"name": "cmd.exe"}, &result)).To(Succeed())
		Expect(result.Code).To(Equal(3010))
	})
})
