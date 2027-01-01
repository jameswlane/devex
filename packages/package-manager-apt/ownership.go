package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const ownershipStateVersion = 1

type ownedFile struct {
	Owners      []string `json:"owners"`
	SHA256      string   `json:"sha256"`
	Fingerprint string   `json:"fingerprint,omitempty"`
}

type ownershipState struct {
	Version int                   `json:"version"`
	Files   map[string]*ownedFile `json:"files"`

	// plan is set in a dry run: files are then only recorded there, never
	// written or removed, and the state itself is never saved.
	plan *filePlan

	// localKeys holds the key from the configuration that a source got in this
	// request.
	localKeys map[string][]byte
}

func newOwnershipState() *ownershipState {
	return &ownershipState{
		Version: ownershipStateVersion,
		Files:   make(map[string]*ownedFile),
	}
}

func normalizeOwner(itemID string) string {
	return strings.ToLower(strings.TrimSpace(itemID))
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *ownershipState) isOwned(path string) bool {
	if s == nil {
		return false
	}
	entry, ok := s.Files[filepath.Clean(path)]
	return ok && entry != nil && len(entry.Owners) > 0
}

func (s *ownershipState) entryFor(path string) *ownedFile {
	if s == nil {
		return nil
	}
	return s.Files[filepath.Clean(path)]
}

// otherOwners returns every recorded owner of path other than owner.
func (s *ownershipState) otherOwners(path, owner string) []string {
	entry := s.entryFor(path)
	if entry == nil || len(entry.Owners) == 0 {
		return nil
	}
	normOwner := normalizeOwner(owner)
	var others []string
	for _, existing := range entry.Owners {
		if existing != normOwner {
			others = append(others, existing)
		}
	}
	return others
}

// hasOwner inspects path without modifying ownership state, reporting whether
// owner is recorded, how many owners would remain if owner were dropped, and
// the stored entry.
func (s *ownershipState) hasOwner(path, owner string) (isOwner bool, remainingIfDropped int, entry *ownedFile) {
	entry = s.entryFor(path)
	if entry == nil || len(entry.Owners) == 0 {
		return false, 0, nil
	}
	normOwner := normalizeOwner(owner)
	if !slices.Contains(entry.Owners, normOwner) {
		return false, len(entry.Owners), entry
	}
	return true, len(entry.Owners) - 1, entry
}

func (s *ownershipState) record(path, owner, digest string) bool {
	return s.recordWithFingerprint(path, owner, digest, "")
}

func (s *ownershipState) recordWithFingerprint(path, owner, digest, fingerprint string) bool {
	cleaned := filepath.Clean(path)
	normOwner := normalizeOwner(owner)
	if normOwner == "" {
		return false
	}
	if s.Files == nil {
		s.Files = make(map[string]*ownedFile)
	}
	changed := false
	entry := s.Files[cleaned]
	if entry == nil {
		entry = &ownedFile{SHA256: digest, Fingerprint: fingerprint}
		s.Files[cleaned] = entry
		changed = true
	}
	if digest != "" && entry.SHA256 != digest {
		entry.SHA256 = digest
		changed = true
	}
	if fingerprint != "" && entry.Fingerprint != fingerprint {
		entry.Fingerprint = fingerprint
		changed = true
	}
	if !slices.Contains(entry.Owners, normOwner) {
		entry.Owners = append(entry.Owners, normOwner)
		sort.Strings(entry.Owners)
		changed = true
	}
	return changed
}

// dropOwner removes owner from path's owner set. It reports whether owner was
// present, how many owners remain, and the stored entry (for hash verification).
func (s *ownershipState) dropOwner(path, owner string) (wasOwner bool, remaining int, entry *ownedFile) {
	if s == nil {
		return false, 0, nil
	}
	cleaned := filepath.Clean(path)
	normOwner := normalizeOwner(owner)
	entry = s.Files[cleaned]
	if entry == nil || len(entry.Owners) == 0 {
		return false, 0, nil
	}
	idx := slices.Index(entry.Owners, normOwner)
	if idx < 0 {
		return false, len(entry.Owners), entry
	}
	entry.Owners = slices.Delete(entry.Owners, idx, idx+1)
	if len(entry.Owners) == 0 {
		delete(s.Files, cleaned)
		return true, 0, entry
	}
	return true, len(entry.Owners), entry
}

func (a *APTInstaller) resolveOwnershipPath() (string, error) {
	if strings.TrimSpace(a.ownershipPath) != "" {
		return filepath.Clean(a.ownershipPath), nil
	}
	paths, err := sdk.ResolvePaths()
	if err != nil {
		return "", fmt.Errorf("resolve ownership state path: %w", err)
	}
	return filepath.Join(paths.Data, "package-manager-apt", "ownership.json"), nil
}

// lockOwnership acquires an exclusive flock on a sibling .lock file so
// concurrent devex runs serialize read -> mutate -> save of ownership.json.
func (a *APTInstaller) lockOwnership() (func(), error) {
	path, err := a.resolveOwnershipPath()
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

func (a *APTInstaller) loadOwnership() (*ownershipState, error) {
	path, err := a.resolveOwnershipPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return newOwnershipState(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read ownership state %s: %w", path, err)
	}
	if len(bytesTrimSpace(data)) == 0 {
		return newOwnershipState(), nil
	}
	var st ownershipState
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("decode ownership state %s: %w", path, err)
	}
	if st.Files == nil {
		st.Files = make(map[string]*ownedFile)
	}
	st.Version = ownershipStateVersion
	return &st, nil
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func (a *APTInstaller) saveOwnership(st *ownershipState) error {
	path, err := a.resolveOwnershipPath()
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
