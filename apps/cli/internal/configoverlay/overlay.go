// Package configoverlay holds shipped configuration files that a preview has
// refreshed in memory only, so configuration readers see what the next
// write-capable command will put on disk.
package configoverlay

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// File describes a single pending shipped configuration file staged in memory
// for preview and read-only commands.
type File struct {
	// Content is the embedded shipped file content.
	Content []byte
	// Info is the embedded file metadata returned by Stat while a new file is
	// absent on disk. New files must set it.
	Info fs.FileInfo
	// ReplacesHash is the hex-encoded SHA-256 digest of the on-disk content
	// this entry replaces. An empty string marks a newly shipped file that
	// applies only while the path is absent on disk.
	ReplacesHash string
}

var (
	mu     sync.RWMutex
	active map[string]File
)

// Set installs the process-wide in-memory overlay keyed by cleaned absolute
// path. Passing nil or an empty map clears the overlay.
func Set(files map[string]File) {
	mu.Lock()
	defer mu.Unlock()
	if len(files) == 0 {
		active = nil
		return
	}
	next := make(map[string]File, len(files))
	for path, file := range files {
		key := normalizePath(path)
		if key == "" {
			continue
		}
		next[key] = File{
			Content:      bytes.Clone(file.Content),
			Info:         file.Info,
			ReplacesHash: file.ReplacesHash,
		}
	}
	active = next
}

// ReadFile reads path from disk and substitutes the staged shipped content when
// the overlay entry still applies:
//   - for a replaced file (ReplacesHash != ""), when the disk bytes still hash
//     to ReplacesHash;
//   - for a new file (ReplacesHash == ""), when the disk read fails with
//     os.ErrNotExist.
//
// In all other cases (including when no entry is active), ReadFile returns the
// on-disk result.
func ReadFile(path string) ([]byte, error) {
	entry, ok := lookup(path)
	if !ok {
		return os.ReadFile(path)
	}
	data, err := os.ReadFile(path)
	if entry.ReplacesHash == "" {
		if errors.Is(err, os.ErrNotExist) {
			return bytes.Clone(entry.Content), nil
		}
		return data, err
	}
	if err == nil && sha256Hex(data) == entry.ReplacesHash {
		return bytes.Clone(entry.Content), nil
	}
	return data, err
}

// Stat returns os.Stat(path), falling back to the overlay entry's FileInfo for
// a newly shipped file that is absent on disk.
func Stat(path string) (fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err == nil || !errors.Is(err, os.ErrNotExist) {
		return info, err
	}
	entry, ok := lookup(path)
	if !ok || entry.ReplacesHash != "" {
		return nil, err
	}
	return entry.Info, nil
}

// Added returns the sorted, slash-separated paths relative to dir of newly
// shipped overlay entries beneath dir that are currently absent on disk.
func Added(dir string) []string {
	base := normalizePath(dir)
	if base == "" {
		return nil
	}

	mu.RLock()
	if len(active) == 0 {
		mu.RUnlock()
		return nil
	}
	candidates := make([]string, 0, len(active))
	for path, entry := range active {
		if entry.ReplacesHash == "" {
			candidates = append(candidates, path)
		}
	}
	mu.RUnlock()

	var added []string
	for _, path := range candidates {
		rel, err := filepath.Rel(base, path)
		if err != nil || rel == "" || rel == "." || rel == ".." || filepath.IsAbs(rel) {
			continue
		}
		if strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		added = append(added, filepath.ToSlash(rel))
	}
	slices.Sort(added)
	return added
}

func lookup(path string) (File, bool) {
	mu.RLock()
	if len(active) == 0 {
		mu.RUnlock()
		return File{}, false
	}
	entry, ok := active[normalizePath(path)]
	mu.RUnlock()
	return entry, ok
}

func normalizePath(path string) string {
	if path == "" {
		return ""
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return filepath.Clean(path)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
