package undo

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/templates/customundo"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// dependencyLossRisks returns a risk for every remaining application that would
// lose a dependency if op were undone. Risks are computed against the current
// configuration and never persisted in undo history.
func (um *UndoManager) dependencyLossRisks(op *UndoOperation) []string {
	if op == nil || !op.undoable() || op.BackupID == "" || op.Operation == setupundo.Operation || customundo.Handles(op.Operation) {
		return nil
	}

	removeFiles, restoreBytes, ok := um.undoAppFileDelta(op)
	if !ok || (len(removeFiles) == 0 && len(restoreBytes) == 0) {
		return nil
	}

	defaultsFiles, teamFiles, userFiles := um.readTierAppFiles()
	shippedApps, _ := config.BundledApplications()

	beforeApps := mergeTierApps(shippedApps, defaultsFiles, teamFiles, userFiles)

	afterDefaults := cloneFileMap(defaultsFiles)
	afterUser := cloneFileMap(userFiles)
	for file := range removeFiles {
		switch file.Part {
		case backup.PartDefaults:
			delete(afterDefaults, file.Path)
		case backup.PartUser:
			delete(afterUser, file.Path)
		}
	}
	for file, data := range restoreBytes {
		switch file.Part {
		case backup.PartDefaults:
			afterDefaults[file.Path] = data
		case backup.PartUser:
			afterUser[file.Path] = data
		}
	}

	afterApps := mergeTierApps(shippedApps, afterDefaults, teamFiles, afterUser)
	return lostDependencyRisks(beforeApps, afterApps)
}

func isAppConfigPath(path string) bool {
	slash := filepath.ToSlash(path)
	lower := strings.ToLower(slash)
	if !strings.HasSuffix(lower, ".yaml") && !strings.HasSuffix(lower, ".yml") {
		return false
	}
	return strings.HasPrefix(slash, "applications/") || strings.HasPrefix(slash, "environments/")
}

// undoAppFileDelta computes which application YAML files undoing op would
// remove or overwrite with older content from op.BackupID.
func (um *UndoManager) undoAppFileDelta(op *UndoOperation) (map[backup.File]bool, map[backup.File][]byte, bool) {
	if changesFiles(op.Operation) {
		hasAppChange := false
		for _, change := range op.Changes {
			if change.Part != backup.PartSettings && isAppConfigPath(change.Path) {
				hasAppChange = true
				break
			}
		}
		if !hasAppChange {
			return nil, nil, false
		}
		current, err := um.backupManager.Checksums(backup.EveryPart())
		if err != nil {
			return nil, nil, false
		}
		removeFiles := map[backup.File]bool{}
		wantedRestore := map[backup.File]bool{}
		for _, change := range op.Changes {
			if change.Part == backup.PartSettings || !isAppConfigPath(change.Path) {
				continue
			}
			nowSum := current[change.File]
			if nowSum == change.Before || nowSum != change.After {
				continue
			}
			if change.Before == "" {
				removeFiles[change.File] = true
			} else {
				wantedRestore[change.File] = true
			}
		}
		var restoreBytes map[backup.File][]byte
		if len(wantedRestore) > 0 {
			var err error
			restoreBytes, err = um.backupManager.ReadBackupFiles(op.BackupID, wantedRestore)
			if err != nil {
				return nil, nil, false
			}
		}
		return removeFiles, restoreBytes, true
	}

	// Non-changesFiles backup-restore operations restore PartUser as a whole.
	backupContents, err := um.backupManager.ReadBackupFiles(op.BackupID, nil)
	if err != nil {
		return nil, nil, false
	}
	restoreBytes := map[backup.File][]byte{}
	for file, data := range backupContents {
		if file.Part == backup.PartUser && isAppConfigPath(file.Path) {
			restoreBytes[file] = data
		}
	}
	removeFiles := map[backup.File]bool{}
	if userDir, err := um.backupManager.PartDir(backup.PartUser); err == nil {
		for path := range readAppFilesInDir(userDir) {
			key := backup.File{Part: backup.PartUser, Path: path}
			if _, inBackup := restoreBytes[key]; !inBackup {
				removeFiles[key] = true
			}
		}
	}
	return removeFiles, restoreBytes, true
}

func (um *UndoManager) readTierAppFiles() (defaults, team, user map[string][]byte) {
	userDir, userErr := um.backupManager.PartDir(backup.PartUser)
	if userErr == nil {
		user = readAppFilesInDir(userDir)
	}
	if defaultsDir, err := um.backupManager.PartDir(backup.PartDefaults); err == nil && defaultsDir != "" && (userErr != nil || defaultsDir != userDir) {
		defaults = readAppFilesInDir(defaultsDir)
	}
	teamDir := os.Getenv("DEVEX_TEAM_CONFIG_DIR")
	if teamDir == "" {
		teamDir = filepath.Join(um.baseDir, "team")
	}
	if teamDir != "" {
		team = readAppFilesInDir(teamDir)
	}
	return defaults, team, user
}

func readAppFilesInDir(dir string) map[string][]byte {
	files := map[string][]byte{}
	if dir == "" {
		return files
	}
	root := os.DirFS(dir)
	for _, sub := range []string{"applications", "environments"} {
		_ = fs.WalkDir(root, sub, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return nil
			}
			slash := filepath.ToSlash(path)
			if !isAppConfigPath(slash) {
				return nil
			}
			data, readErr := fs.ReadFile(root, slash)
			if readErr == nil {
				files[slash] = data
			}
			return nil
		})
	}
	return files
}

func cloneFileMap(in map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mergeTierApps(shipped []types.CrossPlatformApp, tiers ...map[string][]byte) []types.CrossPlatformApp {
	byName := make(map[string]types.CrossPlatformApp, len(shipped))
	for _, app := range shipped {
		if key := normalizeAppKey(app.Name); key != "" {
			byName[key] = app
		}
	}
	for _, files := range tiers {
		paths := make([]string, 0, len(files))
		for p := range files {
			paths = append(paths, p)
		}
		slices.Sort(paths)
		for _, p := range paths {
			var app types.CrossPlatformApp
			if err := yaml.Unmarshal(files[p], &app); err != nil {
				continue
			}
			if key := normalizeAppKey(app.Name); key != "" {
				byName[key] = app
			}
		}
	}
	apps := make([]types.CrossPlatformApp, 0, len(byName))
	for _, app := range byName {
		apps = append(apps, app)
	}
	slices.SortFunc(apps, func(a, b types.CrossPlatformApp) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return apps
}

type depProvider struct {
	appName string
	opt     types.InstallOption
}

type depIndex struct {
	appByName   map[string]types.CrossPlatformApp
	idProviders map[string][]depProvider
}

func buildDepIndex(apps []types.CrossPlatformApp) depIndex {
	idx := depIndex{
		appByName:   make(map[string]types.CrossPlatformApp, len(apps)),
		idProviders: make(map[string][]depProvider),
	}
	for _, app := range apps {
		if key := normalizeAppKey(app.Name); key != "" {
			idx.appByName[key] = app
		}
		for _, opt := range app.Install {
			if strings.TrimSpace(opt.Provider) == "" {
				continue
			}
			for _, id := range types.DependencyIdentifiers(opt) {
				if key := normalizeAppKey(id); key != "" {
					idx.idProviders[key] = append(idx.idProviders[key], depProvider{appName: app.Name, opt: opt})
				}
			}
		}
	}
	return idx
}

func (idx depIndex) resolves(selfName, dep string, depOpts []types.InstallOption) bool {
	key := normalizeAppKey(dep)
	if key == "" || key == normalizeAppKey(selfName) {
		return true
	}
	if target, ok := idx.appByName[key]; ok {
		if strings.EqualFold(target.Name, selfName) {
			return true
		}
		if len(depOpts) == 0 || len(target.Install) == 0 || optionsSharePlatform(depOpts, target.Install) {
			return true
		}
	}
	for _, provider := range idx.idProviders[key] {
		if strings.EqualFold(provider.appName, selfName) {
			continue
		}
		if len(depOpts) == 0 || optionsSharePlatform(depOpts, []types.InstallOption{provider.opt}) {
			return true
		}
	}
	return false
}

func lostDependencyRisks(beforeApps, afterApps []types.CrossPlatformApp) []string {
	beforeIdx := buildDepIndex(beforeApps)
	afterIdx := buildDepIndex(afterApps)

	var risks []string
	for _, app := range afterApps {
		seenLost := map[string]bool{}
		check := func(dep string, opts []types.InstallOption) {
			key := normalizeAppKey(dep)
			if key == "" || seenLost[key] {
				return
			}
			if beforeIdx.resolves(app.Name, dep, opts) && !afterIdx.resolves(app.Name, dep, opts) {
				seenLost[key] = true
				risks = append(risks, fmt.Sprintf("Application %s would lose its dependency %s", app.Name, strings.TrimSpace(dep)))
			}
		}
		for _, dep := range app.DependsOn {
			check(dep, app.Install)
		}
		for _, opt := range app.Install {
			optSlice := []types.InstallOption{opt}
			for _, dep := range opt.DependsOn {
				check(dep, optSlice)
			}
		}
	}
	return risks
}

func normalizeAppKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func optionsSharePlatform(a, b []types.InstallOption) bool {
	for _, optA := range a {
		for _, optB := range b {
			if platformListsOverlap(optA.Platforms, optB.Platforms) {
				return true
			}
		}
	}
	return false
}

func platformListsOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	for _, pa := range a {
		for _, pb := range b {
			if platformsCompatible(pa, pb) {
				return true
			}
		}
	}
	return false
}

func platformsCompatible(a, b string) bool {
	na := normalizePlatformName(a)
	nb := normalizePlatformName(b)
	if na == nb {
		return true
	}
	return (na == "linux" && isLinuxDistro(nb)) || (nb == "linux" && isLinuxDistro(na))
}

func normalizePlatformName(p string) string {
	n := strings.ToLower(strings.TrimSpace(p))
	if n == "darwin" {
		return "macos"
	}
	return n
}

func isLinuxDistro(p string) bool {
	switch p {
	case "ubuntu", "debian", "fedora", "rhel", "centos", "rocky", "almalinux", "arch", "manjaro", "opensuse", "opensuse-tumbleweed", "opensuse-leap", "suse", "alpine", "mint", "pop", "elementary":
		return true
	default:
		return false
	}
}
