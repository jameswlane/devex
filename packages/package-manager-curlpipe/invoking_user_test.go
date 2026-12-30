package main_test

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("Installed check under sudo (#1567)", func() {
	var rootHome, aliceHome string

	BeforeEach(func() {
		testhost.SkipOnWindows(GinkgoT(), "there is no sudo")
		rootHome, aliceHome = sdktest.UnderSudo(GinkgoT(), sdk.DefaultPrivilegeAdapter)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(main.SetTargetOS("linux"))
	})

	DescribeTable("looks in the home the script ran in",
		func(sudoUser, scope, installedBinary string, inRoot, inAlice bool, want sdk.ResultStatus) {
			program, err := os.Executable()
			Expect(err).NotTo(HaveOccurred())
			GinkgoT().Setenv("SUDO_USER", sudoUser)
			for home, present := range map[string]bool{rootHome: inRoot, aliceHome: inAlice} {
				if present {
					Expect(os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o750)).To(Succeed())
					testhost.Symlink(GinkgoT(), program, filepath.Join(home, ".local", "bin", "tool"))
				}
			}
			resp, err := sdktest.RunProvider(context.Background(), main.NewCurlpipePlugin(),
				sdktest.NewRequest(sdk.CommandIsInstalled).Scope(scope).
					Item(map[string]any{"id": "tool", "url": "https://example.com/i.sh", "installed_binary": installedBinary}).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "tool", Status: want}}))
		},
		Entry("user scope, in the user's home", "alice", "user", "tool", false, true, sdk.StatusInstalled),
		Entry("user scope, by path", "alice", "user", "~/.local/bin/tool", false, true, sdk.StatusInstalled),
		Entry("user scope, only in root's home", "alice", "user", "tool", true, false, sdk.StatusNotInstalled),
		Entry("no scope, in the user's home", "alice", "", "tool", false, true, sdk.StatusInstalled),
		Entry("no scope, in root's home", "alice", "", "tool", true, false, sdk.StatusInstalled),
		Entry("system scope, only in the user's home", "alice", "system", "tool", false, true, sdk.StatusNotInstalled),
		Entry("plain root", "", "", "tool", true, false, sdk.StatusInstalled),
		Entry("plain root ignores another home", "", "", "tool", false, true, sdk.StatusNotInstalled),
	)
})
