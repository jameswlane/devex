package presence_test

import (
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("BinaryInstalled under sudo", func() {
	It("checks the invoking user's home rather than root's home", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome := GinkgoT().TempDir()
		aliceHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))

		aliceBin := filepath.Join(aliceHome, ".local", "bin", "alice-tool")
		Expect(os.MkdirAll(filepath.Dir(aliceBin), 0o755)).To(Succeed())
		Expect(os.WriteFile(aliceBin, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())

		aliceCustom := filepath.Join(aliceHome, "custom-bin", "alice-custom")
		Expect(os.MkdirAll(filepath.Dir(aliceCustom), 0o755)).To(Succeed())
		Expect(os.WriteFile(aliceCustom, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())

		rootBin := filepath.Join(rootHome, ".local", "bin", "root-only-tool")
		Expect(os.MkdirAll(filepath.Dir(rootBin), 0o755)).To(Succeed())
		Expect(os.WriteFile(rootBin, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())

		Expect(presence.BinaryInstalled(types.InstallOption{
			Config: map[string]any{"installed_binary": "alice-tool"},
		})).To(BeTrue())
		Expect(presence.BinaryInstalled(types.InstallOption{
			Config: map[string]any{"installed_binary": "~/custom-bin/alice-custom"},
		})).To(BeTrue())
		Expect(presence.BinaryInstalled(types.InstallOption{
			Config: map[string]any{"installed_binary": "root-only-tool"},
		})).To(BeFalse())
	})
})
