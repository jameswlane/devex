package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	psModuleStateVersion = 1
	psStatePending       = "pending"
	psStateInstalled     = "installed"
)

type psModuleRecord struct {
	Edition string `json:"edition"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Status  string `json:"status"`
}

type psModuleState struct {
	Version int              `json:"version"`
	Modules []psModuleRecord `json:"modules"`
}

func psModuleStatePath() (string, error) {
	paths, err := sdk.ResolvePaths()
	if err != nil {
		return "", fmt.Errorf("resolve DevEx state directory: %w", err)
	}
	return filepath.Join(paths.State, "tool-shell", "powershell-modules.json"), nil
}

func loadPSModuleState() (*psModuleState, error) {
	path, err := psModuleStatePath()
	if err != nil {
		return nil, err
	}
	data, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
	if errors.Is(err, os.ErrNotExist) {
		return &psModuleState{Version: psModuleStateVersion}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read PowerShell module state %s: %w", path, err)
	}
	var st psModuleState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("PowerShell module state %s is corrupt: %w", path, err)
	}
	if st.Version != psModuleStateVersion {
		return nil, fmt.Errorf("PowerShell module state %s has unsupported version %d", path, st.Version)
	}
	for i, rec := range st.Modules {
		if err := validatePSModuleRecord(rec); err != nil {
			return nil, fmt.Errorf("PowerShell module state %s entry %d is invalid: %w", path, i, err)
		}
	}
	return &st, nil
}

func validatePSModuleRecord(rec psModuleRecord) error {
	if rec.Edition != psEditionCoreKey && rec.Edition != psEditionDesktopKey {
		return fmt.Errorf("unknown edition %q", rec.Edition)
	}
	if err := validatePSModuleName(rec.Name); err != nil {
		return err
	}
	if err := validatePSVersion(rec.Version); err != nil {
		return err
	}
	if rec.Status != psStatePending && rec.Status != psStateInstalled {
		return fmt.Errorf("unknown status %q", rec.Status)
	}
	return nil
}

func savePSModuleState(st *psModuleState) error {
	path, err := psModuleStatePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create PowerShell module state directory: %w", err)
	}
	st.Version = psModuleStateVersion
	if st.Modules == nil {
		st.Modules = []psModuleRecord{}
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode PowerShell module state: %w", err)
	}
	data = append(data, '\n')
	return writeAtomicStateFile(path, data)
}

func writeAtomicStateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ps-modules-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary state file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return fmt.Errorf("write PowerShell module state: %w", err)
	}
	if closeErr != nil {
		return fmt.Errorf("close PowerShell module state: %w", closeErr)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("save PowerShell module state %s: %w", path, err)
	}
	return nil
}

func (s *psModuleState) findIndex(edition, name, version string) int {
	for i, rec := range s.Modules {
		if rec.Edition == edition && strings.EqualFold(rec.Name, name) && samePSVersion(rec.Version, version) {
			return i
		}
	}
	return -1
}

func (s *psModuleState) set(rec psModuleRecord) {
	if i := s.findIndex(rec.Edition, rec.Name, rec.Version); i >= 0 {
		s.Modules[i] = rec
		return
	}
	s.Modules = append(s.Modules, rec)
}

func (s *psModuleState) remove(edition, name, version string) bool {
	i := s.findIndex(edition, name, version)
	if i < 0 {
		return false
	}
	s.Modules = append(s.Modules[:i], s.Modules[i+1:]...)
	return true
}

func (s *psModuleState) ownedForEdition(edition string) []psModuleRecord {
	var out []psModuleRecord
	for _, rec := range s.Modules {
		if rec.Edition == edition {
			out = append(out, rec)
		}
	}
	return out
}

func (s *psModuleState) ownedByName(edition, name string) []psModuleRecord {
	var out []psModuleRecord
	for _, rec := range s.Modules {
		if rec.Edition == edition && strings.EqualFold(rec.Name, name) {
			out = append(out, rec)
		}
	}
	return out
}

// settlePending forgets the installs that an earlier run left unfinished. It
// returns those whose module is there: the user may have installed it since, so
// DevEx must not claim it, and must not remove it later.
func (s *psModuleState) settlePending(edition, userRoot string, local []psLocalModule) (changed bool, unclaimed []psModuleRecord) {
	s.Modules = slices.DeleteFunc(s.Modules, func(rec psModuleRecord) bool {
		if rec.Edition != edition || rec.Status != psStatePending {
			return false
		}
		changed = true
		if hasCurrentUserModule(local, userRoot, rec.Name, rec.Version) {
			unclaimed = append(unclaimed, rec)
		}
		return true
	})
	return changed, unclaimed
}
