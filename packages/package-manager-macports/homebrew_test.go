package main

import (
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("The Homebrew warning", func() {
	// install runs one install of git, which port had not installed before, and
	// returns what the plugin printed.
	install := func(after string) string {
		GinkgoHelper()
		scriptInstalled("", after)
		return sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := run(request(sdk.CommandInstall, "git").Build())
			Expect(err == nil).To(Equal(after != ""))
		})
	}

	It("shows once and leaves PATH and Homebrew alone", func() {
		recorder := newRecorder("port", "brew")
		path := os.Getenv("PATH")
		Expect(install(gitActive)).To(ContainSubstring(homebrewWarning))
		Expect(install(gitActive)).NotTo(ContainSubstring("Homebrew"))
		Expect(os.Getenv("PATH")).To(Equal(path))
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	It("finds a Homebrew that is not on PATH", func() {
		newRecorder("port")
		brew := filepath.Join(GinkgoT().TempDir(), "brew")
		Expect(os.WriteFile(brew, nil, 0o700)).To(Succeed()) // #nosec G306 -- a fake executable
		brewPaths = []string{brew}
		Expect(install(gitActive)).To(ContainSubstring(homebrewWarning))
	})

	It("shows again after an install that failed, as macOS drops that output", func() {
		newRecorder("port", "brew")
		Expect(install("")).To(ContainSubstring(homebrewWarning))
		Expect(install(gitActive)).To(ContainSubstring(homebrewWarning))
	})

	It("stays away without Homebrew and when nothing is installed", func() {
		newRecorder("port")
		Expect(install(gitActive)).NotTo(ContainSubstring("Homebrew"))

		newRecorder("port", "brew")
		scriptInstalled(gitActive)
		Expect(sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := run(request(sdk.CommandInstall, "git").Build())
			Expect(err).NotTo(HaveOccurred())
		})).NotTo(ContainSubstring("Homebrew"))
	})

	It("keeps its record out of the user's home when the plugin is root", func() {
		newRecorder("port", "brew")
		rootHome, userHome := sdktest.UnderSudo(GinkgoT(), sdk.UnixSudoAdapter{})
		GinkgoT().Setenv("XDG_STATE_HOME", "")
		Expect(install(gitActive)).To(ContainSubstring(homebrewWarning))
		Expect(install(gitActive)).NotTo(ContainSubstring("Homebrew"))
		Expect(os.ReadDir(userHome)).To(BeEmpty())
		Expect(os.ReadDir(rootHome)).NotTo(BeEmpty())
	})
})
