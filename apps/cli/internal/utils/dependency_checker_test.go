package utils_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

var _ = Describe("CheckDependencies", func() {
	It("finds executables on PATH without which or executing them", func() {
		directory := GinkgoT().TempDir()
		name := "test-dependency"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		Expect(os.WriteFile(filepath.Join(directory, name), []byte("not executable content"), 0755)).To(Succeed())
		GinkgoT().Setenv("PATH", directory)
		Expect(utils.CheckDependencies(context.Background(), []utils.Dependency{{Name: "test", Command: name}})).To(Succeed())
	})
	It("reports the missing dependency", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		Expect(utils.CheckDependencies(context.Background(), []utils.Dependency{{Name: "Git", Command: "git"}})).To(MatchError("missing dependency: Git (command: git)"))
	})
	It("honors context cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		Expect(utils.CheckDependencies(ctx, []utils.Dependency{{Name: "git", Command: "git"}})).To(MatchError(context.Canceled))
	})
})
