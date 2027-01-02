//go:build e2e

package e2e_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// packageManagerCase is one real install/remove round trip through a
// package-manager plugin. Adding a package manager is one entry here plus its
// fixture in testdata/configs.
type packageManagerCase struct {
	method          string   // install_method; the plugin is package-manager-<method>
	distros         []string // <ID>-<VERSION_ID> from /etc/os-release, e.g. ubuntu-24.04
	fixture         string   // config file under testdata/configs naming only this package
	pkg             string   // application name in the fixture
	verifyInstalled func(home string)
	verifyRemoved   func(home string)
}

var rpmDistros = []string{"fedora-44", "fedora-45", "centos-9", "centos-10"}

var packageManagerCases = []packageManagerCase{
	{
		method:          "apt",
		distros:         []string{"ubuntu-24.04", "ubuntu-26.04", "debian-12", "debian-13"},
		fixture:         "apt-jq.yaml",
		pkg:             "jq",
		verifyInstalled: dpkgInstalled("jq", "jq", "--version"),
		verifyRemoved:   dpkgRemoved("jq", "jq"),
	},
	{method: "dnf", distros: rpmDistros, fixture: "dnf-jq.yaml", pkg: "jq", verifyInstalled: rpmInstalled("jq"), verifyRemoved: rpmRemoved("jq")},
	{method: "zypper", distros: []string{"opensuse-tumbleweed", "opensuse-leap-16.0", "opensuse-leap-16.1"}, fixture: "zypper-jq.yaml", pkg: "jq", verifyInstalled: rpmInstalled("jq"), verifyRemoved: rpmRemoved("jq")},
	// Arch is rolling, so its distro key is the bare ID (see currentDistro).
	{method: "pacman", distros: []string{"arch"}, fixture: "pacman-jq.yaml", pkg: "jq", verifyInstalled: pacmanInstalled("jq"), verifyRemoved: pacmanRemoved("jq")},
}

// The install timeout covers apt-get update plus the download on a slow mirror.
const packageInstallTimeout = 10 * time.Minute

var _ = Describe("Package manager install lifecycle", func() {
	It("covers this sandbox's distro", Label("destructive"), func() {
		if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
			Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
		}
		var distros []string
		for _, entry := range packageManagerCases {
			distros = append(distros, entry.distros...)
		}
		// A distro key mismatch would otherwise skip every lifecycle spec silently.
		Expect(distros).To(ContainElement(currentDistro()), "no package-manager lifecycle matches distro %q", currentDistro())
	})

	for _, entry := range packageManagerCases {
		Describe(entry.method+" installs "+entry.pkg, Ordered, Label("destructive", "pm:"+entry.method), func() {
			var home, fixture string
			var plugins map[string]pluginState

			BeforeAll(func() {
				if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
					Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
				}
				if distro := currentDistro(); !contains(entry.distros, distro) {
					Skip(fmt.Sprintf("%s suite runs on %s, not %s", entry.method, strings.Join(entry.distros, ", "), distro))
				}
				home = sandbox.isolatedHome()
				fixture = fixturePath(entry.fixture)
			})

			It("installs non-interactively from the config file", func() {
				output, err := sandbox.run(home, sandbox.binary, packageInstallTimeout, nil, "install", "--non-interactive", "--config", fixture)
				Expect(err).NotTo(HaveOccurred(), "non-interactive install failed:\n%s", output)
				Expect(output).To(MatchRegexp(`(?m)^installed %s$`, regexp.QuoteMeta(entry.pkg)), "install must report the package")
				Expect(output).To(ContainSubstring("installed 1 of 1 applications"), "install must summarise one installed application")
			})

			It("downloads the package-manager plugin with the registry SHA256", func() {
				name := "package-manager-" + entry.method
				path := pluginPath(home, name)
				info, err := os.Stat(path)
				Expect(err).NotTo(HaveOccurred(), "install must download %s", name)
				Expect(info.Mode().Perm()&0111).NotTo(BeZero(), "%s must be executable", name)
				Expect(checksum(path)).To(Equal(registryChecksum(name)), "%s SHA256 must match the registry for this OS/arch", name)
			})

			It("really installs the package on the system", func() {
				entry.verifyInstalled(home)
			})

			It("records the package so list installed shows it", func() {
				Expect(installedApps(home, fixture)).To(ContainElement(entry.pkg), "list installed must include %s", entry.pkg)
			})

			It("reports the installed package as healthy", func() {
				output, err := sandbox.run(home, sandbox.binary, time.Minute, nil, "status", "--all", "--no-tui", "--format", "json", "--config", fixture)
				Expect(err).NotTo(HaveOccurred(), "status failed:\n%s", output)
				location := jsonStart.FindStringIndex(output)
				Expect(location).NotTo(BeNil(), "status must print JSON: %s", output)
				var apps []struct {
					Name      string
					Installed bool
					Issues    []string
				}
				Expect(json.Unmarshal([]byte(output[location[0]:]), &apps)).To(Succeed())
				Expect(apps).To(HaveLen(1))
				Expect(apps[0].Name).To(Equal(entry.pkg))
				Expect(apps[0].Installed).To(BeTrue(), "status must verify native installation")
				// Status runs as the unprivileged user, so its repository query
				// must read the metadata the install left rather than fail.
				Expect(apps[0].Issues).NotTo(ContainElement(Or(ContainSubstring("Failed to check"), HavePrefix("repository-status failed"))), "status must query the package's repository")
				entry.verifyInstalled(home)
			})

			It("is safe to run again without downloading anything", func() {
				plugins = snapshotPlugins(home)
				// Separate runs by more than coarse filesystem timestamp resolution.
				time.Sleep(1100 * time.Millisecond)
				output, err := sandbox.run(home, sandbox.binary, packageInstallTimeout, nil, "install", "--non-interactive", "--config", fixture)
				Expect(err).NotTo(HaveOccurred(), "repeat install must succeed:\n%s", output)
				Expect(output).To(ContainSubstring("skipped " + entry.pkg + " (already installed)"))
				Expect(snapshotPlugins(home)).To(Equal(plugins), "repeat install must not download or replace any plugin")
				entry.verifyInstalled(home)
			})

			It("uninstalls the package without prompting and clears tracking", func() {
				// run gives the CLI no stdin, so a prompt reads EOF instead of hanging.
				output, err := sandbox.run(home, sandbox.binary, packageInstallTimeout, nil, "uninstall", "--app", entry.pkg, "--force", "--config", fixture)
				Expect(err).NotTo(HaveOccurred(), "uninstall failed:\n%s", output)
				entry.verifyRemoved(home)
				Expect(installedApps(home, fixture)).NotTo(ContainElement(entry.pkg), "uninstall must clear the tracking record")
			})

			It("reports the removed package as not installed rather than as a failed query", func() {
				// Uninstall cleared tracking, so name the app; status exits 1 when it is not installed.
				output, stderr, err := sandbox.runWithStderr(home, sandbox.binary, time.Minute, nil, "status", "--app", entry.pkg, "--no-tui", "--format", "json", "--config", fixture)
				Expect(err).To(HaveOccurred(), "status must fail for a missing application:\n%s%s", output, stderr)
				var apps []struct {
					Name      string
					Installed bool
					Status    string
				}
				location := jsonStart.FindStringIndex(output)
				Expect(location).NotTo(BeNil(), "status must print JSON: %s%s", output, stderr)
				Expect(json.Unmarshal([]byte(output[location[0]:]), &apps)).To(Succeed())
				Expect(apps).To(HaveLen(1))
				Expect(apps[0].Name).To(Equal(entry.pkg))
				Expect(apps[0].Installed).To(BeFalse())
				Expect(apps[0].Status).To(Equal("not_installed"), "the plugin must report absence, not a query error:\n%s", stderr)
			})
		})
	}
})

// Fedora 45 signs during the build with sq. Earlier images use rpmsign
// with a throwaway GPG key after the build. Only the sandbox trusts it.
func signRPM(home, file string) {
	GinkgoHelper()
	const signer = "DevEx RPM fixture <rpm@example.invalid>"
	key := filepath.Join(home, "fixture.asc")
	output, err := sandbox.run(home, "gpg", time.Minute, nil, "--batch", "--passphrase", "", "--quick-gen-key", signer, "rsa2048", "sign", "0")
	Expect(err).NotTo(HaveOccurred(), "creating the signing key failed:\n%s", output)
	output, err = sandbox.run(home, "gpg", time.Minute, nil, "--armor", "--output", key, "--export", signer)
	Expect(err).NotTo(HaveOccurred(), "exporting the signing key failed:\n%s", output)
	output, err = sandbox.run(home, "rpmsign", time.Minute, nil, "--define", "_gpg_name "+signer, "--define", "__gpg /usr/bin/gpg", "--addsign", file)
	Expect(err).NotTo(HaveOccurred(), "signing the RPM failed:\n%s", output)
	trustRPMKey(home, key)
}

func trustRPMKey(home, key string) {
	GinkgoHelper()
	output, err := sandbox.run(home, "sudo", time.Minute, nil, "rpmkeys", "--import", key)
	Expect(err).NotTo(HaveOccurred(), "trusting the signing key failed:\n%s", output)
}

func trustSignedBuilds(home string) {
	GinkgoHelper()
	const helper = "rpm-setup-autosign"
	output, err := sandbox.run(home, helper, time.Minute, map[string]string{"USER": "tester"}, "--prog", "sq")
	Expect(err).NotTo(HaveOccurred(), "creating the signing key failed:\n%s", output)
	keys, err := filepath.Glob(filepath.Join(home, ".config", "rpm", "*.asc"))
	Expect(err).NotTo(HaveOccurred())
	Expect(keys).To(HaveLen(1), "%s must export its public key:\n%s", helper, output)
	trustRPMKey(home, keys[0])
}

var _ = Describe("RPM local package lifecycle", Ordered, Label("destructive", "pm:rpm"), func() {
	const packageName = "devex-rpm-roundtrip"
	var home, packageFile string

	BeforeAll(func() {
		if os.Getenv("DEVEX_E2E_DESTRUCTIVE") != "1" {
			Skip("requires DEVEX_E2E_DESTRUCTIVE=1 in a disposable sandbox")
		}
		if distro := currentDistro(); !contains(rpmDistros, distro) {
			Skip(fmt.Sprintf("RPM local package lifecycle runs on %s, not %s", strings.Join(rpmDistros, ", "), distro))
		}
		home = sandbox.isolatedHome()

		topdir := filepath.Join(home, "rpmbuild")
		for _, directory := range []string{"BUILD", "BUILDROOT", "RPMS", "SOURCES", "SPECS", "SRPMS"} {
			Expect(os.MkdirAll(filepath.Join(topdir, directory), 0o700)).To(Succeed())
		}
		spec := fmt.Sprintf(`Name: %s
Version: 1.0
Release: 1
Summary: DevEx RPM plugin round-trip fixture
License: MIT
BuildArch: noarch

%%description
Tiny noarch package for the isolated RPM plugin lifecycle.

%%files
`, packageName)
		specFile := filepath.Join(topdir, "SPECS", packageName+".spec")
		Expect(os.WriteFile(specFile, []byte(spec), 0o600)).To(Succeed())
		autosign := currentDistro() == "fedora-45"
		if autosign {
			trustSignedBuilds(home)
		}
		output, err := sandbox.run(home, "rpmbuild", time.Minute, nil, "-bb", "--define", "_topdir "+topdir, specFile)
		Expect(err).NotTo(HaveOccurred(), "rpmbuild failed:\n%s", output)
		packageFile = filepath.Join(topdir, "RPMS", "noarch", packageName+"-1.0-1.noarch.rpm")
		Expect(packageFile).To(BeAnExistingFile())
		if !autosign {
			signRPM(home, packageFile)
		}

		output, err = sandbox.run(home, sandbox.binary, time.Minute, nil, "plugin", "install", "package-manager-rpm")
		Expect(err).NotTo(HaveOccurred(), "installing the source RPM plugin failed:\n%s", output)
	})

	// The plugin runs through devex, which writes the protocol v2 request.
	runPlugin := func(timeout time.Duration, args ...string) (string, error) {
		return sandbox.run(home, sandbox.binary, timeout, nil, append([]string{"plugin", "run", "package-manager-rpm"}, args...)...)
	}

	It("installs the local noarch package", func() {
		output, err := runPlugin(time.Minute, "install", packageFile)
		Expect(err).NotTo(HaveOccurred(), "RPM plugin install failed:\n%s", output)
	})

	It("reports the package as installed", func() {
		output, err := runPlugin(30*time.Second, "is-installed", packageName)
		Expect(err).NotTo(HaveOccurred(), "RPM plugin installed query failed:\n%s", output)
	})

	It("removes the package", func() {
		output, err := runPlugin(time.Minute, "uninstall", packageName)
		Expect(err).NotTo(HaveOccurred(), "RPM plugin remove failed:\n%s", output)
	})

	It("reports the removed package as not installed", func() {
		output, err := runPlugin(30*time.Second, "is-installed", packageName)
		var exitErr *exec.ExitError
		Expect(errors.As(err, &exitErr)).To(BeTrue(), "missing package must fail the query: %v\n%s", err, output)
		Expect(exitErr.ExitCode()).To(Equal(1), "missing package must exit 1:\n%s", output)
		Expect(output).To(ContainSubstring("not installed: " + packageName))
	})
})

// dpkgInstalled checks dpkg's status for pkg and runs the installed command.
func dpkgInstalled(pkg, command string, args ...string) func(home string) {
	return func(home string) {
		output, err := sandbox.run(home, "dpkg", 30*time.Second, nil, "-s", pkg)
		Expect(err).NotTo(HaveOccurred(), "dpkg -s %s must succeed:\n%s", pkg, output)
		Expect(output).To(ContainSubstring("Status: install ok installed"), "dpkg must report %s installed", pkg)
		output, err = sandbox.run(home, command, 30*time.Second, nil, args...)
		Expect(err).NotTo(HaveOccurred(), "%s %s must run:\n%s", command, strings.Join(args, " "), output)
	}
}

// dpkgRemoved checks that dpkg no longer reports pkg and command is gone.
func dpkgRemoved(pkg, command string) func(home string) {
	return func(home string) {
		output, err := sandbox.run(home, "dpkg", 30*time.Second, nil, "-s", pkg)
		Expect(err).To(HaveOccurred(), "dpkg -s %s must fail after remove:\n%s", pkg, output)
		_, err = exec.LookPath(command)
		Expect(err).To(HaveOccurred(), "%s must no longer be on PATH", command)
	}
}

// jsonStart finds the encoded app list: an array, or null when nothing is installed.
var jsonStart = regexp.MustCompile(`(?m)^(\[|null$)`)

// installedApps returns the names `devex list installed` reports for config.
func installedApps(home, config string) []string {
	output, err := sandbox.run(home, sandbox.binary, time.Minute, nil, "list", "installed", "--format", "json", "--config", config)
	Expect(err).NotTo(HaveOccurred(), "list installed failed:\n%s", output)
	// Startup diagnostics may precede the JSON document on the combined output.
	location := jsonStart.FindStringIndex(output)
	Expect(location).NotTo(BeNil(), "list installed must print JSON:\n%s", output)
	start := location[0]
	var apps []struct{ Name string }
	Expect(json.Unmarshal([]byte(output[start:]), &apps)).To(Succeed(), "decode list installed JSON:\n%s", output)
	names := make([]string, 0, len(apps))
	for _, app := range apps {
		names = append(names, app.Name)
	}
	return names
}

// currentDistro names the sandbox like its Dockerfile. Rolling releases have
// a snapshot VERSION_ID (Arch: 20261122.0.629543), so they are named by ID alone.
func currentDistro() string {
	if id := osRelease("ID"); id == "opensuse-tumbleweed" || id == "arch" {
		return id
	}
	return osRelease("ID") + "-" + osRelease("VERSION_ID")
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// fixturePath resolves a config fixture under DEVEX_E2E_TESTDATA.
func fixturePath(name string) string {
	path := filepath.Join(envDefault("DEVEX_E2E_TESTDATA", "/opt/devex-e2e/testdata"), "configs", name)
	_, err := os.Stat(path)
	Expect(err).NotTo(HaveOccurred(), "fixture %s must exist (set DEVEX_E2E_TESTDATA)", path)
	return path
}

// fixtureApplications returns the names a config fixture's applications list
// refers to: string entries as written, inline definitions by their name.
func fixtureApplications(path string) (byName, inline []string) {
	data, err := os.ReadFile(path)
	Expect(err).NotTo(HaveOccurred(), "read fixture %s", path)
	var config struct {
		Applications []yaml.Node `yaml:"applications"`
	}
	Expect(yaml.Unmarshal(data, &config)).To(Succeed(), "parse fixture %s", path)
	for _, node := range config.Applications {
		if node.Kind == yaml.ScalarNode {
			byName = append(byName, node.Value)
			continue
		}
		var app struct {
			Name string `yaml:"name"`
		}
		Expect(node.Decode(&app)).To(Succeed(), "decode inline application in %s", path)
		inline = append(inline, app.Name)
	}
	Expect(len(byName)+len(inline)).To(BeNumerically(">", 0), "fixture %s must list applications", path)
	return byName, inline
}

// rpmInstalled verifies the native package database and the installed binary.
func rpmInstalled(pkg string) func(string) {
	return func(home string) {
		output, err := sandbox.run(home, "rpm", 30*time.Second, nil, "-q", pkg)
		Expect(err).NotTo(HaveOccurred(), "rpm -q %s failed:\n%s", pkg, output)
		output, err = sandbox.run(home, pkg, 30*time.Second, nil, "--version")
		Expect(err).NotTo(HaveOccurred(), "%s must execute:\n%s", pkg, output)
	}
}

func rpmRemoved(pkg string) func(string) {
	return func(home string) {
		output, err := sandbox.run(home, "rpm", 30*time.Second, nil, "-q", pkg)
		Expect(err).To(HaveOccurred(), "rpm -q %s must fail after removal:\n%s", pkg, output)
		Expect(output).To(ContainSubstring("is not installed"))
		_, err = exec.LookPath(pkg)
		Expect(err).To(HaveOccurred(), "%s must be absent from PATH", pkg)
	}
}

// pacmanInstalled verifies the local package database and the installed binary.
func pacmanInstalled(pkg string) func(string) {
	return func(home string) {
		output, err := sandbox.run(home, "pacman", 30*time.Second, nil, "-Q", pkg)
		Expect(err).NotTo(HaveOccurred(), "pacman -Q %s failed:\n%s", pkg, output)
		output, err = sandbox.run(home, pkg, 30*time.Second, nil, "--version")
		Expect(err).NotTo(HaveOccurred(), "%s must execute:\n%s", pkg, output)
	}
}

func pacmanRemoved(pkg string) func(string) {
	return func(home string) {
		output, err := sandbox.run(home, "pacman", 30*time.Second, map[string]string{"LC_ALL": "C"}, "-Q", pkg)
		Expect(err).To(HaveOccurred(), "pacman -Q %s must fail after removal:\n%s", pkg, output)
		Expect(output).To(ContainSubstring("package '%s' was not found", pkg))
		_, err = exec.LookPath(pkg)
		Expect(err).To(HaveOccurred(), "%s must be absent from PATH", pkg)
	}
}
