package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// releaseArchiveSuffixes are the tarball formats a curlpipe url may name
// instead of an install script.
var releaseArchiveSuffixes = []string{".tar.gz", ".tgz", ".tar.xz", ".txz", ".tar.bz2", ".tbz2", ".tar"}

// isReleaseArchive reports whether url names a release tarball rather than an
// install script.
func isReleaseArchive(source string) bool {
	parsed, err := url.Parse(source)
	if err != nil {
		return false
	}
	name := strings.ToLower(path.Base(parsed.Path))
	for _, suffix := range releaseArchiveSuffixes {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

// Limits on a release archive, far above any real one. They keep a broken or
// hostile archive from filling the disk. Variables for tests.
var (
	maxDownloadSize int64 = 4 << 30
	maxUnpackedSize int64 = 20 << 30
)

// Seams for tests.
var (
	runArchiveCommand = sdk.ExecCommandOutputWithContext
	runInstallCommand = func(ctx context.Context, userScope bool, name string, args ...string) error {
		scope := sdk.ScopeSystem
		if userScope {
			scope = sdk.ScopeUser
		}
		return sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: scope}, name, args...)
	}
	downloadArtifact = downloadWithCurl
)

// placeBinaryScript installs the file $1 as $2/$3. The new file is complete
// before it takes the old one's name, so a failure leaves the old one in place.
const placeBinaryScript = `set -eu
if [ -d "$2/$3" ]; then echo "$2/$3 is a directory" >&2; exit 1; fi
tmp="$(mktemp "$2/.devex-install.XXXXXX")"
trap 'rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
install -m 0755 "$1" "$tmp"
mv -f "$tmp" "$2/$3"
`

// placeTreeScript extracts the archive $1 into the directory $2, passing the
// remaining arguments to tar. It extracts next to the installed files, then
// moves each new file into place and keeps the file it replaces until every
// move is done. A failure or interruption moves the old files back. Files in
// $2 that the archive does not have are never touched, because $2 may be
// shared (for example /usr/local).
//
// Undo needs no log: an entry still in new/ was never placed, one in old/
// replaced a file, and one in neither was added.
const placeTreeScript = `set -eu
archive=$1; dest=$2; shift 2
stage="$(mktemp -d "$dest/.devex-stage.XXXXXX")"
committed=""
is_folder() { [ -d "$1" ] && [ ! -L "$1" ]; }
finish() {
  status=$?
  trap '' HUP INT TERM
  set +e
  keep=""
  if [ -z "$committed" ] && [ -f "$stage/entries" ]; then
    while IFS= read -r f; do
      if [ -L "$stage/old/$f" ] || { [ -e "$stage/old/$f" ] && [ ! -d "$stage/old/$f" ]; }; then
        # mv would move into a folder that a placed link points to.
        if [ -L "$dest/$f" ]; then rm -f "$dest/$f"; fi
        mv -f "$stage/old/$f" "$dest/$f" || keep=1
      elif [ ! -e "$stage/new/$f" ] && [ ! -L "$stage/new/$f" ] && [ ! -d "$stage/old/$f" ]; then
        rm -rf "$dest/$f"
      fi
    done < "$stage/entries"
  fi
  if [ -n "$keep" ]; then
    echo "Some previous files could not be put back; they are in $stage/old." >&2
  else
    rm -rf "$stage"
  fi
  exit "$status"
}
trap finish EXIT
trap 'exit 1' HUP INT TERM
mkdir "$stage/new" "$stage/old"
tar --no-same-owner -xf "$archive" -C "$stage/new" "$@"
# A link must stay inside the unpacked folder, wherever that folder is. Its
# target must be in the archive: another one would depend on what is in $dest.
find "$stage/new" -type l > "$stage/links"
root="$(cd -P "$stage/new" && pwd)"
while IFS= read -r l; do
  target="$(readlink -f "$l")" || target=""
  case "$target/" in
    "$root"/*) ;;
    *) echo "link member ${l#"$stage/new/"} points outside the archive" >&2; exit 1 ;;
  esac
  if [ ! -e "$l" ]; then echo "link member ${l#"$stage/new/"} points to nothing in the archive" >&2; exit 1; fi
done < "$stage/links"
# Parents come before their children, so a directory that is new to $dest
# moves as a whole and its children are then already gone from new/.
(cd "$stage/new" && find . ! -name . -print) > "$stage/list"
while IFS= read -r f; do
  if is_folder "$stage/new/$f"; then
    if [ -L "$dest/$f" ] || { [ -e "$dest/$f" ] && [ ! -d "$dest/$f" ]; }; then
      echo "$dest/$f is not a directory" >&2; exit 1
    fi
  elif is_folder "$dest/$f" || { [ -d "$dest/$f" ] && [ ! -L "$stage/new/$f" ]; }; then
    echo "$dest/$f is a directory" >&2; exit 1
  fi
done < "$stage/list"
mv "$stage/list" "$stage/entries"
while IFS= read -r f; do
  if is_folder "$stage/new/$f"; then
    if [ -d "$dest/$f" ]; then mkdir "$stage/old/$f"; else mv -f "$stage/new/$f" "$dest/$f"; fi
  elif [ -e "$stage/new/$f" ] || [ -L "$stage/new/$f" ]; then
    if [ -e "$dest/$f" ] || [ -L "$dest/$f" ]; then mv -f "$dest/$f" "$stage/old/$f"; fi
    mv -f "$stage/new/$f" "$dest/$f"
  fi
done < "$stage/entries"
committed=1
`

// validateReleaseArchive checks an archive item before anything is downloaded.
func validateReleaseArchive(r resolvedCurlpipe) error {
	if r.destination == "" || !filepath.IsAbs(r.destination) {
		return fmt.Errorf("release archive for %s needs an absolute destination, got %q", r.id, r.destination)
	}
	// A file name installs that one archive member into destination. A path
	// names where a fully extracted archive puts the executable, inside
	// destination.
	if strings.ContainsAny(r.installedBinary, `/\`) {
		clean := filepath.Clean(r.installedBinary)
		if !filepath.IsAbs(clean) || !strings.HasPrefix(clean, filepath.Clean(r.destination)+string(filepath.Separator)) {
			return fmt.Errorf("installed_binary for %s must be a file name or an absolute path inside %s, got %q", r.id, r.destination, r.installedBinary)
		}
	} else if r.installedBinary == "." || r.installedBinary == ".." {
		return fmt.Errorf("installed_binary for %s must be a file name, got %q", r.id, r.installedBinary)
	}
	if r.extractPath != "" {
		clean := path.Clean(r.extractPath)
		if path.IsAbs(r.extractPath) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("extract_path for %s must stay inside the archive, got %q", r.id, r.extractPath)
		}
	}
	// The archive is unpacked with elevated privileges, so it must be verified.
	if r.verification.SHA256 == "" && r.verification.ChecksumURL == "" && r.verification.SignatureURL == "" {
		return fmt.Errorf("release archive for %s needs verification.sha256, verification.checksum_url or verification.signature_url", r.id)
	}
	parsed, err := url.Parse(r.url)
	if err != nil || parsed.Scheme != "https" {
		return fmt.Errorf("release archive URL for %s must use https: %q", r.id, r.url)
	}
	return nil
}

// specialMember matches the line tar prints for a hard link, device, pipe or
// socket.
var specialMember = regexp.MustCompile(`^[bchps][r-][w-]`)

// checkArchiveMembers refuses an archive with members that could write outside
// the folder it is unpacked in, or that unpacks to more than maxUnpackedSize.
// entries are the names tar lists. Where a symbolic link points is checked by
// placeTreeScript, which sees the unpacked links.
func checkArchiveMembers(ctx context.Context, archive, name string, entries []string) error {
	verbose, err := runArchiveCommand(ctx, "tar", "-tvf", archive)
	if err != nil {
		return fmt.Errorf("failed to read archive %s: %w: %s", name, err, strings.TrimSpace(verbose))
	}
	lines := strings.Split(strings.TrimRight(verbose, "\n"), "\n")
	links := map[string]bool{}
	for i, line := range lines {
		if specialMember.MatchString(line) {
			return fmt.Errorf("archive %s contains a hard link or device member, which is not supported: %s", name, strings.TrimSpace(line))
		}
		if !strings.HasPrefix(line, "l") {
			continue
		}
		// Both listings have one line per member, in the same order.
		if len(lines) != len(entries) || !strings.Contains(line, " "+entries[i]+" -> ") {
			return fmt.Errorf("archive %s contains a link member that can't be checked: %s", name, strings.TrimSpace(line))
		}
		links[path.Clean(entries[i])] = true
	}
	seen := map[string]bool{}
	for _, entry := range entries {
		clean := path.Clean(entry)
		if links[clean] && seen[clean] {
			return fmt.Errorf("archive %s contains the link member %q more than once", name, entry)
		}
		seen[clean] = true
		// Unpacking a member below a link would write where the link points.
		for dir := path.Dir(clean); dir != "." && dir != "/"; dir = path.Dir(dir) {
			if links[dir] {
				return fmt.Errorf("archive %s contains %q below the link member %q", name, entry, dir)
			}
		}
	}
	counted, err := runArchiveCommand(ctx, "sh", "-c", `tar -xOf "$1" 2>/dev/null | head -c "$2" | wc -c`, "sh", archive, strconv.FormatInt(maxUnpackedSize+1, 10))
	if err != nil {
		return fmt.Errorf("failed to read archive %s: %w", name, err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(counted), 10, 64)
	if err != nil {
		return fmt.Errorf("failed to measure archive %s: %w", name, err)
	}
	if size > maxUnpackedSize {
		return fmt.Errorf("archive %s unpacks to more than %d bytes", name, maxUnpackedSize)
	}
	return nil
}

// installReleaseArchive downloads and verifies a release tarball, then
// installs it into destination. When the archive holds installed_binary at its
// top level (or under extract_path), only that executable is installed into
// destination (for example /usr/local/bin). Otherwise the whole archive, or
// its extract_path directory, is extracted into destination (for example
// /opt), keeping its runtime files next to the binary.
func installReleaseArchive(ctx context.Context, cc *sdk.CommandContext, r resolvedCurlpipe) (verified sdk.VerificationResult, err error) {
	if err := validateReleaseArchive(r); err != nil {
		return verified, err
	}
	parsed, _ := url.Parse(r.url)
	name := path.Base(parsed.Path)

	workDir, err := os.MkdirTemp("", "devex-archive-*")
	if err != nil {
		return verified, fmt.Errorf("failed to create archive work directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(workDir) }()
	archive := filepath.Join(workDir, name)
	if err := os.WriteFile(archive, nil, 0o600); err != nil {
		return verified, err
	}
	verified, err = sdk.FetchArtifact(ctx, r.url, archive, r.verification, sdk.FetchOptionsFrom(cc), func(ctx context.Context, source, destination string) error {
		if err := downloadArtifact(ctx, source, destination); err != nil {
			return fmt.Errorf("failed to download %s: %w", source, err)
		}
		// curl can't tell the size in advance when the server doesn't send it.
		if info, err := os.Stat(destination); err != nil || info.Size() > maxDownloadSize {
			return fmt.Errorf("%s is larger than %d bytes", source, maxDownloadSize)
		}
		return nil
	})
	if err != nil {
		return verified, err
	}
	fmt.Fprintf(os.Stderr, "Download verification: checksum=%t signature=%t (false means skipped)\n", verified.ChecksumVerified, verified.SignatureVerified)
	return verified, unpackReleaseArchive(ctx, cc, r, workDir, name)
}

// unpackReleaseArchive installs the verified archive called name in workDir.
func unpackReleaseArchive(ctx context.Context, cc *sdk.CommandContext, r resolvedCurlpipe, workDir, name string) error {
	archive := filepath.Join(workDir, name)
	listing, err := runArchiveCommand(ctx, "tar", "-tf", archive)
	if err != nil {
		return fmt.Errorf("failed to read archive %s: %w: %s", name, err, strings.TrimSpace(listing))
	}
	entries := strings.Split(strings.TrimRight(listing, "\n"), "\n")
	if err := checkArchiveMembers(ctx, archive, name, entries); err != nil {
		return err
	}
	prefix := ""
	if r.extractPath != "" {
		prefix = path.Clean(r.extractPath)
	}
	wantBinary := ""
	if r.installedBinary != "" && !strings.ContainsAny(r.installedBinary, `/\`) {
		wantBinary = path.Join(prefix, r.installedBinary)
	}
	binaryEntry := ""
	var prefixEntries []string
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		clean := path.Clean(entry)
		if path.IsAbs(entry) || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("archive %s contains an unsafe path %q", name, entry)
		}
		if wantBinary != "" && clean == wantBinary {
			binaryEntry = entry
		}
		if prefix != "" && (clean == prefix || strings.HasPrefix(clean, prefix+"/")) {
			prefixEntries = append(prefixEntries, entry)
		}
	}

	if err := runInstallCommand(ctx, r.userScope, "mkdir", "-p", r.destination); err != nil {
		return fmt.Errorf("failed to create %s: %w", r.destination, err)
	}

	if binaryEntry != "" {
		extractDir := filepath.Join(workDir, "extract")
		if err := os.Mkdir(extractDir, 0o700); err != nil {
			return err
		}
		if output, err := runArchiveCommand(ctx, "tar", "-xf", archive, "-C", extractDir, "--", binaryEntry); err != nil {
			return fmt.Errorf("failed to extract %s: %w: %s", r.installedBinary, err, strings.TrimSpace(output))
		}
		binary := filepath.Join(extractDir, filepath.FromSlash(wantBinary))
		if info, err := os.Lstat(binary); err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("archive entry %s is not a regular file", wantBinary)
		}
		cc.Progress(r.id, fmt.Sprintf("Installing %s into %s", r.installedBinary, r.destination), 80)
		if err := runInstallCommand(ctx, r.userScope, "sh", "-c", placeBinaryScript, "sh", binary, r.destination, r.installedBinary); err != nil {
			return fmt.Errorf("failed to install %s into %s: %w", r.installedBinary, r.destination, err)
		}
		return nil
	}

	if prefix != "" && len(prefixEntries) == 0 {
		return fmt.Errorf("archive %s has no %s", name, prefix)
	}
	cc.Progress(r.id, fmt.Sprintf("Extracting %s into %s", name, r.destination), 80)
	args := []string{"-c", placeTreeScript, "sh", archive, r.destination}
	if prefix != "" {
		// Drop the extract_path directories so its contents land in destination.
		args = append(args, fmt.Sprintf("--strip-components=%d", len(strings.Split(prefix, "/"))), "--", prefix)
	}
	if err := runInstallCommand(ctx, r.userScope, "sh", args...); err != nil {
		return fmt.Errorf("failed to extract %s into %s: %w", name, r.destination, err)
	}
	return nil
}
