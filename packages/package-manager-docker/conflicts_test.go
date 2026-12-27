package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Conflicting package detection (#778)", func() {
	newInstaller := func(release string) *DockerInstaller {
		path := filepath.Join(GinkgoT().TempDir(), "os-release")
		Expect(os.WriteFile(path, []byte(release), 0o600)).To(Succeed())
		installer := NewDockerPlugin()
		installer.osReleasePath = path
		installer.systemdRunDir = GinkgoT().TempDir()
		installer.goos = "linux"
		installer.systemBinaryDirs = []string{}
		return installer
	}

	Context("on Fedora/RHEL (dnf family)", func() {
		It("stops before installing prerequisites or downloading the repo when conflicting packages are installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "curl", "install", "rpm", "systemctl")
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			recorder.Script("rpm", []string{"-q", "--quiet", "containerd"}, sdktest.Response{ExitCode: 0})
			recorder.Script("rpm", []string{"-q", "--quiet", "runc"}, sdktest.Response{ExitCode: 0})

			installer := newInstaller("ID=fedora\n")

			_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(HavePrefix("containerd, runc"))
			Expect(err.Error()).To(And(
				ContainSubstring("nothing was changed"),
				ContainSubstring("sudo dnf remove containerd runc"),
				ContainSubstring("/var/lib/docker"),
			))
			Expect(recorder.Calls("dnf")).To(BeEmpty())
			Expect(recorder.Calls("curl")).To(BeEmpty())
			Expect(recorder.Calls("install")).To(BeEmpty())
			Expect(recorder.Calls("systemctl")).To(BeEmpty())

			// Describe returns the same error instead of listing steps that will never run.
			_, descErr := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(descErr).To(HaveOccurred())
			Expect(descErr.Error()).To(ContainSubstring("Error: containerd, runc conflict with Docker Engine"))
			Expect(descErr.Error()).To(ContainSubstring("sudo dnf remove containerd runc"))
		})

		It("does not stop when only podman is installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "curl", "install", "rpm", "systemctl")
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			recorder.Script("rpm", []string{"-q", "--quiet", "podman"}, sdktest.Response{ExitCode: 0})

			desc, err := sdktest.DescribeProvider(context.Background(), newInstaller("ID=fedora\n"), ensureInstalledReq(false))
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).NotTo(BeEmpty())
			for _, call := range recorder.Calls("rpm") {
				Expect(call.Args).NotTo(ContainElement("podman"))
			}
		})

		It("catches a conflicting CLI-only package on Fedora", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "dnf", "curl", "install", "rpm", "systemctl")
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 1})
			recorder.Script("rpm", []string{"-q", "--quiet", "docker-cli"}, sdktest.Response{ExitCode: 0})

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=fedora\n"), ensureInstalledReq(false))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(HavePrefix("docker-cli"))
			Expect(err.Error()).To(ContainSubstring("sudo dnf remove docker-cli"))
			Expect(recorder.Calls("dnf")).To(BeEmpty())
			Expect(recorder.Calls("curl")).To(BeEmpty())
		})
	})

	Context("on Debian/Ubuntu (apt family)", func() {
		It("stops with conflict error before the apt provider error when containerd or runc is installed", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "dpkg-query", "systemctl")
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "containerd"}, sdktest.Response{Stdout: "installed"})
			recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "runc"}, sdktest.Response{Stdout: "installed"})

			installer := newInstaller("ID=debian\nVERSION_CODENAME=bookworm\n")

			_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(HavePrefix("containerd, runc"))
			Expect(err.Error()).To(And(
				ContainSubstring("nothing was changed"),
				ContainSubstring("sudo apt-get remove containerd runc"),
				ContainSubstring("/var/lib/docker"),
			))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())

			_, descErr := sdktest.DescribeProvider(context.Background(), installer, ensureInstalledReq(false))
			Expect(descErr).To(HaveOccurred())
			Expect(descErr.Error()).To(ContainSubstring("Error: containerd, runc conflict with Docker Engine"))
			Expect(descErr.Error()).To(ContainSubstring("sudo apt-get remove containerd runc"))
		})

		It("reports docker-cli as the conflict on a CLI-only Debian host", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "apt-get", "dpkg-query")
			recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})
			recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
			recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "docker-cli"}, sdktest.Response{Stdout: "installed"})

			_, err := sdktest.RunProvider(context.Background(), newInstaller("ID=ubuntu\nVERSION_CODENAME=noble\n"), ensureInstalledReq(false))
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(HavePrefix("docker-cli"))
			Expect(err.Error()).To(ContainSubstring("sudo apt-get remove docker-cli"))
			Expect(recorder.Calls("apt-get")).To(BeEmpty())
		})
	})
})
