package skillinstall_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	skillinstall "github.com/jameswlane/devex/apps/cli/internal/agentskills/install"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
)

var _ = Describe("Agent skill installation under sudo", func() {
	It("installs user-scoped skills into the invoking user's home, hands over parents and staged files, and leaves root's home untouched", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome := GinkgoT().TempDir()
		aliceHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)

		targetUID := os.Geteuid() + 100
		targetGID := os.Getegid() + 100
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", targetUID, targetGID))

		var chowned []string
		DeferCleanup(homeowner.SetChownForTest(func(file *os.File, path string, uid, gid int) error {
			Expect(file).NotTo(BeNil())
			Expect(uid).To(Equal(targetUID))
			Expect(gid).To(Equal(targetGID))
			chowned = append(chowned, path)
			return nil
		}))

		dest, err := skillinstall.ResolveDestination("claude", "user", "", "my-skill")
		Expect(err).NotTo(HaveOccurred())
		Expect(dest.Root).To(Equal(aliceHome))
		Expect(dest.Path()).To(Equal(filepath.Join(aliceHome, ".claude", "skills", "my-skill")))

		legacy, err := skillinstall.ResolveLegacyCodexDestination("my-skill")
		Expect(err).NotTo(HaveOccurred())
		Expect(legacy.Root).To(Equal(aliceHome))

		root, opened, err := skillinstall.OpenRoot(dest, "user", false)
		Expect(err).NotTo(HaveOccurred())
		Expect(opened).To(BeTrue())
		DeferCleanup(root.Close)

		bundle := fstest.MapFS{
			"SKILL.md":      {Data: []byte("# Skill\n"), Mode: 0o644},
			"bin/helper.sh": {Data: []byte("#!/bin/sh\n"), Mode: 0o755},
		}
		_, err = skillinstall.StageAndPublish(context.Background(), root, dest, bundle, false, false)
		Expect(err).NotTo(HaveOccurred())

		Expect(os.ReadFile(filepath.Join(dest.Path(), "SKILL.md"))).To(Equal([]byte("# Skill\n")))
		Expect(os.ReadFile(filepath.Join(dest.Path(), "bin", "helper.sh"))).To(Equal([]byte("#!/bin/sh\n")))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())

		Expect(chowned).To(ContainElements(
			filepath.Join(aliceHome, ".claude"),
			filepath.Join(aliceHome, ".claude", "skills"),
		))
		Expect(chowned).To(ContainElement(HaveSuffix("SKILL.md")))
		Expect(chowned).To(ContainElement(HaveSuffix(filepath.Join("bin", "helper.sh"))))
	})
})
