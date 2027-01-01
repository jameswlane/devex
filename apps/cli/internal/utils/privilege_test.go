package utils_test

import (
	"context"
	"os"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("User operation execution", func() {
	It("expands configuration paths from the intended account instead of root's environment", func() {
		GinkgoT().Setenv("HOME", "/root")
		GinkgoT().Setenv("USER", "root")
		GinkgoT().Setenv("LOGNAME", "root")
		identity := sdk.UserIdentity{Username: "alice", UID: "1000", HomeDir: "/Users/alice"}
		Expect(utils.ExpandUserPlaceholders("$HOME/.config/${USER}/$LOGNAME", identity)).To(Equal("/Users/alice/.config/alice/alice"))
	})
	It("passes arguments literally and honors cancellation", func() {
		if runtime.GOOS == "windows" {
			Skip("POSIX printf execution requires Unix")
		}
		if os.Geteuid() == 0 {
			Skip("requires a non-root runner; SDK contracts simulate elevated identity")
		}
		output, err := utils.ExecOperationWithContext(context.Background(), sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "printf", "%s", "hello world; $(false)")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(Equal("hello world; $(false)"))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = utils.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "printf", "%s", "unused")
		Expect(err).To(MatchError(context.Canceled))
	})
})
