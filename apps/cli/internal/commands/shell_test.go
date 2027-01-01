package commands_test

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Shell user resolution", func() {
	overrideResolver := func(elevated bool, current *user.User, lookup map[string]*user.User) {
		origResolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() {
			sdk.NewPrivilegeResolver = origResolver
		})
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated: elevated,
				CurrentUser: func() (*user.User, error) {
					return current, nil
				},
				LookupUser: func(name string) (*user.User, error) {
					if u, ok := lookup[name]; ok {
						return u, nil
					}
					return nil, user.UnknownUserError(name)
				},
				Getenv: os.Getenv,
			}
		}
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("chsh is not supported on Windows")
		}
		prevDryRun := viper.GetBool("dry-run")
		viper.Set("dry-run", false)
		DeferCleanup(func() {
			viper.Set("dry-run", prevDryRun)
		})
	})

	DescribeTable("passes the resolved username to chsh",
		func(elevated bool, sudoUser, expectedUser string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "zsh", "chsh")
			GinkgoT().Setenv("SUDO_USER", sudoUser)

			if elevated {
				GinkgoT().Setenv("USER", "root")
				root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}
				alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: "/home/alice"}
				overrideResolver(true, root, map[string]*user.User{"alice": alice})
			}

			shellPath, err := exec.LookPath("zsh")
			Expect(err).NotTo(HaveOccurred())

			cmd := commands.NewShellCmd(nil, config.CrossPlatformSettings{})
			cmd.SetArgs([]string{"zsh"})
			Expect(cmd.ExecuteContext(context.Background())).To(Succeed())

			calls := recorder.Calls("chsh")
			Expect(calls).To(HaveLen(1))
			Expect(calls[0].Args).To(Equal([]string{"-s", shellPath, expectedUser}))
		},
		Entry("unelevated user", false, "", "devex-test-user"),
		Entry("elevated with SUDO_USER=alice", true, "alice", "alice"),
		Entry("elevated without SUDO_USER", true, "", "root"),
	)

	It("fails without calling chsh when SUDO_USER does not resolve", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zsh", "chsh")
		GinkgoT().Setenv("USER", "root")
		GinkgoT().Setenv("SUDO_USER", "ghost")

		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}
		overrideResolver(true, root, nil)

		cmd := commands.NewShellCmd(nil, config.CrossPlatformSettings{})
		cmd.SetArgs([]string{"zsh"})
		err := cmd.ExecuteContext(context.Background())
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("resolve the user whose shell to change"))
		Expect(err.Error()).To(ContainSubstring("ghost"))
		Expect(recorder.Calls("chsh")).To(BeEmpty())
	})
})
