package testhelper_test

import (
	"os"
	"os/exec"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("GitArgs", func() {
	It("commits without starting background maintenance (#1689)", func(ctx SpecContext) {
		if _, err := exec.LookPath("git"); err != nil {
			Skip("requires git")
		}
		repo := GinkgoT().TempDir()
		trace := filepath.Join(GinkgoT().TempDir(), "trace")
		GinkgoT().Setenv("GIT_CONFIG_NOSYSTEM", "1")
		GinkgoT().Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
		GinkgoT().Setenv("GIT_TRACE", trace)
		for _, args := range [][]string{
			{"init", "--quiet"},
			{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "first"},
		} {
			output, err := exec.CommandContext(ctx, "git", testhelper.GitArgs(repo, args...)...).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output))
		}
		log, err := os.ReadFile(trace)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(log)).To(ContainSubstring("commit"))
		Expect(string(log)).NotTo(ContainSubstring("maintenance run"))
	})
})
