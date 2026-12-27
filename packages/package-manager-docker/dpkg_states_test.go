package main

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("dpkg package state detection (#1336)", func() {
	var recorder *sdktest.Recorder

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "apt-get", "dpkg-query")
		recorder.Fallback("dpkg-query", sdktest.Response{ExitCode: 1})
	})

	newDebianInstaller := func() *DockerInstaller {
		path := filepath.Join(GinkgoT().TempDir(), "os-release")
		Expect(os.WriteFile(path, []byte("ID=debian\nVERSION_CODENAME=bookworm\n"), 0o600)).To(Succeed())
		installer := NewDockerPlugin()
		installer.osReleasePath = path
		installer.systemdRunDir = GinkgoT().TempDir()
		installer.goos = "linux"
		installer.systemBinaryDirs = []string{}
		return installer
	}

	DescribeTable("classifies every dpkg Status-Status value for packageInstalled and remove-engine",
		func(status string, wantPresent bool) {
			recorder.Script("dpkg-query", []string{"-W", "-f=${db:Status-Status}", "docker-ce"}, sdktest.Response{Stdout: status})

			present, err := packageInstalled(context.Background(), "apt", "docker-ce")
			Expect(err).NotTo(HaveOccurred())
			Expect(present).To(Equal(wantPresent))

			_, err = sdktest.RunProvider(context.Background(), newDebianInstaller(), sdktest.NewRequest("remove-engine").Build())
			Expect(err).NotTo(HaveOccurred())
			if wantPresent {
				Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{
					Args:               []string{"remove", "-y", "docker-ce"},
					ElevationRequested: true,
				}}))
			} else {
				Expect(recorder.Calls("apt-get")).To(BeEmpty())
			}
		},
		Entry("installed", "installed", true),
		Entry("not-installed", "not-installed", false),
		Entry("config-files", "config-files", false),
		Entry("empty output", "", false),
		Entry("half-configured", "half-configured", true),
		Entry("unpacked", "unpacked", true),
		Entry("half-installed", "half-installed", true),
		Entry("triggers-awaited", "triggers-awaited", true),
		Entry("triggers-pending", "triggers-pending", true),
	)
})
