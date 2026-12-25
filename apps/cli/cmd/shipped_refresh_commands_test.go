package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Commands that inspect configuration after an upgrade", func() {
	It("accepts an outdated unedited shipped file in config show, config validate and agent init --mcp without writing it", func(ctx SpecContext) {
		// A shape this version rejects, as an older DevEx wrote it.
		const gitPath = "system/git.yaml"
		stale := []byte("settings:\n  pull:\n    rebase: true\n")
		sum := sha256.Sum256(stale)
		home := GinkgoT().TempDir()
		goBin, env := isolatedGoRunEnv(home)
		dataDir := filepath.Join(home, "data")
		env = append(env, "DEVEX_DATA_DIR="+dataDir, "DEVEX_CONFIG_DIR="+filepath.Join(home, "config"), "DEVEX_CACHE_DIR="+filepath.Join(home, "cache"))
		dir := filepath.Join(dataDir, "config")
		Expect(config.WriteDefaultConfig(dir)).To(Succeed())
		staleFile := filepath.Join(dir, filepath.FromSlash(gitPath))
		Expect(os.WriteFile(staleFile, stale, 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, config.ShippedManifestFile), []byte(`{"files":{"`+gitPath+`":"`+hex.EncodeToString(sum[:])+`"}}`), 0600)).To(Succeed())
		_, err := testhelper.SeedProviderIndex(env)
		Expect(err).NotTo(HaveOccurred())
		binary := testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(ctx, goBin, "build", "-o", binary, "main.go")
		build.Env = goBuildEnv(env)
		output, err := build.CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		project := GinkgoT().TempDir()
		for _, args := range [][]string{{"config", "show", "--skip-plugin-download"}, {"config", "validate"}, {"agent", "init", "--mcp"}} {
			command := exec.CommandContext(ctx, binary, args...)
			command.Env = env
			command.Dir = project
			output, err := command.CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), "args=%v output=%s", args, output)
			Expect(os.ReadFile(staleFile)).To(Equal(stale))
		}
	}, SpecTimeout(30*time.Second))
})
