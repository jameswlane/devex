package utils_test

import (
	"os"
	"os/user"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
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
			Skip("requires /etc/shells")
		}
	})

	DescribeTable("passes the resolved username to chsh",
		func(sudoUser, expectedUser string) {
			recorder := sdktest.NewRecorder(GinkgoT(), "chsh")
			GinkgoT().Setenv("USER", "root")
			GinkgoT().Setenv("SUDO_USER", sudoUser)

			root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}
			alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: "/home/alice"}
			overrideResolver(true, root, map[string]*user.User{"alice": alice})

			Expect(utils.ChangeUserShell("/bin/sh")).To(Succeed())

			calls := recorder.Calls("chsh")
			Expect(calls).To(HaveLen(1))
			Expect(calls[0].Args).To(Equal([]string{"-s", "/bin/sh", expectedUser}))
		},
		Entry("elevated with SUDO_USER=alice", "alice", "alice"),
		Entry("elevated without SUDO_USER", "", "root"),
	)

	It("fails without calling chsh when SUDO_USER does not resolve", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "chsh")
		GinkgoT().Setenv("USER", "root")
		GinkgoT().Setenv("SUDO_USER", "ghost")

		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}
		overrideResolver(true, root, nil)

		err := utils.ChangeUserShell("/bin/sh")
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("resolve the user whose shell to change"))
		Expect(err.Error()).To(ContainSubstring("ghost"))
		Expect(recorder.Calls("chsh")).To(BeEmpty())
	})
})
