package undo_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/recovery"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("Dependency loss risks on undo", func() {
	var (
		baseDir   string
		configDir string
		stateDir  string
		manager   *undo.UndoManager
		clock     time.Time
	)

	writeApp := func(dir, relPath, content string) {
		GinkgoHelper()
		full := filepath.Join(dir, filepath.FromSlash(relPath))
		Expect(os.MkdirAll(filepath.Dir(full), 0o750)).To(Succeed())
		Expect(os.WriteFile(full, []byte(content), 0o600)).To(Succeed())
	}

	historyJSON := func() string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(stateDir), undo.UndoHistoryFile)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}

	recordAdd := func(target, relPath, content string) *undo.UndoOperation {
		GinkgoHelper()
		clock = clock.Add(time.Second)
		DeferCleanup(undo.FreezeClock(clock))
		op, err := manager.RecordOperation("add", "Add "+target, target, nil)
		Expect(err).NotTo(HaveOccurred())
		writeApp(configDir, relPath, content)
		Expect(manager.UpdateOperation(op.ID)).To(Succeed())
		return op
	}

	BeforeEach(func() {
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		baseDir = GinkgoT().TempDir()
		configDir = filepath.Join(baseDir, "config")
		stateDir = version.StateDir(baseDir)
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("state: initial\n"), 0o600)).To(Succeed())
		manager = undo.NewUndoManager(baseDir)
		clock = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	})

	const basetoolYAML = `name: basetool
description: Base custom tool
category: utilities
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [basetool]
`

	It("reports app-level and per-option dependency loss risks dynamically, never persists them, and warns on force", func() {
		addBase := recordAdd("basetool", "applications/utilities/basetool.yaml", basetoolYAML)

		recordAdd("app-level-user", "applications/utilities/app-level-user.yaml", `name: app-level-user
description: Uses basetool at app level
category: utilities
depends_on: [basetool]
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [app-level-user]
`)

		recordAdd("option-level-user", "applications/utilities/option-level-user.yaml", `name: option-level-user
description: Uses basetool in install option
category: utilities
install:
  - provider: apt
    platforms: [linux]
    depends_on: [basetool]
    apt:
      packages: [option-level-user]
`)

		wantAppRisk := "Application app-level-user would lose its dependency basetool"
		wantOptRisk := "Application option-level-user would lose its dependency basetool"

		details, err := manager.GetOperationDetails(addBase.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(details.UndoRisks).To(ContainElements(wantAppRisk, wantOptRisk))

		ops, err := manager.GetUndoableOperations(10)
		Expect(err).NotTo(HaveOccurred())
		var found *undo.UndoOperation
		for _, op := range ops {
			if op.ID == addBase.ID {
				found = op
			}
		}
		Expect(found).NotTo(BeNil())
		Expect(found.UndoRisks).To(ContainElements(wantAppRisk, wantOptRisk))

		// Computed risks must never be persisted in undo history.
		Expect(historyJSON()).NotTo(ContainSubstring("would lose its dependency"))

		// Without force, undo refuses due to the dependency risk.
		_, err = manager.UndoOperation(addBase.ID, false)
		Expect(err).To(MatchError(And(ContainSubstring("has risks"), ContainSubstring(wantAppRisk))))

		// With force, undo succeeds and reports the lost dependencies as warnings.
		res, err := manager.UndoOperation(addBase.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Success).To(BeTrue())
		Expect(res.Warnings).To(ContainElements(wantAppRisk, wantOptRisk))
		Expect(historyJSON()).NotTo(ContainSubstring("would lose its dependency"))
	})

	It("does not report a risk when the dependency still resolves via the shipped catalog or team tier", func() {
		// Shipped catalog: ripgrep is embedded in the binary.
		addRipgrepOverride := recordAdd("ripgrep", "applications/utilities/ripgrep.yaml", `name: ripgrep
description: Custom ripgrep override
category: utilities
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [ripgrep]
`)
		recordAdd("rg-consumer", "applications/utilities/rg-consumer.yaml", `name: rg-consumer
description: Depends on shipped ripgrep
category: utilities
depends_on: [ripgrep]
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [rg-consumer]
`)

		details, err := manager.GetOperationDetails(addRipgrepOverride.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(details.UndoRisks).To(BeEmpty())

		// Team tier: basetool exists in team config too.
		teamDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", teamDir)
		writeApp(teamDir, "applications/utilities/basetool.yaml", basetoolYAML)

		addBaseOverride := recordAdd("basetool", "applications/utilities/basetool.yaml", basetoolYAML)
		recordAdd("team-consumer", "applications/utilities/team-consumer.yaml", `name: team-consumer
description: Depends on team basetool
category: utilities
depends_on: [basetool]
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [team-consumer]
`)

		teamDetails, err := manager.GetOperationDetails(addBaseOverride.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(teamDetails.UndoRisks).To(BeEmpty())
	})

	It("reports a risk when undoing restores an older version of a file that lacks a dependency identifier", func() {
		recordAdd("basetool-v1", "applications/utilities/basetool.yaml", basetoolYAML)

		// Second operation updates basetool.yaml to also provide extra-pkg.
		updateBase := recordAdd("basetool-v2", "applications/utilities/basetool.yaml", `name: basetool
description: Base custom tool v2
category: utilities
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [basetool, extra-pkg]
`)

		recordAdd("extra-consumer", "applications/utilities/extra-consumer.yaml", `name: extra-consumer
description: Depends on extra-pkg added in v2
category: utilities
depends_on: [extra-pkg]
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [extra-consumer]
`)

		details, err := manager.GetOperationDetails(updateBase.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(details.UndoRisks).To(ContainElement("Application extra-consumer would lose its dependency extra-pkg"))
	})

	It("reports a risk for init operations whose undo removes an application file needed by another app", func() {
		clock = clock.Add(time.Second)
		DeferCleanup(undo.FreezeClock(clock))
		initOp, err := manager.RecordOperation("init", "Initialize config", "config", nil)
		Expect(err).NotTo(HaveOccurred())
		writeApp(configDir, "applications/utilities/basetool.yaml", basetoolYAML)
		Expect(manager.UpdateOperation(initOp.ID)).To(Succeed())

		recordAdd("after-init", "applications/utilities/after-init.yaml", `name: after-init
description: Depends on basetool created during init
category: utilities
depends_on: [basetool]
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [after-init]
`)

		details, err := manager.GetOperationDetails(initOp.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(details.UndoRisks).To(ContainElement("Application after-init would lose its dependency basetool"))
	})

	It("does not break devex recover when the recent undo operation carries a dependency risk", func() {
		// Record a recent add of basetool and then write a dependent app directly
		// so the basetool add remains the most recent undoable operation.
		addBase := recordAdd("basetool", "applications/utilities/basetool.yaml", basetoolYAML)
		writeApp(configDir, "applications/utilities/dependent.yaml", `name: dependent
description: Depends on basetool
category: utilities
depends_on: [basetool]
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [dependent]
`)

		rm := recovery.NewRecoveryManager(baseDir)
		options, err := rm.AnalyzeError(recovery.RecoveryContext{
			Operation: "add",
			Error:     "broken config",
			Timestamp: clock.Add(time.Minute),
		})
		Expect(err).NotTo(HaveOccurred())

		var undoOption *recovery.RecoveryOption
		for i := range options {
			if options[i].ID == "undo-recent-operation" {
				undoOption = &options[i]
				break
			}
		}
		Expect(undoOption).NotTo(BeNil())
		Expect(undoOption.Steps[0].Metadata["undo_id"]).To(Equal(addBase.ID))
		Expect(undoOption.Risks).To(ContainElement("Application dependent would lose its dependency basetool"))

		result, err := rm.ExecuteRecovery(*undoOption, recovery.RecoveryContext{
			Operation: "add",
			Error:     "broken config",
			Timestamp: clock.Add(time.Minute),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(result.Metadata["undo_warnings"]).To(ContainElement("Application dependent would lose its dependency basetool"))
	})
})
