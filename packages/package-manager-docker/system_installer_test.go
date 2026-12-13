package main

import (
	"context"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Docker Engine apt-family handling", func() {
	writeRelease := func(contents string) string {
		path := filepath.Join(GinkgoT().TempDir(), "os-release")
		Expect(os.WriteFile(path, []byte(contents), 0o600)).To(Succeed())
		return path
	}

	newInstaller := func(release string) *DockerInstaller {
		installer := NewDockerPlugin()
		installer.osReleasePath = release
		installer.systemdRunDir = GinkgoT().TempDir()
		return installer
	}

	DescribeTable("directs Debian and Ubuntu installs to the apt catalog entry without invoking apt-get",
		func(release string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "install", "curl", "chmod", "dpkg", "tee")

			_, err := sdktest.RunProvider(context.Background(), newInstaller(writeRelease(release)), ensureInstalledReq(true))

			Expect(err).To(MatchError(And(
				ContainSubstring("apt provider"),
				ContainSubstring("devex install docker"),
			)))
			for _, cmd := range []string{"apt-get", "install", "curl", "chmod", "dpkg", "tee"} {
				Expect(recorder.Calls(cmd)).To(BeEmpty(), "%s must not run on apt family", cmd)
			}
		},
		Entry("Ubuntu", "ID=ubuntu\nVERSION_CODENAME=noble\n"),
		Entry("Debian", "ID=debian\nVERSION_CODENAME=bookworm\n"),
		Entry("shell-escaped quoted values", "ID=\"debian\"\nPRETTY_NAME=\"Debian \\$ test\"\nVERSION_CODENAME=\"trixie\"\n"),
		Entry("Ubuntu derivative", "ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nUBUNTU_CODENAME=noble\nVERSION_CODENAME=wilma\n"),
	)

	It("explains how to install Docker Engine on a CLI-only Debian or Ubuntu host without invoking apt-get", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "docker")
		recorder.Script("docker", []string{"info"}, sdktest.Response{ExitCode: 1, Stderr: "Cannot connect to the Docker daemon\n"})

		_, err := sdktest.RunProvider(context.Background(), newInstaller(writeRelease("ID=ubuntu\nVERSION_CODENAME=noble\n")), ensureInstalledReq(true))

		Expect(err).To(MatchError(And(
			ContainSubstring("apt provider"),
			ContainSubstring("without `dockerd`"),
			ContainSubstring("sudo apt-get install docker-ce"),
		)))
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	It("still adds the user to the docker group on Debian when Docker is already running", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "docker", "getent", "groupadd", "usermod")
		installer := newInstaller(writeRelease("ID=debian\nVERSION_CODENAME=bookworm\n"))
		needs := true
		installer.dockerSudo = &needs

		_, err := sdktest.RunProvider(context.Background(), installer, ensureInstalledReq(true))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("usermod")).To(Equal([]sdktest.Call{{Args: []string{"-aG", "docker", "devex-test-user"}, ElevationRequested: true}}))
	})

	It("still starts an installed daemon on Ubuntu without running apt-get", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "systemctl")
		installer := newInstaller(writeRelease("ID=ubuntu\nVERSION_CODENAME=noble\n"))

		Expect(installer.startDockerService(context.Background(), sdk.NewChanges(false))).To(Succeed())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("systemctl")).To(Equal([]sdktest.Call{{Args: []string{"enable", "--now", "docker.service"}, ElevationRequested: true}}))
	})

	It("rejects a distribution Docker Engine has no install for", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get", "dnf", "pacman", "zypper")
		installer := newInstaller(writeRelease("ID=gentoo\n"))

		err := installer.installDockerEngine(context.Background(), sdk.NewChanges(false))

		Expect(err).To(MatchError(ContainSubstring(`names ID="gentoo"`)))
		for _, manager := range []string{"apt-get", "dnf", "pacman", "zypper"} {
			Expect(recorder.Calls(manager)).To(BeEmpty())
		}
	})
})
