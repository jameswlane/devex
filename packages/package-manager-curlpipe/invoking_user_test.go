package main_test

import (
	"context"
	"os"
	"os/user"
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
		rootHome, aliceHome = GinkgoT().TempDir(), GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), rootHome)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(main.SetTargetOS("linux"))
		original := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = original })
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    true,
				CurrentUser: func() (*user.User, error) { return root, nil },
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: aliceHome}, nil
				},
				Getenv: os.Getenv,
			}
		}
	})

	DescribeTable("looks in the home the script ran in",
		func(sudoUser, scope, installedBinary string, inRoot, inAlice bool, want sdk.ResultStatus) {
			if os.PathSeparator == '\\' {
				Skip("Windows has no execute bit and no sudo")
			}
			GinkgoT().Setenv("SUDO_USER", sudoUser)
			for home, present := range map[string]bool{rootHome: inRoot, aliceHome: inAlice} {
				if present {
					Expect(os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755)).To(Succeed())
					Expect(os.WriteFile(filepath.Join(home, ".local", "bin", "tool"), nil, 0o755)).To(Succeed()) //nolint:gosec // test executable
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
