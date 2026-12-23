package main_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Init --force startup recovery", func() {
	It("repairs a malformed shipped file when running init --force --profile backend --non-interactive", func(ctx SpecContext) {
		boundedCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()

		home := GinkgoT().TempDir()
		goBin, buildEnv := isolatedGoRunEnv(home)
		binary := testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(boundedCtx, goBin, "build", "-o", binary, "main.go")
		build.Env = goBuildEnv(buildEnv)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))

		dataDir := filepath.Join(home, "data")
		configTree := filepath.Join(dataDir, "config")
		Expect(config.WriteDefaultConfig(configTree)).To(Succeed())

		const relPath = "applications/development/build-essential.yaml"
		shipped, err := shipconfig.Files.ReadFile(relPath)
		Expect(err).NotTo(HaveOccurred())

		target := filepath.Join(configTree, filepath.FromSlash(relPath))
		Expect(os.WriteFile(target, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

		runEnv := append(append([]string(nil), buildEnv...),
			"DEVEX_CONFIG_DIR="+filepath.Join(home, "config"),
			"DEVEX_STATE_DIR="+filepath.Join(home, "state"),
			"DEVEX_CACHE_DIR="+filepath.Join(home, "cache"),
			"DEVEX_DATA_DIR="+dataDir,
			"DEVEX_TEAM_CONFIG_DIR="+filepath.Join(home, "team"),
			"DEVEX_SKIP_PLUGIN_DOWNLOAD=true",
		)

		cmd := exec.CommandContext(boundedCtx, binary, "init", "--force", "--profile", "backend", "--non-interactive")
		cmd.Env = runEnv
		output, err = cmd.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))

		after, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(shipped))
	})
})
