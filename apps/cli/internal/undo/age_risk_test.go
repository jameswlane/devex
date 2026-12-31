package undo_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("Age risk on undo operations", func() {
	const ageRisk = "Operation is more than 1 hour old"

	var (
		baseDir   string
		configDir string
		stateDir  string
		manager   *undo.UndoManager
		recorded  time.Time
	)

	freezeAt := func(t time.Time) {
		DeferCleanup(undo.FreezeClock(t))
	}

	historyJSON := func() string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(stateDir), undo.UndoHistoryFile)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	BeforeEach(func() {
		baseDir = GinkgoT().TempDir()
		configDir = filepath.Join(baseDir, "config")
		stateDir = version.StateDir(baseDir)
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("state: initial\n"), 0o600)).To(Succeed())
		manager = undo.NewUndoManager(baseDir)
		recorded = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	})

	It("reports the age risk in all readers and refuses undo without force once past 1 hour", func() {
		freezeAt(recorded)
		op, err := manager.RecordOperation("config-change", "Changed setting", "setting", nil)
		Expect(err).NotTo(HaveOccurred())

		freezeAt(recorded.Add(61 * time.Minute))

		ops, err := manager.GetUndoableOperations(0)
		Expect(err).NotTo(HaveOccurred())
		Expect(ops).To(HaveLen(1))
		Expect(ops[0].UndoRisks).To(ContainElement(ageRisk))

		last, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		Expect(last.UndoRisks).To(ContainElement(ageRisk))

		details, err := manager.GetOperationDetails(op.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(details.UndoRisks).To(ContainElement(ageRisk))

		_, err = manager.UndoOperation(op.ID, false)
		Expect(err).To(MatchError(And(ContainSubstring("has risks"), ContainSubstring(ageRisk))))

		res, err := manager.UndoOperation(op.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Success).To(BeTrue())
	})

	DescribeTable("does not report the age risk at or before 1 hour",
		func(elapsed time.Duration) {
			freezeAt(recorded)
			op, err := manager.RecordOperation("config-change", "Changed setting", "setting", nil)
			Expect(err).NotTo(HaveOccurred())

			freezeAt(recorded.Add(elapsed))

			ops, err := manager.GetUndoableOperations(0)
			Expect(err).NotTo(HaveOccurred())
			Expect(ops).To(HaveLen(1))
			Expect(ops[0].UndoRisks).NotTo(ContainElement(ageRisk))

			last, err := manager.Last()
			Expect(err).NotTo(HaveOccurred())
			Expect(last.UndoRisks).NotTo(ContainElement(ageRisk))

			details, err := manager.GetOperationDetails(op.ID)
			Expect(err).NotTo(HaveOccurred())
			Expect(details.UndoRisks).NotTo(ContainElement(ageRisk))

			res, err := manager.UndoOperation(op.ID, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(res.Success).To(BeTrue())
		},
		Entry("at 59 minutes", 59*time.Minute),
		Entry("at exactly 1 hour", time.Hour),
	)

	It("never saves the age risk to the history file after UpdateOperation or undoing another operation", func() {
		freezeAt(recorded)
		oldOp, err := manager.RecordOperation("config-change", "Older change", "old", nil)
		Expect(err).NotTo(HaveOccurred())

		freezeAt(recorded.Add(61 * time.Minute))
		Expect(manager.UpdateOperation(oldOp.ID)).To(Succeed())
		Expect(historyJSON()).NotTo(ContainSubstring(ageRisk))

		recentOp, err := manager.RecordOperation("config-change", "Recent change", "recent", nil)
		Expect(err).NotTo(HaveOccurred())
		_, err = manager.UndoOperation(recentOp.ID, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(historyJSON()).NotTo(ContainSubstring(ageRisk))
	})
})
