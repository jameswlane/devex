package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Validation startup", func() {
	It("returns typed strict diagnostics without creating application state", func() {
		binary := testhelper.Executable(GinkgoT().TempDir(), "devex")
		build := exec.CommandContext(GinkgoT().Context(), "go", "build", "-o", binary, ".")
		Expect(build.Run()).To(Succeed())
		home := GinkgoT().TempDir()
		dataDir := filepath.Join(home, "data")
		stateDir := filepath.Join(home, "state")
		configRoot := filepath.Join(home, "config")
		cacheDir := filepath.Join(home, "cache")
		configDir := filepath.Join(dataDir, "config", "applications")
		Expect(os.MkdirAll(configDir, 0750)).To(Succeed())
		path := filepath.Join(configDir, "bad.yaml")
		Expect(os.WriteFile(path, []byte("name: broken\ninstall:\n  - provider: aptt\n    platforms: [linux]\n    aptt:\n      packages: [broken]\n"), 0600)).To(Succeed())
		env := append(testhelper.ProfileEnv(home),
			"XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
			"XDG_DATA_HOME="+filepath.Join(home, ".local", "share"),
			"XDG_STATE_HOME="+filepath.Join(home, ".local", "state"),
			"DEVEX_CONFIG_DIR="+configRoot,
			"DEVEX_DATA_DIR="+dataDir,
			"DEVEX_STATE_DIR="+stateDir,
			"DEVEX_CACHE_DIR="+cacheDir,
			"DEVEX_TEAM_CONFIG_DIR=",
		)
		// A cached provider index names apt, so the aptt typo is an unknown
		// provider without reading the registry.
		_, err := testhelper.SeedProviderIndex(env)
		Expect(err).NotTo(HaveOccurred())
		cmd := exec.CommandContext(GinkgoT().Context(), binary, "config", "validate", "--strict", "--format", "json")
		cmd.Env = append(os.Environ(), env...)
		output, err := cmd.Output()
		Expect(err).To(HaveOccurred())
		Expect(string(output)).To(ContainSubstring(`unknown provider \"aptt\"`))
		var report struct {
			Valid  bool `json:"valid"`
			Errors int  `json:"errors"`
		}
		Expect(json.Unmarshal(output, &report)).To(Succeed(), "%s", output)
		Expect(report.Valid).To(BeFalse())
		Expect(report.Errors).To(BeNumerically(">", 0))
		Expect(stateDir).NotTo(BeADirectory())
		Expect(configRoot).NotTo(BeADirectory())
	})
})
