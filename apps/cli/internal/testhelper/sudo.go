package testhelper

import (
	"context"
	"os/user"
	"strconv"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// FakePrivilegeAdapter routes sdk.RunOperation calls to a test callback.
type FakePrivilegeAdapter struct {
	RunFunc func(context.Context, sdk.ExecutionPlan, sdk.OperationIO) error
}

// Run implements sdk.PrivilegeAdapter.
func (f FakePrivilegeAdapter) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	return f.RunFunc(ctx, plan, streams)
}

// FakeSudo configures sdk.NewPrivilegeResolver as root running under sudo for
// username (with uid, gid, userHome) while root's home is rootHome. It returns
// a restore function suitable for DeferCleanup.
func FakeSudo(rootHome, userHome, username string, uid, gid int) func() {
	originalResolver := sdk.NewPrivilegeResolver
	account := &user.User{
		Username: username,
		Uid:      strconv.Itoa(uid),
		Gid:      strconv.Itoa(gid),
		HomeDir:  userHome,
	}
	rootAccount := &user.User{
		Username: "root",
		Uid:      "0",
		Gid:      "0",
		HomeDir:  rootHome,
	}
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			Elevated: true,
			CurrentUser: func() (*user.User, error) {
				return rootAccount, nil
			},
			LookupUser: func(name string) (*user.User, error) {
				if name == username {
					return account, nil
				}
				return rootAccount, nil
			},
			Getenv: func(key string) string {
				if key == "SUDO_USER" {
					return username
				}
				return ""
			},
		}
	}
	return func() { sdk.NewPrivilegeResolver = originalResolver }
}

// FakePrivilegeAdapterInstall replaces sdk.DefaultPrivilegeAdapter and returns
// a restore function suitable for DeferCleanup.
func FakePrivilegeAdapterInstall(run func(context.Context, sdk.ExecutionPlan, sdk.OperationIO) error) func() {
	original := sdk.DefaultPrivilegeAdapter
	sdk.DefaultPrivilegeAdapter = FakePrivilegeAdapter{RunFunc: run}
	return func() { sdk.DefaultPrivilegeAdapter = original }
}
