//go:build e2e

package e2enative_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Windows PowerShell modules", func() {
	It("installs, replaces and removes only its own modules, from a trusted gallery", func(ctx SpecContext) {
		if runtime.GOOS != "windows" {
			Skip("only for Windows")
		}
		const module, old, current = "Terminal-Icons", "0.10.0", "0.11.0"
		account := host
		account.powerShell = true
		editions, err := powershell.Editions(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(editions).To(HaveLen(2))
		Expect(editions[0].Core).NotTo(Equal(editions[1].Core))
		core, desktop := editions[0], editions[1]
		if desktop.Core {
			core, desktop = desktop, core
		}

		ask := func(e powershell.Edition, script string) string {
			GinkgoHelper()
			output, err := account.run(e.Program, "-NoProfile", "-NonInteractive", "-Command", "$ErrorActionPreference = 'Stop'; $ProgressPreference = 'SilentlyContinue'; "+script)
			Expect(err).NotTo(HaveOccurred())
			return strings.TrimSpace(output)
		}
		versions := func(e powershell.Edition, name string) string {
			GinkgoHelper()
			return ask(e, "(Get-Module -ListAvailable -Name "+name+" | ForEach-Object { [string]$_.Version }) -join ','")
		}
		trust := func(policy string) {
			GinkgoHelper()
			for _, e := range editions {
				ask(e, "Set-PSRepository -Name PSGallery -InstallationPolicy "+policy)
			}
		}
		config := filepath.Join(host.work, "native", "modules.yaml")
		Expect(os.WriteFile(config, []byte(`applications:
  - name: native-modules
    description: PowerShell modules from the configured list
    category: Utilities
    install:
      - provider: plugin
        platforms: [windows]
        scope: user
        plugin:
          packages: [tool-shell, powershell-modules, apply]
          options:
            uninstall_command: tool-shell powershell-modules remove
`), 0o600)).To(Succeed())
		settings := filepath.Join(host.dirs.Config, "config", "plugins.yaml")
		Expect(settings).NotTo(BeAnExistingFile())
		DeferCleanup(os.RemoveAll, settings)
		Expect(os.MkdirAll(filepath.Dir(settings), 0o750)).To(Succeed())
		list := func(modules string) {
			GinkgoHelper()
			Expect(os.WriteFile(settings, []byte("plugins:\n  tool-shell:\n    powershell_modules: "+modules+"\n"), 0o600)).To(Succeed())
		}
		apply := []string{"--config", config, "plugin", "run", "tool-shell", "powershell-modules", "apply"}
		install := func(extra ...string) string {
			GinkgoHelper()
			return account.devex(append([]string{"install", "native-modules", "--non-interactive", "--config", config}, extra...)...)
		}

		By("leaving the gallery's trust alone and installing nothing from an untrusted one")
		trust("Trusted")
		ask(desktop, "Install-Module -Name "+module+" -RequiredVersion "+old+" -Repository PSGallery -Scope CurrentUser")
		trust("Untrusted")
		account.devex("plugin", "install", "tool-shell")
		list("[" + module + "]")
		output, err := account.run(account.binary, apply...)
		Expect(err).To(MatchError(ContainSubstring("PSGallery is not trusted")), output)
		Expect(ask(core, "[string](Get-PSRepository -Name PSGallery).InstallationPolicy")).To(Equal("Untrusted"))
		Expect(versions(core, module)).To(BeEmpty())

		By("previewing and installing in the edition that lacks the module")
		trust("Trusted")
		Expect(install("--dry-run")).To(Or(
			ContainSubstring("Would install PowerShell module "+module),
			And(ContainSubstring("Would check PowerShell module "+module), ContainSubstring("PSGallery lookup did not finish in time")),
		))
		Expect(versions(core, module)).To(BeEmpty())
		install()
		Expect(versions(core, module)).To(Equal(current))
		Expect(versions(desktop, module)).To(Equal(old))

		By("replacing its own version when the pin changes")
		list("[{name: " + module + ", version: " + old + "}]")
		account.devex(apply...)
		Expect(versions(core, module)).To(Equal(old))

		By("refusing a dependency that isn't listed")
		list("[{name: " + module + ", version: " + old + "}, PSModuleDevelopment]")
		_, err = account.run(account.binary, apply...)
		Expect(err).To(MatchError(ContainSubstring("dependency PSFramework is neither installed nor listed")))
		for _, e := range editions {
			Expect(versions(e, "PSModuleDevelopment") + versions(e, "PSFramework")).To(BeEmpty())
			Expect(versions(e, module)).To(Equal(old))
		}

		By("keeping the user's module on uninstall")
		account.devex("uninstall", "--app", "native-modules", "--force", "--config", config)
		Expect(versions(core, module)).To(BeEmpty())
		Expect(versions(desktop, module)).To(Equal(old))
	})
})
