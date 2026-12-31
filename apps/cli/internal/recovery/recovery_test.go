package recovery_test

import (
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/recovery"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

var _ = Describe("Undo recovery option", func() {
	var (
		dirs    devexpaths.Dirs
		manager *recovery.RecoveryManager
		undoMgr *undo.UndoManager
	)

	findUndoOption := func(ctx recovery.RecoveryContext) recovery.RecoveryOption {
		GinkgoHelper()
		options, err := manager.AnalyzeError(ctx)
		Expect(err).NotTo(HaveOccurred())
		for _, opt := range options {
			if opt.ID == "undo-recent-operation" {
				return opt
			}
		}
		Fail("undo-recent-operation was not offered")
		return recovery.RecoveryOption{}
	}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs = devexpaths.ForHome(home)
		Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dirs.Config, "config", "system.yaml"), []byte("git: []\n"), 0o600)).To(Succeed())
		manager = recovery.NewRecoveryManager(dirs.Config)
		undoMgr = undo.NewUndoManager(dirs.Config)
	})

	It("includes the operation description and risks, executes with force, and records undo metadata", func() {
		op, err := undoMgr.RecordOperation("config-change", "Changed system settings", "system", map[string]interface{}{
			"change_type": "system",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(op.UndoRisks).To(ContainElement("System configuration changes may affect other applications"))

		ctx := recovery.RecoveryContext{
			Operation: "config",
			Error:     "something failed",
			Timestamp: op.Timestamp.Add(time.Second),
		}
		option := findUndoOption(ctx)

		Expect(option.Description).To(ContainSubstring("Changed system settings"))
		Expect(option.Risks).To(Equal([]string{
			"Will reverse the effects of the recent operation",
			"System configuration changes may affect other applications",
		}))

		result, err := manager.ExecuteRecovery(option, ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(result.Metadata).To(HaveKeyWithValue("undo_message", ContainSubstring("Restored from backup")))
		Expect(result.Metadata).To(HaveKeyWithValue("undo_backup_id", Not(BeEmpty())))
	})
})
