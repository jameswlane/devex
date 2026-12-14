package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const tapOwnershipVersion = 1

type ownedTap struct {
	URL    string `json:"url,omitempty"`
	Remote string `json:"remote,omitempty"`
}

type tapOwnershipState struct {
	Version int                  `json:"version"`
	Taps    map[string]*ownedTap `json:"taps"`
}

func newTapOwnershipState() *tapOwnershipState {
	return &tapOwnershipState{
		Version: tapOwnershipVersion,
		Taps:    make(map[string]*ownedTap),
	}
}

// An interrupted tap can leave just the intent. In that case only the
// requested URL (or Homebrew's default for the tap) authorizes cleanup.
func (t *ownedTap) expectedRemote(name string) string {
	if t.Remote != "" {
		return t.Remote
	}
	if t.URL != "" {
		return t.URL
	}
	user, repo, _ := strings.Cut(name, "/")
	return "https://github.com/" + user + "/homebrew-" + repo
}

func (p *BrewPlugin) resolveOwnershipPath() (string, error) {
	if strings.TrimSpace(p.ownershipPath) != "" {
		return filepath.Clean(p.ownershipPath), nil
	}
	paths, err := sdk.ResolvePaths()
	if err != nil {
		return "", fmt.Errorf("resolve brew ownership state path: %w", err)
	}
	return filepath.Join(paths.Data, "package-manager-brew", "ownership.json"), nil
}

// lockOwnership acquires an exclusive flock on a sibling .lock file so
// concurrent devex runs serialize read -> mutate -> save of ownership.json.
func (p *BrewPlugin) lockOwnership() (func(), error) {
	path, err := p.resolveOwnershipPath()
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create ownership lock directory %s: %w", dir, err)
	}
	lockPath := path + ".lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open ownership lock %s: %w", lockPath, err)
	}
	if err := lockFileExclusive(lockFile); err != nil {
		_ = lockFile.Close()
		return nil, fmt.Errorf("acquire ownership lock %s: %w", lockPath, err)
	}
	return func() {
		unlockFile(lockFile)
		_ = lockFile.Close()
	}, nil
}

func (p *BrewPlugin) loadOwnership() (*tapOwnershipState, error) {
	path, err := p.resolveOwnershipPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return newTapOwnershipState(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ownership state %s: %w", path, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return newTapOwnershipState(), nil
	}
	var st tapOwnershipState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("decode ownership state %s: %w", path, err)
	}
	if st.Taps == nil {
		st.Taps = make(map[string]*ownedTap)
	}
	st.Version = tapOwnershipVersion
	return &st, nil
}

func (p *BrewPlugin) saveOwnership(st *tapOwnershipState) error {
	path, err := p.resolveOwnershipPath()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	name := filepath.Base(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create ownership state directory %s: %w", dir, err)
	}
	before, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat ownership state directory %s: %w", dir, err)
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlinked ownership directory %s", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open ownership directory %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()

	if info, statErr := root.Lstat(name); statErr == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular ownership state file %s", path)
	} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return fmt.Errorf("lstat ownership state %s: %w", path, statErr)
	}

	payload, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("encode ownership state: %w", err)
	}
	payload = append(payload, '\n')

	tmp, err := createExclusiveTemp(root, ".ownership-")
	if err != nil {
		return fmt.Errorf("create temporary ownership file: %w", err)
	}
	tmpName := filepath.Base(tmp.Name())
	defer func() {
		_ = tmp.Close()
		_ = root.Remove(tmpName)
	}()

	if _, err := tmp.Write(payload); err != nil {
		return fmt.Errorf("write temporary ownership file: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		return fmt.Errorf("chmod temporary ownership file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temporary ownership file: %w", err)
	}
	if err := root.Rename(tmpName, name); err != nil {
		return fmt.Errorf("publish ownership state %s: %w", path, err)
	}
	return nil
}

func createExclusiveTemp(root *os.Root, prefix string) (*os.File, error) {
	for range 10 {
		var buf [16]byte
		if _, err := rand.Read(buf[:]); err != nil {
			return nil, err
		}
		name := prefix + hex.EncodeToString(buf[:])
		file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return file, err
	}
	return nil, fmt.Errorf("cannot allocate exclusive ownership temp file")
}
