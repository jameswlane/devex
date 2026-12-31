package commands

import (
	"context"
	"os/user"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Docker group check under sudo", func() {
	docker := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "docker"}}

	BeforeEach(func() {
		if runtime.GOOS != "linux" {
			Skip("Linux docker group and sudo elevation checks only")
		}
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), GinkgoT().TempDir(), "alice", 4242, 4242))
	})

	It("reads the invoking user's groups and matches whole group names", func() {
		groups := "alice docker\n"
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(plan.Name).To(Equal("groups"))
			Expect(plan.IntendedUser.Username).To(Equal("alice"))
			_, err := streams.Stdout.Write([]byte(groups))
			return err
		}))

		Expect(checkAppPermissions(context.Background(), docker)).To(BeEmpty())
		groups = "alice dockerroot docker-users\n"
		Expect(checkAppPermissions(context.Background(), docker)).To(ContainElement(ContainSubstring("User not in docker group")))
		groups = "alice\n"
		Expect(checkAppPermissions(context.Background(), docker)).To(ContainElement(ContainSubstring("User not in docker group")))
	})

	It("does not require the docker group for plain root", func() {
		rootHome := GinkgoT().TempDir()
		rootAccount := &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: rootHome}
		origResolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = origResolver })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    true,
				CurrentUser: func() (*user.User, error) { return rootAccount, nil },
				LookupUser:  func(string) (*user.User, error) { return rootAccount, nil },
				Getenv:      func(string) string { return "" },
			}
		}
		groupsCalled := false
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(_ context.Context, _ sdk.ExecutionPlan, streams sdk.OperationIO) error {
			groupsCalled = true
			_, err := streams.Stdout.Write([]byte("root\n"))
			return err
		}))

		Expect(checkAppPermissions(context.Background(), docker)).To(BeEmpty())
		Expect(groupsCalled).To(BeFalse())
	})

	It("runs status fixes directly without sudo when already root", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "usermod", "systemctl")
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), GinkgoT().TempDir(), "alice", 4242, 4242))

		attemptFixes(context.Background(), GinkgoWriter, docker, &status.AppStatus{
			Issues: []string{"User not in docker group", "Service not running: docker.service"},
		})

		Expect(rec.Calls("sudo")).To(BeEmpty())
		Expect(rec.Calls("usermod")).To(Equal([]sdktest.Call{{Args: []string{"-aG", "docker", "alice"}, ElevationRequested: false}}))
		Expect(rec.Calls("systemctl")).To(Equal([]sdktest.Call{{Args: []string{"start", "docker.service"}, ElevationRequested: false}}))
	})

	It("keeps interactive sudo for status fixes when running as a normal user", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "usermod", "systemctl")
		bob := &user.User{Username: "bob", Uid: "1000", Gid: "1000", HomeDir: GinkgoT().TempDir()}
		origResolver := sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.NewPrivilegeResolver = origResolver })
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated:    false,
				CurrentUser: func() (*user.User, error) { return bob, nil },
				LookupUser:  func(string) (*user.User, error) { return bob, nil },
				Getenv:      func(string) string { return "" },
			}
		}

		attemptFixes(context.Background(), GinkgoWriter, docker, &status.AppStatus{
			Issues: []string{"User not in docker group", "Service not running: docker.service"},
		})

		Expect(rec.Calls("usermod")).To(Equal([]sdktest.Call{{Args: []string{"-aG", "docker", "bob"}, ElevationRequested: true}}))
		Expect(rec.Calls("systemctl")).To(Equal([]sdktest.Call{{Args: []string{"start", "docker.service"}, ElevationRequested: true}}))
	})
})
