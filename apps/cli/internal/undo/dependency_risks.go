package undo

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/templates/customundo"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type configTier struct {
	part   backup.Part
	prefix string
	dir    string
	loaded *config.TierApplications
}

// dependencyRiskChecker loads the current configuration tiers once per command
// and evaluates dependency-loss risks for each shown or undone operation.
// Unreadable configuration or backups return no risks and never block undo.
type dependencyRiskChecker struct {
	um             *UndoManager
	initDone       bool
	unusable       bool
	bundled        []types.CrossPlatformApp
	tiers          []configTier
	currentApps    []types.CrossPlatformApp
	currentAliases map[string]string
	fileSums       map[backup.File]string
}

func (um *UndoManager) newDependencyRiskChecker() *dependencyRiskChecker {
	return &dependencyRiskChecker{
		um:       um,
		fileSums: make(map[backup.File]string),
	}
}

// withDynamicRisks returns a copy of op with transient age and dependency-loss
// risks attached. Keeping them off the stored struct ensures history writes
// never persist computed risks.
func (c *dependencyRiskChecker) withDynamicRisks(op *UndoOperation) *UndoOperation {
	copyOp := withAgeRisk(op)
	if depRisks := c.risks(op); len(depRisks) > 0 {
		copyOp.UndoRisks = append(copyOp.UndoRisks, depRisks...)
	}
	return copyOp
}

func (c *dependencyRiskChecker) risks(op *UndoOperation) []string {
	if op == nil || !op.undoable() || op.BackupID == "" || op.Operation == setupundo.Operation || customundo.Handles(op.Operation) {
		return nil
	}

	if changesFiles(op.Operation) {
		return c.risksForFileChanges(op)
	}
	return c.risksForFullRestore(op)
}

func (c *dependencyRiskChecker) risksForFileChanges(op *UndoOperation) []string {
	hasAppChange := false
	for _, change := range op.Changes {
		if change.Part != backup.PartSettings && config.IsTierAppPath(change.Path) {
			hasAppChange = true
			break
		}
	}
	if !hasAppChange {
		return nil
	}

	if !c.ensureLoaded() {
		return nil
	}

	overridesByTier := make(map[int]map[string][]byte)
	wantedRestore := make(map[backup.File]bool)
	for _, change := range op.Changes {
		if change.Part == backup.PartSettings || !config.IsTierAppPath(change.Path) {
			continue
		}
		nowSum := c.currentChecksum(change.File)
		if nowSum == change.Before || nowSum != change.After {
			continue
		}
		tierIdx, rel, ok := c.matchTier(change.File)
		if !ok {
			continue
		}
		if change.Before == "" {
			if overridesByTier[tierIdx] == nil {
				overridesByTier[tierIdx] = make(map[string][]byte)
			}
			overridesByTier[tierIdx][rel] = nil
		} else {
			wantedRestore[change.File] = true
		}
	}

	if len(wantedRestore) > 0 {
		restored, err := c.um.backupManager.ReadBackupFiles(op.BackupID, func(file backup.File) bool { return wantedRestore[file] })
		if err != nil {
			return nil
		}
		for file, data := range restored {
			tierIdx, rel, ok := c.matchTier(file)
			if !ok {
				continue
			}
			if overridesByTier[tierIdx] == nil {
				overridesByTier[tierIdx] = make(map[string][]byte)
			}
			overridesByTier[tierIdx][rel] = data
		}
	}
	if len(overridesByTier) == 0 {
		return nil
	}

	return c.risksAfter(func(i int, tier configTier) ([]types.CrossPlatformApp, error) {
		if overrides, changed := overridesByTier[i]; changed {
			return tier.loaded.AppsWithOverrides(overrides)
		}
		return tier.loaded.Apps(), nil
	})
}

func (c *dependencyRiskChecker) risksForFullRestore(op *UndoOperation) []string {
	if !c.ensureLoaded() {
		return nil
	}
	storedParts := make(map[backup.Part]bool)
	backupFiles, err := c.um.backupManager.ReadBackupFiles(op.BackupID, func(file backup.File) bool {
		storedParts[file.Part] = true
		return file.Part != backup.PartSettings && config.IsTierAppPath(file.Path)
	})
	if err != nil || len(storedParts) == 0 {
		return nil
	}
	snapshotsByTier := make(map[int]map[string][]byte)
	for file, data := range backupFiles {
		tierIdx, rel, ok := c.matchTier(file)
		if !ok {
			continue
		}
		if snapshotsByTier[tierIdx] == nil {
			snapshotsByTier[tierIdx] = make(map[string][]byte)
		}
		snapshotsByTier[tierIdx][rel] = data
	}
	return c.risksAfter(func(i int, tier configTier) ([]types.CrossPlatformApp, error) {
		if tier.part != "" && storedParts[tier.part] {
			return config.LoadTierApplicationsFromSnapshot(tier.dir, snapshotsByTier[i])
		}
		return tier.loaded.Apps(), nil
	})
}

// risksAfter names what the applications lose once each tier holds the
// applications that restored returns for it.
func (c *dependencyRiskChecker) risksAfter(restored func(i int, tier configTier) ([]types.CrossPlatformApp, error)) []string {
	groups := [][]types.CrossPlatformApp{c.bundled}
	for i, tier := range c.tiers {
		apps, err := restored(i, tier)
		if err != nil {
			return nil
		}
		groups = append(groups, apps)
	}
	apps := config.MergeApplications(groups...)
	return lostDependencyRisks(apps, c.currentAliases, types.DependencyAliases(apps))
}

func (c *dependencyRiskChecker) ensureLoaded() bool {
	if c.initDone {
		return !c.unusable
	}
	c.initDone = true

	bundled, err := config.BundledApplications()
	if err != nil {
		c.unusable = true
		return false
	}
	c.bundled = bundled

	c.tiers = c.um.configTiers()
	groups := make([][]types.CrossPlatformApp, 0, len(c.tiers)+1)
	groups = append(groups, c.bundled)
	for i := range c.tiers {
		loaded, err := config.LoadTierApplications(c.tiers[i].dir)
		if err != nil {
			c.unusable = true
			return false
		}
		c.tiers[i].loaded = loaded
		groups = append(groups, loaded.Apps())
	}
	c.currentApps = config.MergeApplications(groups...)
	c.currentAliases = types.DependencyAliases(c.currentApps)
	return true
}

func (um *UndoManager) configTiers() []configTier {
	var home string
	if resolved, err := devexpaths.Resolve(); err == nil {
		home = resolved.Home
	}
	env := (&config.CrossPlatformSettings{HomeDir: home}).GetEnvironment()

	userDir, _ := um.backupManager.PartDir(backup.PartUser)
	defaultsDir, _ := um.backupManager.PartDir(backup.PartDefaults)
	teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR")
	if teamDir == "" {
		teamDir = filepath.Join(um.baseDir, "team")
	}

	var tiers []configTier
	addTier := func(part backup.Part, dir string) {
		if dir == "" {
			return
		}
		tiers = append(tiers, configTier{part: part, dir: dir})
		if env != "" {
			tiers = append(tiers, configTier{
				part:   part,
				prefix: "environments/" + env + "/",
				dir:    filepath.Join(dir, "environments", env),
			})
		}
	}
	if defaultsDir != "" && defaultsDir != userDir {
		addTier(backup.PartDefaults, defaultsDir)
	}
	addTier("", teamDir)
	addTier(backup.PartUser, userDir)
	if userDir != "" {
		if machine := config.MachineIn(userDir); machine.Dir != "" {
			tiers = append(tiers, configTier{
				part:   backup.PartUser,
				prefix: config.MachinesDirectory + "/" + filepath.Base(machine.Dir) + "/",
				dir:    machine.Dir,
			})
		}
	}
	return tiers
}

func (c *dependencyRiskChecker) matchTier(file backup.File) (int, string, bool) {
	slash := filepath.ToSlash(file.Path)
	// Match environment and machine sub-tiers before their parent tier.
	for i := len(c.tiers) - 1; i >= 0; i-- {
		tier := c.tiers[i]
		if tier.part != file.Part {
			continue
		}
		if tier.prefix != "" {
			if rel, ok := strings.CutPrefix(slash, tier.prefix); ok {
				return i, rel, true
			}
			continue
		}
		return i, slash, true
	}
	return -1, "", false
}

func (c *dependencyRiskChecker) currentChecksum(file backup.File) string {
	if sum, cached := c.fileSums[file]; cached {
		return sum
	}
	sum := ""
	if dir, err := c.um.backupManager.PartDir(file.Part); err == nil {
		if f, err := os.DirFS(dir).Open(filepath.ToSlash(file.Path)); err == nil {
			defer f.Close()
			if info, statErr := f.Stat(); statErr == nil && !info.IsDir() {
				h := sha256.New()
				if _, copyErr := io.CopyN(h, f, info.Size()); copyErr == nil {
					sum = hex.EncodeToString(h.Sum(nil))
				}
			}
		}
	}
	c.fileSums[file] = sum
	return sum
}

func lostDependencyRisks(remaining []types.CrossPlatformApp, beforeAliases, afterAliases map[string]string) []string {
	var risks []string
	seen := make(map[string]bool)
	for _, app := range remaining {
		if !hasAnyDependsOn(app) {
			continue
		}
		beforeTargets := appDependencyTargets(app, beforeAliases)
		if len(beforeTargets) == 0 {
			continue
		}
		afterTargets := appDependencyTargets(app, afterAliases)
		for _, target := range beforeTargets {
			if slices.Contains(afterTargets, target) {
				continue
			}
			msg := fmt.Sprintf("Application %s would lose its dependency %s", app.Name, target)
			if !seen[msg] {
				seen[msg] = true
				risks = append(risks, msg)
			}
		}
	}
	slices.Sort(risks)
	return risks
}

func hasAnyDependsOn(app types.CrossPlatformApp) bool {
	if len(app.DependsOn) > 0 {
		return true
	}
	for _, opt := range app.Install {
		if len(opt.DependsOn) > 0 {
			return true
		}
	}
	return false
}

func appDependencyTargets(app types.CrossPlatformApp, aliases map[string]string) []string {
	targets := types.DependencyTargets(app, aliases)
	for _, opt := range app.Install {
		id := opt.OptionID()
		if id == "" || len(opt.DependsOn) == 0 {
			continue
		}
		candidate := app
		candidate.SelectedOptionID = id
		for _, target := range types.DependencyTargets(candidate, aliases) {
			if !slices.Contains(targets, target) {
				targets = append(targets, target)
			}
		}
	}
	return targets
}
