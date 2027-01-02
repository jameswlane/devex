package homebrew

import (
	"context"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("Homebrew on this computer (#1731)", func() {
	var root string
	brew := func(prefix string, mode os.FileMode) string {
		GinkgoHelper()
		dir := filepath.Join(root, prefix, "bin")
		Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\n"), mode)).To(Succeed())
		return dir
	}
	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "Homebrew is only for macOS and Linux")
		root = GinkgoT().TempDir()
		GinkgoT().Setenv("PATH", filepath.Join(root, "empty"))
		old := prefixes
		DeferCleanup(func() { prefixes = old })
		prefixes = []string{filepath.Join(root, "opt"), filepath.Join(root, "usr")}
	})

	It("is absent without a brew on PATH or in a standard folder", func() {
		brew("opt", 0o600)
		Expect(Find()).To(BeEmpty())
		Expect(Present()).To(BeFalse())
	})
	It("is found in a standard folder that isn't on PATH", func() {
		dir := brew("usr", 0o700)
		Expect(Find()).To(Equal(dir))
	})
	It("prefers the one on PATH", func() {
		brew("opt", 0o700)
		dir := brew("own", 0o700)
		GinkgoT().Setenv("PATH", dir)
		Expect(Find()).To(Equal(dir))
	})

	It("parses the Homebrew version from brew --version output", func() {
		prevElevated := isElevated
		DeferCleanup(func() { isElevated = prevElevated })
		isElevated = func() bool { return false } // the suite may run as root
		dir := brew("ver", 0o700)
		Expect(os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\nprintf 'Homebrew 4.6.12\\nHomebrew/homebrew-core (git revision 1234)\\n'\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("PATH", dir)
		Expect(Version(GinkgoT().Context())).To(Equal("4.6.12"))
		Expect(parseVersion("warning: something\nHomebrew 4.6.12-42-gabcdef\n")).To(Equal("4.6.12-42-gabcdef"))
		Expect(parseVersion("unexpected output")).To(BeEmpty())
	})

	It("never runs brew as pure root and uses the invoking-user runner under sudo", func() {
		dir := brew("elev", 0o700)
		marker := filepath.Join(root, "ran-as-root")
		Expect(os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\ntouch '"+marker+"'\nprintf 'Homebrew 4.6.12\\n'\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("PATH", dir)

		prevElevated, prevUser, prevRun := isElevated, invokingUser, runAsInvokingUser
		DeferCleanup(func() {
			isElevated, invokingUser, runAsInvokingUser = prevElevated, prevUser, prevRun
		})
		isElevated = func() bool { return true }

		By("leaving version empty without executing brew when there is no invoking non-root user")
		invokingUser = func() (*sdk.UserIdentity, error) { return nil, nil }
		runAsInvokingUser = func(context.Context, homeowner.Command, sdk.OperationIO) error {
			Fail("must not invoke runner without an invoking user")
			return nil
		}
		Expect(Version(GinkgoT().Context())).To(BeEmpty())
		Expect(marker).NotTo(BeAnExistingFile())

		By("running brew through the invoking-user path under sudo")
		invokingUser = func() (*sdk.UserIdentity, error) {
			return &sdk.UserIdentity{Username: "ada", UID: "1000", GID: "1000"}, nil
		}
		var captured homeowner.Command
		runAsInvokingUser = func(_ context.Context, cmd homeowner.Command, streams sdk.OperationIO) error {
			captured = cmd
			_, _ = streams.Stdout.Write([]byte("Homebrew 4.6.12\n"))
			return nil
		}
		Expect(Version(GinkgoT().Context())).To(Equal("4.6.12"))
		Expect(captured.Name).To(Equal(filepath.Join(dir, "brew")))
		Expect(captured.Args).To(Equal([]string{"--version"}))
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("times out a stuck brew --version probe promptly", func() {
		dir := brew("slow", 0o700)
		Expect(os.WriteFile(filepath.Join(dir, "brew"), []byte("#!/bin/sh\nsleep 10\n"), 0o600)).To(Succeed())
		GinkgoT().Setenv("PATH", dir)

		prevTimeout := versionProbeTimeout
		versionProbeTimeout = 100 * time.Millisecond
		DeferCleanup(func() { versionProbeTimeout = prevTimeout })

		start := time.Now()
		Expect(Version(GinkgoT().Context())).To(BeEmpty())
		Expect(time.Since(start)).To(BeNumerically("<", 3*time.Second))
	})

	It("looks again for the account right before the package runs", func() {
		DeferCleanup(SetForTesting("", ""))
		Expect(CheckInstall("homebrew")).To(Succeed())
		checkPackage = func() string { return "which is grace and not ada" }
		Expect(CheckInstall("homebrew")).To(MatchError(ContainSubstring("DevEx can't install Homebrew here: which is grace and not ada")))
		Expect(CheckInstall("Fd")).To(Succeed())
		Find = func() string { return root }
		Expect(CheckInstall(App)).To(Succeed(), "an upgrade keeps its owner")
	})

	DescribeTable("says where Homebrew's installer doesn't work", func(system, arch, version, reason string) {
		if reason == "" {
			Expect(problem(system, arch, version)).To(BeEmpty())
			return
		}
		Expect(problem(system, arch, version)).To(ContainSubstring(reason))
	},
		Entry("Apple silicon", "darwin", "arm64", "26.1", ""),
		Entry("an unknown macOS version", "darwin", "arm64", "", ""),
		Entry("an old macOS", "darwin", "arm64", "14.7.2", "needs macOS 15 or later, and this Mac has 14.7.2"),
		Entry("an Intel Mac", "darwin", "amd64", "15.1", "Intel"),
		Entry("Linux", "linux", "arm64", "", ""),
		Entry("Linux on another processor", "linux", "386", "", "no installer for this processor"),
		Entry("Windows", "windows", "amd64", "", "only for macOS and Linux"))

	DescribeTable("says when Homebrew's package would not give this account a Homebrew", func(known, managed bool, screen, reason string) {
		if reason == "" {
			Expect(ownerProblem(known, managed, screen, "ada")).To(BeEmpty())
			return
		}
		Expect(ownerProblem(known, managed, screen, "ada")).To(ContainSubstring(reason))
	},
		Entry("the account on the screen", false, false, "ada", ""),
		Entry("another account on the screen", false, false, "bob", "which is bob and not ada"),
		Entry("the login window", false, false, "root", "nobody is"),
		Entry("an administrator's choice", false, true, "ada", "already chooses"),
		Entry("a package that was deleted by hand", true, false, "ada", "sudo pkgutil --forget sh.brew.homebrew"))

	DescribeTable("names this system's own folder and source", func(system, arch, prefix, source string) {
		old := prefixes
		prefixes = []string{"/opt/homebrew", "/usr/local", "/home/linuxbrew/.linuxbrew"}
		DeferCleanup(func() { prefixes = old })
		DeferCleanup(types.PinCatalogOSForTesting(system))
		DeferCleanup(types.PinCatalogArchForTesting(arch))
		Expect(Prefix()).To(Equal(prefix))
		Expect(Facts()).To(ContainElements(
			HaveField("Text", ContainSubstring("Adds "+prefix+",")), HaveField("Text", ContainSubstring(source))))
	},
		Entry("Apple silicon", "darwin", "arm64", "/opt/homebrew", "signed by Homebrew"),
		Entry("an Intel Mac", "darwin", "amd64", "/usr/local", "signed by Homebrew"),
		Entry("Linux", "linux", "amd64", "/home/linuxbrew/.linuxbrew", "install script"))
})
