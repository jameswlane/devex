package bootstrap

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("APT and DNF retry execution boundary", func() {
	BeforeEach(func() {
		DeferCleanup(testhelper.PinFirstPartyProviders())
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set("install-retry-delay", "1ns")
		viper.Set("install-retry-max-delay", "1ns")
	})
	It("retries native stderr failures through the real manager and keeps diagnostics off stdout", func() {
		dir := GinkgoT().TempDir()
		count := filepath.Join(dir, "attempts")
		writeFakePlugin(dir, fakePluginConfig{Name: "package-manager-apt", Mode: "apt-retry", MarkerPath: count})
		bootstrap := &PluginBootstrap{manager: sdk.NewExecutableManager(dir)}
		var stdout, stderr bytes.Buffer
		req := sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		_, err := bootstrap.RunPluginWithIO(context.Background(), "package-manager-apt", req, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
		Expect(err).NotTo(HaveOccurred())
		Expect(stdout.String()).To(Equal("{\"installed\":true}\n"))
		Expect(stderr.String()).To(ContainSubstring("503 Service Unavailable"))
		Expect(stderr.String()).To(ContainSubstring("attempt 1/3 failed"))
	})
	DescribeTable("does not retry unapproved operation shapes", func(req sdk.Request) {
		dir := GinkgoT().TempDir()
		count := filepath.Join(dir, "attempts")
		writeFakePlugin(dir, fakePluginConfig{Name: "package-manager-apt", Mode: "apt-fail", MarkerPath: count})
		bootstrap := &PluginBootstrap{manager: sdk.NewExecutableManager(dir)}
		var stderr bytes.Buffer
		_, err := bootstrap.RunPluginWithIO(context.Background(), "package-manager-apt", req, sdk.OperationIO{Stderr: &stderr})
		Expect(err).To(HaveOccurred())
		data, err := os.ReadFile(count)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("attempt\n"))
		Expect(stderr.String()).NotTo(ContainSubstring("retrying"))
	},
		Entry("uninstall", sdktest.NewRequest(sdk.CommandUninstall).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()),
		Entry("update", sdktest.NewRequest("update").Build()),
		Entry("destructive suffix", sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "git-", Packages: []string{"git-"}}).Build()),
	)
	It("retries a dnf5 transient download failure once and labels the notice", func() {
		dir := GinkgoT().TempDir()
		count := filepath.Join(dir, "attempts")
		writeFakePlugin(dir, fakePluginConfig{Name: "package-manager-dnf", Mode: "dnf-retry", MarkerPath: count})
		bootstrap := &PluginBootstrap{manager: sdk.NewExecutableManager(dir)}
		var stderr bytes.Buffer
		req := sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		_, err := bootstrap.RunPluginWithIO(context.Background(), "package-manager-dnf", req, sdk.OperationIO{Stderr: &stderr})
		Expect(err).NotTo(HaveOccurred())
		data, err := os.ReadFile(count)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("attempt\nattempt\n"))
		Expect(stderr.String()).To(ContainSubstring("Status code: 503"))
		Expect(stderr.String()).To(ContainSubstring("DNF install attempt 1/3 failed"))
	})
})
