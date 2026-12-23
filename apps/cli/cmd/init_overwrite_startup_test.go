package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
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
	It("changes nothing while a file it keeps is malformed, then repairs the malformed shipped file", func(ctx SpecContext) {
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

		// An unedited copy of an older shipped file, which startup refreshes
		// for other commands.
		const staleRelPath = "applications/development/git.yaml"
		stale := []byte("name: git\ndescription: older shipped copy\n")
		sum := sha256.Sum256(stale)
		staleTarget := filepath.Join(configTree, filepath.FromSlash(staleRelPath))
		manifest := filepath.Join(configTree, config.ShippedManifestFile)
		Expect(os.WriteFile(staleTarget, stale, 0600)).To(Succeed())
		Expect(os.WriteFile(manifest, []byte(`{"files":{"`+staleRelPath+`":"`+hex.EncodeToString(sum[:])+`"}}`), 0600)).To(Succeed())
		custom := filepath.Join(configTree, "applications", "development", "my-tool.yaml")
		Expect(os.WriteFile(custom, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

		runInit := func() ([]byte, error) {
			cmd := exec.CommandContext(boundedCtx, binary, "init", "--force", "--profile", "backend", "--non-interactive")
			cmd.Env = runEnv
			return cmd.CombinedOutput()
		}

		// Contents only: Windows updates directory timestamps lazily.
		contents := func() map[string]string {
			files := map[string]string{}
			Expect(filepath.WalkDir(configTree, func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				files[path] = string(data)
				return err
			})).To(Succeed())
			return files
		}
		before := contents()
		output, err = runInit()
		Expect(err).To(HaveOccurred())
		Expect(string(output)).To(ContainSubstring("my-tool.yaml"))
		Expect(contents()).To(Equal(before))

		Expect(os.Remove(custom)).To(Succeed())
		output, err = runInit()
		Expect(err).NotTo(HaveOccurred(), string(output))

		after, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(shipped))
	})
})
