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

var _ = Describe("An installer's recorded directory", func() {
	var home, custom, record string
	opt := types.InstallOption{Config: map[string]any{
		"installed_binary": "tool",
		"options":          map[string]any{"install_dir_file": "~/.tool/dir"},
	}}

	BeforeEach(func() {
		home, custom = GinkgoT().TempDir(), GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		record = filepath.Join(home, ".tool", "dir")
		Expect(os.MkdirAll(filepath.Dir(record), 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(custom, testhelper.Executable("", "tool")), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
	})

	It("finds the binary there although it is not on PATH", func() {
		Expect(presence.BinaryInstalled(opt)).To(BeFalse())
		Expect(os.WriteFile(record, []byte(custom+"\n"), 0o600)).To(Succeed())
		Expect(presence.InRecordedDir(opt)).To(BeTrue())
		Expect(presence.BinaryInstalled(opt)).To(BeTrue())
	})

	It("does not trust a record whose binary is gone or whose path is not absolute", func() {
		Expect(os.WriteFile(record, []byte(GinkgoT().TempDir()+"\n"), 0o600)).To(Succeed())
		Expect(presence.BinaryInstalled(opt)).To(BeFalse())
		GinkgoT().Chdir(custom)
		for _, content := range []string{"", "\n", ".\n"} {
			Expect(os.WriteFile(record, []byte(content), 0o600)).To(Succeed())
			Expect(presence.BinaryInstalled(opt)).To(BeFalse(), "%q", content)
		}
	})

	It("follows a symlink in the recorded path before a parent step", func() {
		elsewhere := filepath.Join(GinkgoT().TempDir(), "inner")
		Expect(os.Mkdir(elsewhere, 0o755)).To(Succeed())
		if err := os.Symlink(elsewhere, filepath.Join(custom, "link")); err != nil {
			Skip("symlinks are not available: " + err.Error())
		}
		Expect(os.WriteFile(record, []byte(custom+"/link/..\n"), 0o600)).To(Succeed())
		Expect(presence.BinaryInstalled(opt)).To(BeFalse())
	})
})
