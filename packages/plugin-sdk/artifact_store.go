package sdk

import (
	"context"
	"crypto"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ArtifactFetchOptions carries the CLI's --offline and --no-cache choices for
// one artifact download.
type ArtifactFetchOptions struct {
	Offline bool
	NoCache bool
}

// FetchOptionsFrom reads --offline and --no-cache from a request's options.
func FetchOptionsFrom(cc *CommandContext) ArtifactFetchOptions {
	if cc == nil {
		return ArtifactFetchOptions{}
	}
	return ArtifactFetchOptions{Offline: cc.Options.Offline, NoCache: cc.Options.NoCache}
}

// ArtifactDownloader downloads source into the existing file destination.
type ArtifactDownloader func(ctx context.Context, source, destination string) error

var errChecksumOffline = errors.New("the checksum file in checksum_url cannot be fetched offline; retry online")

var sha256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// A plugin command running as root (a system-scope install or upgrade) keeps
// its artifacts and pins in root-owned system directories. It never writes
// into the invoking user's home, whose directories that user controls.
const (
	systemArtifactCacheDir = "/var/cache/devex/artifacts"
	systemArtifactStateDir = "/var/lib/devex/artifacts"
)

// runningAsRoot reports whether this process is root on Unix.
var runningAsRoot = func() bool { return os.Geteuid() == 0 }

// artifactCacheDir is where verified artifacts pinned by SHA256 are kept, one
// file per digest. Tests point it at a temporary directory.
var artifactCacheDir = func() (string, error) {
	if runningAsRoot() {
		return systemArtifactCacheDir, nil
	}
	paths, err := ResolvePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.Cache, "artifacts"), nil
}

// artifactStateDir is where providers record the artifact pin each item was
// installed from.
var artifactStateDir = func() (string, error) {
	if runningAsRoot() {
		return systemArtifactStateDir, nil
	}
	paths, err := ResolvePaths()
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.State, "artifacts"), nil
}

// SetArtifactDirsForTesting points the artifact cache and pin records at dirs
// and returns a function that restores the defaults.
func SetArtifactDirsForTesting(cacheDir, stateDir string) func() {
	oldCache, oldState := artifactCacheDir, artifactStateDir
	artifactCacheDir = func() (string, error) { return cacheDir, nil }
	artifactStateDir = func() (string, error) { return stateDir, nil }
	return func() { artifactCacheDir, artifactStateDir = oldCache, oldState }
}

func pinnedDigest(verification ArtifactVerification) string {
	digest := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(verification.SHA256)), "sha256:")
	if sha256Pattern.MatchString(digest) {
		return digest
	}
	return ""
}

// ArtifactAvailableOffline verifies a cached pin without downloading anything
// or evicting a damaged file during a preview.
func ArtifactAvailableOffline(ctx context.Context, verification ArtifactVerification) bool {
	digest := pinnedDigest(verification)
	if digest == "" || verification.ChecksumURL != "" || verification.SignatureURL != "" {
		return false
	}
	dir, err := artifactCacheDir()
	if err != nil {
		return false
	}
	path := filepath.Join(dir, digest)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return false
	}
	result, err := VerifyArtifact(ctx, path, verification)
	return err == nil && result.ChecksumVerified
}

// FetchArtifact puts the artifact at source into destination (an existing
// file the caller owns) and verifies that exact file. A configured or published
// SHA256 identifies a cache entry to check before downloading and to populate
// after verification. Offline installs need a configured SHA256 and a cache hit.
// A checksum file is fetched before the artifact, and lists it under the file
// name in source.
func FetchArtifact(ctx context.Context, source, destination string, verification ArtifactVerification, options ArtifactFetchOptions, download ArtifactDownloader) (VerificationResult, error) {
	return FetchCheckedArtifact(ctx, source, destination, verification, options, download, func(VerificationResult) error { return nil })
}

// FetchCheckedArtifact also requires a platform check of destination after the
// SDK checks, including on cache hits. Only publish a new file after both pass.
func FetchCheckedArtifact(ctx context.Context, source, destination string, verification ArtifactVerification, options ArtifactFetchOptions, download ArtifactDownloader, check func(VerificationResult) error) (VerificationResult, error) {
	if err := ctx.Err(); err != nil {
		return VerificationResult{}, err
	}
	if options.Offline && options.NoCache {
		return VerificationResult{}, fmt.Errorf("--offline and --no-cache cannot be combined for artifact installation")
	}
	// Signature checks fetch the signature, so they cannot run offline.
	if options.Offline && verification.SignatureURL != "" {
		return VerificationResult{}, fmt.Errorf("offline signature verification is unavailable; retry online")
	}
	if options.Offline && verification.ChecksumURL != "" {
		return VerificationResult{}, errChecksumOffline
	}
	published, err := resolveChecksum(ctx, artifactName(source), verification)
	if err != nil {
		return VerificationResult{}, fmt.Errorf("download integrity verification failed: %w", err)
	}
	digest := pinnedDigest(verification)
	if published != nil && published.hash == crypto.SHA256 {
		digest = hex.EncodeToString(published.sum)
	}
	var cached string
	if digest != "" && !options.NoCache {
		if dir, err := artifactCacheDir(); err == nil {
			cached = filepath.Join(dir, digest)
			if _, statErr := os.Stat(cached); statErr == nil {
				// Verify the private copy the caller consumes, not the cache file.
				if err := CopyCachedArtifact(ctx, cached, destination); err == nil {
					if result, err := verifyArtifact(ctx, destination, verification, published); err == nil {
						return result, check(result)
					}
				}
				// A failed signature or checksum file says nothing about the cache.
				if pinned, err := sha256Checksum(digest); err != nil || pinned.matches(cached) != nil {
					_ = os.Remove(cached)
				}
			}
		}
	}
	if options.Offline {
		if digest == "" {
			return VerificationResult{}, fmt.Errorf("offline installation of %s needs an artifact pinned by SHA256", ShownURL(source))
		}
		return VerificationResult{}, fmt.Errorf("offline artifact cache miss for %s: install it once online first", ShownURL(source))
	}
	const maxSignatureAttempts = 2
	var result VerificationResult
	for attempt := 1; attempt <= maxSignatureAttempts; attempt++ {
		if attempt > 1 {
			if err := ctx.Err(); err != nil {
				return VerificationResult{}, err
			}
			fmt.Fprintf(os.Stderr, "The signature does not match %s. Downloading both once more, in case a new release was just published.\n", artifactName(source))
		}
		if attempt > 1 && verification.ChecksumURL != "" {
			published, err = resolveChecksum(ctx, artifactName(source), verification)
			if err != nil {
				return VerificationResult{}, fmt.Errorf("download integrity verification failed: %w", err)
			}
			if !options.NoCache && published != nil && published.hash == crypto.SHA256 {
				if dir, dirErr := artifactCacheDir(); dirErr == nil {
					cached = filepath.Join(dir, hex.EncodeToString(published.sum))
				}
			}
		}
		if err = download(ctx, source, destination); err != nil {
			return VerificationResult{}, err
		}
		result, err = verifyArtifact(ctx, destination, verification, published)
		if err == nil || !errors.Is(err, ErrSignatureMismatch) || verification.SignatureURL == "" {
			break
		}
	}
	if err != nil {
		return result, fmt.Errorf("download integrity verification failed: %w", err)
	}
	if err := check(result); err != nil {
		return result, err
	}
	if cached != "" && result.ChecksumVerified {
		storeCachedArtifact(destination, cached)
	}
	return result, nil
}

// storeCachedArtifact copies a verified artifact into the cache. A failure only
// costs a later download, so it is not reported.
func storeCachedArtifact(source, cached string) {
	if err := os.MkdirAll(filepath.Dir(cached), 0o750); err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(cached), ".artifact-*")
	if err != nil {
		return
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	input, err := os.Open(source)
	if err != nil {
		_ = tmp.Close()
		return
	}
	_, copyErr := io.Copy(tmp, input)
	_ = input.Close()
	if closeErr := tmp.Close(); copyErr != nil || closeErr != nil {
		return
	}
	_ = os.Rename(tmp.Name(), cached)
}

// KeepArtifact stores source in the artifact cache under digest, its SHA256.
// FetchArtifact then serves those exact bytes to a caller that asks for the
// digest, for example to go back to them after a failed upgrade. A failure only
// costs that later use, so it is not reported.
func KeepArtifact(source, digest string) {
	if !sha256Pattern.MatchString(digest) {
		return
	}
	if dir, err := artifactCacheDir(); err == nil {
		storeCachedArtifact(source, filepath.Join(dir, digest))
	}
}

// DropArtifact removes the artifact with this SHA256 digest from the cache.
func DropArtifact(digest string) {
	if !sha256Pattern.MatchString(digest) {
		return
	}
	if dir, err := artifactCacheDir(); err == nil {
		_ = os.Remove(filepath.Join(dir, digest))
	}
}

// ArtifactPin identifies the artifact an item was installed from.
type ArtifactPin struct {
	URL          string `json:"url"`
	SHA256       string `json:"sha256,omitempty"`
	SignatureURL string `json:"signature_url,omitempty"`
	// Checksum is the digest that the checksum file in checksum_url listed. It
	// changes when a URL that serves the latest release gets a new one. A
	// configured SHA256 already fixes the artifact, so it is then empty.
	Checksum string `json:"checksum,omitempty"`
	// Version is the release the artifact installed, in a record of a provider that
	// can read it. It doesn't tell one artifact from another.
	Version string `json:"version,omitempty"`
}

// PinOf returns the pin a catalog item declares.
func PinOf(source string, verification ArtifactVerification) ArtifactPin {
	return ArtifactPin{URL: source, SHA256: pinnedDigest(verification), SignatureURL: verification.SignatureURL}
}

// InstalledPin is PinOf for an artifact that FetchArtifact verified.
func InstalledPin(source string, verification ArtifactVerification, verified VerificationResult) ArtifactPin {
	pin := PinOf(source, verification)
	if verification.ChecksumURL != "" && pin.SHA256 == "" {
		pin.Checksum = verified.Checksum
	}
	return pin
}

// LatestPin is PinOf for an upgrade: it fetches the checksum file, so the pin
// tells whether source serves another artifact now, without a download of it.
func LatestPin(ctx context.Context, source string, verification ArtifactVerification, options ArtifactFetchOptions) (ArtifactPin, error) {
	pin := PinOf(source, verification)
	if verification.ChecksumURL == "" || pin.SHA256 != "" {
		return pin, nil
	}
	if options.Offline {
		return pin, errChecksumOffline
	}
	published, err := resolveChecksum(ctx, artifactName(source), verification)
	if err != nil {
		return pin, fmt.Errorf("download integrity verification failed: %w", err)
	}
	pin.Checksum = published.String()
	return pin, nil
}

// IsPinned reports whether the pin fixes the artifact's content.
func (p ArtifactPin) IsPinned() bool {
	return p.SHA256 != "" || p.SignatureURL != "" || p.Checksum != ""
}

// installs reports whether the artifact recorded as p is the one catalog names.
func (p ArtifactPin) installs(catalog ArtifactPin) bool {
	if p.Checksum != "" && catalog.SHA256 == "" {
		// A provider can record the file's own digest beside the checksum.
		p.SHA256 = ""
	}
	if catalog.Checksum == "" {
		p.Checksum = ""
	}
	p.Version, catalog.Version = "", ""
	return p == catalog
}

var unsafePinName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func pinRecordPath(plugin, item string) (string, error) {
	dir, err := artifactStateDir()
	if err != nil {
		return "", err
	}
	name := unsafePinName.ReplaceAllString(item, "_")
	if name == "" || name == "." || name == ".." {
		return "", fmt.Errorf("invalid item id %q for an artifact pin", item)
	}
	return filepath.Join(dir, unsafePinName.ReplaceAllString(plugin, "_"), name+".json"), nil
}

// RecordArtifactPin stores the pin an item was installed from, so upgrade can
// tell when the catalog moves it to a new artifact.
func RecordArtifactPin(plugin, item string, pin ArtifactPin) error {
	path, err := pinRecordPath(plugin, item)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	data, err := json.Marshal(pin)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// InstalledArtifactPin returns the pin recorded for an item. ok is false when
// none was recorded.
func InstalledArtifactPin(plugin, item string) (pin ArtifactPin, ok bool, err error) {
	path, err := pinRecordPath(plugin, item)
	if err != nil {
		return ArtifactPin{}, false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return ArtifactPin{}, false, nil
	}
	if err != nil {
		return ArtifactPin{}, false, err
	}
	if err := json.Unmarshal(data, &pin); err != nil {
		return ArtifactPin{}, false, fmt.Errorf("artifact pin record %s is corrupt: %w", path, err)
	}
	return pin, true, nil
}

// ForgetArtifactPin removes an item's pin record after it is uninstalled.
func ForgetArtifactPin(plugin, item string) error {
	path, err := pinRecordPath(plugin, item)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// UpgradeDecision says what upgrade does for a pinned-artifact item.
type UpgradeDecision int

const (
	// UpgradeSkip leaves the item alone: it is installed from the catalog pin.
	UpgradeSkip UpgradeDecision = iota
	// UpgradeReinstall installs the catalog pin over the existing install.
	UpgradeReinstall
	// UpgradeNotInstalled means the item is not installed, so there is nothing to upgrade.
	UpgradeNotInstalled
)

// DecideArtifactUpgrade compares the catalog pin with the recorded one. An
// installed item with no record (installed before pins were recorded, or by
// hand) is reinstalled once so its pin is known.
func DecideArtifactUpgrade(plugin, item string, catalog ArtifactPin, installed bool) (UpgradeDecision, error) {
	recorded, ok, err := InstalledArtifactPin(plugin, item)
	if err != nil {
		return UpgradeSkip, err
	}
	if !installed {
		return UpgradeNotInstalled, nil
	}
	if ok && recorded.installs(catalog) {
		return UpgradeSkip, nil
	}
	return UpgradeReinstall, nil
}
