//go:build e2e

package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Uninstall round trip", Label("destructive", "roundtrip"), func() {
	var home, config string
	BeforeEach(func() {
		if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
			Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
		}
		home = sandbox.isolatedHome()
		config = filepath.Join(home, "uninstall.yaml")
	})

	run := func(binary string, args ...string) string {
		GinkgoHelper()
		output, err := sandbox.run(home, binary, packageInstallTimeout, nil, args...)
		Expect(err).NotTo(HaveOccurred(), "%s %v failed:\n%s", binary, args, output)
		return output
	}
	cli := func(args ...string) string {
		GinkgoHelper()
		return run(sandbox.binary, append(args, "--config", config)...)
	}

	install := func(name, provider, sources string) {
		GinkgoHelper()
		Expect(packageNameSet(installedPackages(home))).NotTo(HaveKey("dos2unix"))
		DeferCleanup(func() { cleanupRoundtripPackages(home, "dos2unix") })
		data := fmt.Sprintf(`applications:
  - name: %s
    description: Uninstall fixture
    category: Utilities
    install:
      - provider: %s
        %s:
          packages: [dos2unix]
%s`, name, provider, provider, sources)
		Expect(os.WriteFile(config, []byte(data), 0600)).To(Succeed())
		cli("install", "--non-interactive")
		Expect(packageNameSet(installedPackages(home))).To(HaveKey("dos2unix"))
		Expect(installedApps(home, config)).To(ContainElement(name))
	}

	Describe("Docker data", func() {
		const dir = "/var/lib/docker"
		const marker = dir + "/devex-uninstall-marker"

		BeforeEach(func() {
			_, err := os.Lstat(dir)
			if err == nil {
				Skip("Docker data directory already exists")
			}
			Expect(os.IsNotExist(err)).To(BeTrue(), "checking Docker data directory: %v", err)
			for pkg := range packageNameSet(installedPackages(home)) {
				if strings.HasPrefix(pkg, "docker") || pkg == "containerd.io" {
					Skip("Docker package already installed: " + pkg)
				}
			}
			run("sudo", "-n", "mkdir", dir)
			DeferCleanup(func() {
				run("sudo", "-n", "rm", "-f", "--", marker)
				run("sudo", "-n", "rmdir", dir)
			})
			run("sudo", "-n", "touch", marker)
		})

		It("preserves data when remove-engine finds no Docker package", func() {
			// Exercise the plugin route on every distro, including apt hosts.
			Expect(os.WriteFile(config, []byte(`applications:
  - name: Docker
    description: Docker Engine
    category: Development Tools
    install:
      - provider: plugin
        plugin:
          packages: [package-manager-docker, ensure-installed]
          options:
            uninstall_command: package-manager-docker remove-engine
`), 0600)).To(Succeed())
			output := cli("uninstall", "--app", "Docker", "--remove-docker-data", "--force")
			Expect(marker).To(BeAnExistingFile())
			Expect(output).To(ContainSubstring("Package already absent"))
			Expect(output).To(ContainSubstring("Docker data was kept"))
		})

		It("removes the owned apt source and keyring while preserving data after manual package removal", func() {
			distro := osRelease("ID")
			if distro != "debian" && distro != "ubuntu" {
				Skip("requires Debian or Ubuntu")
			}
			const source = "/etc/apt/sources.list.d/docker.sources"
			const key = "/etc/apt/keyrings/docker.gpg"
			Expect(source).NotTo(BeAnExistingFile())
			Expect(key).NotTo(BeAnExistingFile())
			DeferCleanup(func() { run("sudo", "-n", "rm", "-f", "--", source, key) })
			install("Docker", "apt", fmt.Sprintf(`          sources:
            - name: docker
              uri: https://download.docker.com/linux/%[1]s
              suites: ["{codename}"]
              components: [stable]
              arch: [amd64, arm64, armhf, s390x, ppc64el]
              key_url: https://download.docker.com/linux/%[1]s/gpg
              key_fingerprint: 9DC858229FC7DD38854AE2D88D81803C0EBFCD88
`, distro))
			Expect(source).To(BeAnExistingFile())
			Expect(key).To(BeAnExistingFile())
			run("sudo", "-n", "apt-get", "remove", "-y", "dos2unix")
			Expect(packageNameSet(installedPackages(home))).NotTo(HaveKey("dos2unix"))
			output := cli("uninstall", "--app", "Docker", "--remove-docker-data", "--force")
			Expect(source).NotTo(BeAnExistingFile())
			Expect(key).NotTo(BeAnExistingFile())
			Expect(marker).To(BeAnExistingFile())
			Expect(output).To(ContainSubstring("Docker data was kept"))
			Expect(installedApps(home, config)).NotTo(ContainElement("Docker"))
		})
	})

	It("removes exactly the package named in the offline preview", func() {
		const name = "uninstall-roundtrip"
		install(name, nativeMethod(), "")
		before := installedPackages(home)
		preview := cli("uninstall", "--app", name, "--dry-run")
		Expect(preview).To(MatchRegexp(`(?m)Would uninstall uninstall-roundtrip via .*\bdos2unix\b`))
		Expect(preview).To(ContainSubstring("Dependents were not checked"))
		Expect(preview).NotTo(ContainSubstring("plugin bootstrap not initialized"))
		Expect(installedPackages(home)).To(Equal(before))
		cli("uninstall", "--app", name, "--force")
		after := installedPackages(home)
		Expect(addedPackageNames(after, before)).To(Equal([]string{"dos2unix"}))
		Expect(addedPackageNames(before, after)).To(BeEmpty())
		Expect(installedApps(home, config)).NotTo(ContainElement(name))
	})
})
