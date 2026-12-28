package main_test

import (
	"os"
	"os/user"
	"testing"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func TestShell(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Shell Plugin Suite")
}

// Every spec runs with a throwaway HOME so no test can edit the real user's
// shell rc files. Specs that need a specific HOME still override it; Setenv
// restores the previous value after each spec.
//
// Root gets its home from the account database instead of HOME, so the account
// is a stand-in too, and always unelevated.
var _ = BeforeEach(func() {
	home := GinkgoT().TempDir()
	testhost.SetHome(GinkgoT(), home)
	GinkgoT().Setenv("DEVEX_DATA_DIR", "")
	GinkgoT().Setenv("XDG_DATA_HOME", "")

	resolver := sdk.NewPrivilegeResolver
	DeferCleanup(func() { sdk.NewPrivilegeResolver = resolver })
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		account := func() (*user.User, error) {
			return &user.User{Username: "tester", Uid: "1000", Gid: "1000", HomeDir: home}, nil
		}
		return sdk.PrivilegeResolver{
			CurrentUser: account,
			LookupUser:  func(string) (*user.User, error) { return account() },
			Getenv:      os.Getenv,
		}
	}
})
