package utils_test

import (
	"os"
	"os/user"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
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
		DeferCleanup(utils.SetLoginShellForTesting(""))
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

	It("asks for no password when the login shell is already that one", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "chsh")
		link := filepath.Join(GinkgoT().TempDir(), "sh")
		Expect(os.Symlink("/bin/sh", link)).To(Succeed())
		for _, current := range []string{"/bin/sh", link} {
			DeferCleanup(utils.SetLoginShellForTesting(current))
			Expect(utils.ChangeUserShell("/bin/sh")).To(Succeed())
		}
		Expect(recorder.Calls("chsh")).To(BeEmpty())
	})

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

	It("passes a shell path as a positional argument and skips sudo when already root", func() {
		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		shellPath := filepath.Join(testhost.TempDir(GinkgoT()), "my'shell")
		testhost.Symlink(GinkgoT(), exe, shellPath)

		recorder := sdktest.NewRecorder(GinkgoT(), "chsh", "sh")
		root := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}
		overrideResolver(true, root, nil)

		Expect(utils.ChangeUserShell(shellPath)).To(Succeed())
		shCalls := recorder.Calls("sh")
		Expect(shCalls).To(HaveLen(1))
		Expect(shCalls[0].ElevationRequested).To(BeFalse())
		Expect(shCalls[0].Args).To(HaveLen(4))
		Expect(shCalls[0].Args[0]).To(Equal("-c"))
		Expect(shCalls[0].Args[1]).NotTo(ContainSubstring(shellPath))
		Expect(shCalls[0].Args[1]).To(ContainSubstring(`"$1"`))
		Expect(shCalls[0].Args[3]).To(Equal(shellPath))
	})

	It("uses interactive sudo with a positional shell path for a normal user", func() {
		exe, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		shellPath := filepath.Join(testhost.TempDir(GinkgoT()), "my'shell")
		testhost.Symlink(GinkgoT(), exe, shellPath)

		recorder := sdktest.NewRecorder(GinkgoT(), "chsh", "sh")
		alice := &user.User{Username: "alice", Uid: "1000", Gid: "1000", HomeDir: "/home/alice"}
		overrideResolver(false, alice, nil)

		Expect(utils.ChangeUserShell(shellPath)).To(Succeed())
		shCalls := recorder.Calls("sh")
		Expect(shCalls).To(HaveLen(1))
		Expect(shCalls[0].ElevationRequested).To(BeTrue())
		Expect(shCalls[0].Args).To(HaveLen(4))
		Expect(shCalls[0].Args[0]).To(Equal("-c"))
		Expect(shCalls[0].Args[1]).NotTo(ContainSubstring(shellPath))
		Expect(shCalls[0].Args[1]).To(ContainSubstring(`"$1"`))
		Expect(shCalls[0].Args[3]).To(Equal(shellPath))
		// Plain interactive sudo (no -n) so a password prompt still works.
		sudoCalls := recorder.Calls("sudo")
		Expect(sudoCalls).To(HaveLen(1))
		Expect(sudoCalls[0].Args[0]).To(Equal("sh"))
	})
})
