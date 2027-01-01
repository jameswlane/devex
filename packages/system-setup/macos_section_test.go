package main

import (
	"errors"
	"os/user"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
)

// useMacHome gives the spec a user with an empty home folder. The adapter records
// every command that a handler runs in another way than through commandOutput.
func useMacHome() (string, *recordingPrivilegeAdapter) {
	home := GinkgoT().TempDir()
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "DEVEX_CONFIG_DIR", "DEVEX_DATA_DIR", "DEVEX_STATE_DIR", "DEVEX_CACHE_DIR", "DEVEX_DRY_RUN"} {
		GinkgoT().Setenv(key, "")
	}
	adapter := &recordingPrivilegeAdapter{}
	oldAdapter, oldResolver := sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver
	DeferCleanup(func() { sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver = oldAdapter, oldResolver })
	sdk.DefaultPrivilegeAdapter = adapter
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
		return sdk.PrivilegeResolver{
			CurrentUser: func() (*user.User, error) {
				return &user.User{Username: "alice", Uid: "501", Gid: "20", HomeDir: home}, nil
			},
			LookupUser: func(string) (*user.User, error) { return nil, errors.New("unexpected account lookup") },
			Getenv:     func(string) string { return "" },
		}
	}
	return home, adapter
}
