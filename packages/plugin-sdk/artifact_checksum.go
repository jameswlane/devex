package sdk

import (
	"bytes"
	"context"
	"crypto"
	_ "crypto/sha256" // registers crypto.SHA256
	_ "crypto/sha512" // registers crypto.SHA512
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"
)

// maxChecksumFile bounds a checksum file. A list of every file in a large
// release is well below it.
const maxChecksumFile = 1 << 20

// artifactChecksum is the digest an artifact must have.
type artifactChecksum struct {
	hash crypto.Hash
	sum  []byte
	// source is the checksum file it came from, or "" for a configured digest.
	source string
}

// String names the digest the same way for every format it came in.
func (c artifactChecksum) String() string {
	return strings.ToLower(strings.ReplaceAll(c.hash.String(), "-", "")) + ":" + hex.EncodeToString(c.sum)
}

// matches checks the file at path against the digest.
func (c artifactChecksum) matches(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	hash := c.hash.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	switch {
	case bytes.Equal(hash.Sum(nil), c.sum):
		return nil
	case c.source != "":
		return fmt.Errorf("artifact checksum mismatch with checksum file %s", c.source)
	default:
		return fmt.Errorf("artifact checksum mismatch")
	}
}

func sha256Checksum(digest string) (artifactChecksum, error) {
	sum, err := hex.DecodeString(digest)
	if err != nil || len(sum) != crypto.SHA256.Size() {
		return artifactChecksum{}, fmt.Errorf("invalid SHA256 digest")
	}
	return artifactChecksum{hash: crypto.SHA256, sum: sum}, nil
}

// sha512Checksum decodes the base64 form electron-builder writes.
func sha512Checksum(digest string) (artifactChecksum, error) {
	sum, err := base64.StdEncoding.DecodeString(digest)
	if err != nil || len(sum) != crypto.SHA512.Size() {
		return artifactChecksum{}, fmt.Errorf("invalid SHA512 digest")
	}
	return artifactChecksum{hash: crypto.SHA512, sum: sum}, nil
}

// resolveChecksum fetches the checksum that metadata.ChecksumURL publishes for
// the artifact called name. It returns nil when metadata has no checksum_url.
func resolveChecksum(ctx context.Context, name string, metadata ArtifactVerification) (*artifactChecksum, error) {
	if metadata.ChecksumURL == "" {
		return nil, nil
	}
	source, err := parseChecksumURL(metadata.ChecksumURL)
	if err != nil {
		return nil, err
	}
	shown := shownURL(source)
	data, err := fetchChecksumFile(ctx, source)
	if err != nil {
		return nil, err
	}
	find, decode := sumsEntries, sha256Checksum
	switch strings.ToLower(path.Ext(source.Path)) {
	case ".yml", ".yaml":
		find, decode = updateInfoEntries, sha512Checksum
	}
	entries, err := find(data, name)
	if err != nil {
		return nil, fmt.Errorf("checksum file %s: %w", shown, err)
	}
	switch len(entries) {
	case 0:
		return nil, fmt.Errorf("checksum file %s has no entry for %q", shown, name)
	case 1:
	default:
		return nil, fmt.Errorf("checksum file %s has %d entries for %q", shown, len(entries), name)
	}
	checksum, err := decode(entries[0])
	if err != nil {
		return nil, fmt.Errorf("checksum file %s: %w for %q", shown, err, name)
	}
	if pinned := pinnedDigest(metadata); pinned != "" && checksum.hash == crypto.SHA256 && pinned != hex.EncodeToString(checksum.sum) {
		return nil, fmt.Errorf("artifact checksum mismatch: checksum file %s does not list the configured sha256 for %q", shown, name)
	}
	checksum.source = shown
	return &checksum, nil
}

// ShownOperand hides URL credentials and query parameters while preserving
// non-URL package names, version relations and local paths.
func ShownOperand(value string) string {
	if strings.Contains(value, "://") {
		return ShownURL(value)
	}
	return value
}

// ShownURL returns address without its user, query and fragment, which can carry
// credentials.
func ShownURL(address string) string {
	parsed, err := url.Parse(address)
	if err != nil {
		return "an invalid address"
	}
	return shownURL(parsed)
}

func shownURL(address *url.URL) string {
	return (&url.URL{Scheme: address.Scheme, Host: address.Host, Path: address.Path, RawPath: address.RawPath}).String()
}

// withoutURL drops the address that net/url and net/http put in their errors.
func withoutURL(err error) error {
	if detail, ok := errors.AsType[*url.Error](err); ok {
		return detail.Err
	}
	return err
}

// artifactName is the file name a checksum file lists source under.
func artifactName(source string) string {
	parsed, err := url.Parse(source)
	if err != nil {
		return ""
	}
	return path.Base(parsed.Path)
}

func parseChecksumURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid checksum_url: %w", withoutURL(err))
	}
	return parsed, checkChecksumURL(parsed)
}

// checkChecksumURL applies to the configured address and to every redirect.
func checkChecksumURL(address *url.URL) error {
	if address.Scheme != "https" {
		return fmt.Errorf("checksum file %s must use https", shownURL(address))
	}
	host := strings.ToLower(strings.TrimSuffix(address.Hostname(), "."))
	if host == "" {
		return fmt.Errorf("checksum file %s has no host", shownURL(address))
	}
	ip, _ := netip.ParseAddr(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || ip.IsValid() && privateAddress(ip) {
		return fmt.Errorf("checksum file %s must not be on a private address", shownURL(address))
	}
	return nil
}

func fetchChecksumFile(ctx context.Context, source *url.URL) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source.String(), nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport: ArtifactTransport{},
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("stopped after 10 redirects")
			}
			return checkChecksumURL(req.URL)
		},
	}
	shown := shownURL(source)
	response, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("checksum file %s unavailable: %w", shown, withoutURL(err))
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("checksum file %s unavailable: HTTP %d", shown, response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxChecksumFile+1))
	if err != nil {
		return nil, fmt.Errorf("read checksum file %s: %w", shown, err)
	}
	if len(data) > maxChecksumFile {
		return nil, fmt.Errorf("checksum file %s is larger than %d bytes", shown, maxChecksumFile)
	}
	return data, nil
}

// sumsEntries returns the digests that a sidecar or SHA256SUMS file, as
// sha256sum writes them, lists for name. A sidecar may hold the digest alone.
func sumsEntries(data []byte, name string) ([]string, error) {
	if words := strings.Fields(string(data)); len(words) == 1 {
		return words, nil
	}
	var entries []string
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		end := strings.IndexAny(line, " \t")
		if end <= 0 {
			continue
		}
		// One space and a star mark a file read in binary mode.
		file, binary := strings.CutPrefix(line[end:], " *")
		if !binary {
			file = strings.TrimLeft(file, " \t")
		}
		if strings.TrimPrefix(file, "./") == name {
			entries = append(entries, line[:end])
		}
	}
	return entries, nil
}

// updateInfoEntries returns the digests that electron-builder's update file,
// such as latest-linux.yml, lists for name.
func updateInfoEntries(data []byte, name string) ([]string, error) {
	var info struct {
		Files []struct {
			URL    string `yaml:"url"`
			SHA512 string `yaml:"sha512"`
		} `yaml:"files"`
		Path   string `yaml:"path"`
		SHA512 string `yaml:"sha512"`
	}
	if err := yaml.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	var entries []string
	for _, file := range info.Files {
		if file.URL == name {
			entries = append(entries, file.SHA512)
		}
	}
	// path and sha512 repeat one of the files for old updaters. A copy that
	// differs counts as a second entry.
	if info.Path == name && !slices.Contains(entries, info.SHA512) {
		entries = append(entries, info.SHA512)
	}
	return entries, nil
}
