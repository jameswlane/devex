package main_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mise"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("mise on Windows (#917)", func() {
	var (
		home  string
		local string
	)

	BeforeEach(func() {
		DeferCleanup(main.SetTargetOS("windows"))
		home = GinkgoT().TempDir()
		local = GinkgoT().TempDir()
		GinkgoT().Setenv("LOCALAPPDATA", local)
		GinkgoT().Setenv("HOME", home)
		GinkgoT().Setenv("USERPROFILE", home)
		// The PATH this process started with, before mise was installed.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	It("finds mise in ~/.local/bin when installed by mise.run/powershell and prefers it over winget", func() {
		userBin := filepath.Join(home, ".local", "bin")
		Expect(os.MkdirAll(userBin, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(userBin, "mise.exe"), nil, 0o644)).To(Succeed())

		links := filepath.Join(local, "Microsoft", "WinGet", "Links")
		Expect(os.MkdirAll(links, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(links, "mise.exe"), nil, 0o644)).To(Succeed())

		main.AddUserBinToPath()

		Expect(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]).To(Equal(userBin))
	})

	It("finds mise in winget's Links directory when PATH predates the install", func() {
		links := filepath.Join(local, "Microsoft", "WinGet", "Links")
		Expect(os.MkdirAll(links, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(links, "mise.exe"), nil, 0o644)).To(Succeed())

		main.AddUserBinToPath()

		Expect(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]).To(Equal(links))
	})

	It("finds mise in winget's package directory when winget put that on PATH instead of a link", func() {
		bin := filepath.Join(local, "Microsoft", "WinGet", "Packages", "jdx.mise_Microsoft.Winget.Source_8wekyb3d8bbwe", "mise", "bin")
		Expect(os.MkdirAll(bin, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bin, "mise.exe"), nil, 0o644)).To(Succeed())

		main.AddUserBinToPath()

		Expect(strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]).To(Equal(bin))
	})

	It("leaves PATH alone when winget has not installed mise", func() {
		before := os.Getenv("PATH")
		main.AddUserBinToPath()
		Expect(os.Getenv("PATH")).To(Equal(before))
	})

	It("reports how to install mise instead of running the POSIX installer", func() {
		plugin := main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(true))

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("devex install mise"))
		Expect(filepath.Join(os.Getenv("HOME"), ".local", "bin", "mise")).NotTo(BeAnExistingFile())
	})

	It("describes the winget prerequisite without planning the POSIX installer", func() {
		plugin := main.NewMisePlugin()
		plugin.InitLogger(sdk.NewDefaultLogger(true))

		description, err := sdktest.DescribeProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Downloads).To(BeEmpty())
		Expect(description.Actions).To(BeEmpty())
	})
})
