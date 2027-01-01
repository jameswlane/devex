package testhelper_test

import (
	"context"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("BuildOldWinget", func() {
	It("keeps Go's module cache out of an isolated home folder", func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		Expect(testhelper.BuildOldWinget(context.Background(), GinkgoT().TempDir())).To(Succeed())
		Expect(filepath.Join(home, "go")).NotTo(BeADirectory())
	})
})
