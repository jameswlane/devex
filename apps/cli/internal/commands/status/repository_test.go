package status_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Structured package identity in status checks", func() {
	It("queries the resolved package name instead of display name for repository and security checks", func() {
		if runtime.GOOS == "windows" {
			Skip("uses POSIX command stubs")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))

		binDir := GinkgoT().TempDir()
		logPath := filepath.Join(binDir, "calls.log")
		stubScript := "#!/bin/sh\nprintf '%s:%s\\n' \"$(basename \"$0\")\" \"$*\" >> " + logPath + "\nexit 0\n"
		for _, bin := range []string{"apt-cache", "apt"} {
			Expect(os.WriteFile(filepath.Join(binDir, bin), []byte(stubScript), 0o755)).To(Succeed()) //nolint:gosec // test executable
		}
		GinkgoT().Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		app := (&types.CrossPlatformApp{
			Name: "GitHub CLI",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config:   map[string]any{"packages": []string{"gh"}},
			}},
		}).ToLegacyAppConfig()
		Expect(app.InstallCommand).To(BeEmpty())

		_ = status.CheckRepositoryStatus(context.Background(), &app)
		_ = status.CheckSecurityAndUpdates(context.Background(), &app)

		recorded, err := os.ReadFile(logPath)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(recorded)).To(ContainSubstring("apt-cache:policy gh"))
		Expect(string(recorded)).To(ContainSubstring("apt:list --upgradable gh"))
		Expect(string(recorded)).NotTo(ContainSubstring("GitHub CLI"))
	})
})
