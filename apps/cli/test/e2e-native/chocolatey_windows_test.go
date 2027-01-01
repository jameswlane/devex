//go:build e2e

package e2enative_test

import (
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Chocolatey on an elevated Windows runner", func() {
	It("previews, installs, upgrades and removes only the selected package", func() {
		root := os.Getenv("ChocolateyInstall")
		Expect(root).NotTo(BeEmpty())
		binary := filepath.Join(root, "lib", "which", "tools", "which.exe")
		config := filepath.Join(host.work, "native", "chocolatey.yaml")
		inventory := func() string {
			GinkgoHelper()
			// An unfiltered local list also succeeds when enhanced exit codes are on.
			list, err := host.run("choco", "list", "--limit-output", "--yes", "--no-progress")
			Expect(err).NotTo(HaveOccurred())
			for line := range strings.SplitSeq(list, "\n") {
				id, v, _ := strings.Cut(line, "|")
				if strings.EqualFold(id, "which") {
					return v
				}
			}
			return ""
		}
		absent := func() {
			GinkgoHelper()
			Expect(inventory()).To(BeEmpty())
			Expect(binary).NotTo(BeAnExistingFile())
		}
		absent()
		plan := host.devex("install", "native-which", "--config", config, "--dry-run", "--non-interactive")
		Expect(plan).To(ContainSubstring("Would install native-which via channel chocolatey"))
		absent()
		host.devex("install", "native-which", "--non-interactive", "--config", config)
		installed := inventory()
		Expect(installed).NotTo(BeEmpty())
		Expect(binary).To(BeARegularFile())
		host.devex("upgrade", "native-which", "--non-interactive", "--config", config)
		Expect(inventory()).To(Equal(installed))
		host.devex("uninstall", "--app", "native-which", "--force", "--config", config)
		absent()
	})
})
