package rpmtest

import (
	"context"
	"os/exec"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/onsi/ginkgo/v2"
	"github.com/onsi/gomega"
)

// TrackCheckedPath returns the path resolved by the last rpmkeys command.
// Inspect its working directory after the caller has configured the command.
func TrackCheckedPath() func() string {
	original := sdk.NewCommandContext
	var check *exec.Cmd
	sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd := original(ctx, name, args...)
		if name == "rpmkeys" {
			check = cmd
		}
		return cmd
	}
	ginkgo.DeferCleanup(func() { sdk.NewCommandContext = original })
	return func() string {
		ginkgo.GinkgoHelper()
		gomega.Expect(check).NotTo(gomega.BeNil())
		gomega.Expect(check.Args[1:]).To(gomega.Equal([]string{"--checksig", "-v", "./package.rpm"}))
		gomega.Expect(filepath.IsAbs(check.Dir)).To(gomega.BeTrue())
		return filepath.Join(check.Dir, check.Args[3])
	}
}
