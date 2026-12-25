package tui

import (
	"context"
	"os"
	"os/user"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("TUI install hook runner (#1171)", func() {
	It("actually copies files for copy hooks in the TUI installer", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)

		origResolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = origResolver })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				LookupUser: func(string) (*user.User, error) {
					return &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: home}, nil
				},
				Getenv: func(string) string { return "" },
			}
		}

		src := filepath.Join(home, "source.txt")
		dst := filepath.Join(home, "copied.txt")
		Expect(os.WriteFile(src, []byte("hook-copied-data"), 0o600)).To(Succeed())

		installer := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		DeferCleanup(installer.cancel)
		installer.performanceAnalyzer = nil

		app := types.CrossPlatformApp{
			Name: "tui-copy-app",
			Hooks: types.Hooks{
				PostInstall: []types.InstallCommand{
					{Copy: &types.CopyCommand{Source: "$HOME/source.txt", Destination: "$HOME/copied.txt"}},
				},
			},
			Install: []types.InstallOption{{Provider: "curlpipe", Scope: "user"}},
		}

		Expect(installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})).To(Succeed())
		data, err := os.ReadFile(dst)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(Equal("hook-copied-data"))
	})
})
