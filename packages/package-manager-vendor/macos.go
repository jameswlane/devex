package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// macOS installs .dmg and .pkg files with the tools every Mac has.
type macOS struct {
	// applications is /Applications.
	applications string
	// caskrooms are the folders where Homebrew links the applications it installed.
	caskrooms []string
	// writable reports whether this account can change a folder.
	writable func(path string) bool
}

func newMacOS() macOS {
	return macOS{
		applications: "/Applications",
		caskrooms:    []string{"/opt/homebrew/Caskroom", "/usr/local/Caskroom"},
		writable:     writable,
	}
}

func (m macOS) appPath(item VendorItem) string { return filepath.Join(m.applications, item.App) }

func (m macOS) find(ctx context.Context, item VendorItem) (*installation, error) {
	if item.App == "" {
		return findReceipt(ctx, item.PkgID)
	}
	path := m.appPath(item)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check %s: %w", path, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not an application", path)
	}
	found := &installation{version: bundleVersion(ctx, path)}
	for _, caskroom := range m.caskrooms {
		// Homebrew moves the application and leaves a link to it.
		links, _ := filepath.Glob(filepath.Join(caskroom, "*", "*", item.App))
		if len(links) > 0 {
			found.manager = "Homebrew"
			cask, _ := filepath.Rel(caskroom, links[0])
			cask, _, _ = strings.Cut(filepath.ToSlash(cask), "/")
			found.removal = "brew uninstall --cask " + cask
		}
	}
	return found, nil
}

// findReceipt looks for the record that Apple's installer keeps of a .pkg file.
func findReceipt(ctx context.Context, id string) (*installation, error) {
	out, _, err := sdk.RunQuery(ctx, "pkgutil", "--pkg-info", id)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		if sdk.ExitStatus(err) == 1 {
			return nil, nil
		}
		return nil, err
	}
	return &installation{version: field(out, "version:")}, nil
}

// bundleVersion returns the version an application shows, or "".
func bundleVersion(ctx context.Context, path string) string {
	out, _, err := sdk.RunQuery(ctx, "plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", filepath.Join(path, "Contents", "Info.plist"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func field(text, name string) string {
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), name); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// scope is where an install or removal writes. An application needs an
// administrator only when this account can't change /Applications. Apple's
// installer always writes for every user.
func (m macOS) scope(item VendorItem, requested sdk.OperationScope) (sdk.OperationScope, string) {
	path := m.appPath(item)
	switch {
	case item.kind() == ".pkg":
		return sdk.ScopeSystem, "Apple's installer puts a .pkg file in place for every user of this Mac"
	case requested == sdk.ScopeSystem:
		return sdk.ScopeSystem, "the catalog entry asks for scope: system"
	case !m.writable(m.applications):
		return sdk.ScopeSystem, "this account can't write to " + m.applications
	case exists(path) && !m.writable(path):
		return sdk.ScopeSystem, "another account owns " + path
	}
	return sdk.ScopeUser, ""
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// ready refuses to replace or remove an application that runs, or one that
// somebody else signed.
func (m macOS) ready(ctx context.Context, item VendorItem, _ *installation, _ sdk.OperationScope) error {
	if item.App == "" {
		return nil
	}
	path := m.appPath(item)
	if !exists(path) {
		return nil
	}
	processes, _, err := sdk.RunQuery(ctx, "ps", "-axww", "-o", "comm=")
	if err != nil {
		return fmt.Errorf("check whether %s is running: %w", item.name(), err)
	}
	for line := range strings.Lines(processes) {
		if strings.HasPrefix(strings.TrimSpace(line), path+"/") {
			return fmt.Errorf("%s is running; quit it and run the command again", item.name())
		}
	}
	// codesign describes a signature on stderr.
	_, signature, err := sdk.RunQuery(ctx, "codesign", "--display", "--verbose=2", path)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if team := field(signature, "TeamIdentifier="); err != nil || team != item.Publisher {
		return fmt.Errorf("%s is not signed by Apple team %s, so DevEx leaves it alone", path, item.Publisher)
	}
	return nil
}

// notarizedBy is a code signing requirement: signed by team with an Apple
// certificate, and checked by Apple.
func notarizedBy(team string) string {
	return `=anchor apple generic and certificate leaf[subject.OU] = "` + team + `" and notarized`
}

func verifyApp(app, team string) []string {
	return []string{"--verify", "--deep", "--strict", "--check-notarization", "-R", notarizedBy(team), app}
}

func (m macOS) signedBy(item VendorItem) string {
	return "a valid signature by Apple team " + item.Publisher + ", and Apple's notarization"
}

func (m macOS) open(ctx context.Context, item VendorItem, file string) (*artifact, error) {
	if item.kind() == ".pkg" {
		return openPkg(ctx, item, file)
	}
	mount := filepath.Join(filepath.Dir(file), "image")
	if err := os.Mkdir(mount, 0o700); err != nil {
		return nil, err
	}
	// RunQuery gives hdiutil no input, so an image that asks to accept a
	// license stops here instead of being accepted.
	if _, _, err := sdk.RunQuery(ctx, "hdiutil", "attach", "-nobrowse", "-readonly", "-noautoopen", "-mountpoint", mount, file); err != nil {
		return nil, fmt.Errorf("open the disk image for %s (DevEx never accepts a license in one): %w", item.name(), err)
	}
	opened := &artifact{path: filepath.Join(mount, item.App), close: func() {
		detach := context.WithoutCancel(ctx)
		if _, _, err := sdk.RunQuery(detach, "hdiutil", "detach", mount); err != nil {
			_, _, _ = sdk.RunQuery(detach, "hdiutil", "detach", "-force", mount)
		}
	}}
	if info, err := os.Lstat(opened.path); err != nil || !info.IsDir() {
		opened.close()
		return nil, fmt.Errorf("the disk image for %s has no %s", item.name(), item.App)
	}
	if _, _, err := sdk.RunQuery(ctx, "codesign", verifyApp(opened.path, item.Publisher)...); err != nil {
		opened.close()
		return nil, fmt.Errorf("nothing was installed: %s in the download is not signed by Apple team %s and notarized by Apple: %w", item.App, item.Publisher, err)
	}
	opened.version = bundleVersion(ctx, opened.path)
	return opened, nil
}

// pkgSigner is the first certificate of a .pkg file's chain.
var pkgSigner = regexp.MustCompile(`(?m)^\s*1\. Developer ID Installer: .*\(([A-Z0-9]{10})\)\s*$`)

func openPkg(ctx context.Context, item VendorItem, file string) (*artifact, error) {
	out, _, err := sdk.RunQuery(ctx, "pkgutil", "--check-signature", file)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	signer := pkgSigner.FindStringSubmatch(out)
	if err != nil || signer == nil || signer[1] != item.Publisher ||
		!strings.HasPrefix(field(out, "Status:"), "signed by a developer certificate issued by Apple") ||
		!strings.HasPrefix(field(out, "Notarization:"), "trusted by the Apple notary service") {
		return nil, fmt.Errorf("nothing was installed: the download for %s is not signed by Apple team %s and notarized by Apple: %s",
			item.name(), item.Publisher, strings.Join(strings.Fields(strings.ReplaceAll(out, file, "")), " "))
	}
	version, err := pkgVersion(ctx, file, item.PkgID)
	if err != nil {
		return nil, err
	}
	return &artifact{path: file, version: version, close: func() {}}, nil
}

// pkgVersion reads which version of id a .pkg file holds.
func pkgVersion(ctx context.Context, file, id string) (string, error) {
	dir := filepath.Join(filepath.Dir(file), "package")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	if _, _, err := sdk.RunQuery(ctx, "xar", "-x", "-f", file, "-C", dir, "--exclude", "Payload", "--exclude", "Bom", "--exclude", "Scripts", "--exclude", "Resources"); err != nil {
		return "", fmt.Errorf("read the package: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	var version string
	var ids []string
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.Name() != "PackageInfo" || !entry.Type().IsRegular() {
			return err
		}
		data, err := fs.ReadFile(root.FS(), path)
		if err != nil {
			return err
		}
		var info struct {
			ID      string `xml:"identifier,attr"`
			Version string `xml:"version,attr"`
		}
		if err := xml.NewDecoder(bytes.NewReader(data)).Decode(&info); err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		ids = append(ids, info.ID)
		if info.ID == id {
			version = info.Version
		}
		return nil
	})
	if err == nil && version == "" {
		err = fmt.Errorf("the package installs %s, not %s; correct pkg_id in the catalog entry", strings.Join(ids, ", "), id)
	}
	return version, err
}

// replaceApp puts a new application in place and keeps the old one until the
// new one is there. It checks the signature once more on the copy, because an
// administrator runs this on a disk image that the user opened.
const replaceApp = `set -eu
new=$1 app=$2 requirement=$3
stage=$(mktemp -d "$(dirname "$app")/.devex.XXXXXX")
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
copy="$stage/$(basename "$app")"
ditto "$new" "$copy"
codesign --verify --deep --strict -R "$requirement" "$copy"
trap '' HUP INT TERM
if [ -e "$app" ]; then mv "$app" "$stage/old"; fi
if ! mv "$copy" "$app"; then
	if [ -e "$stage/old" ] && ! mv "$stage/old" "$app"; then
		trap - EXIT
		echo "The previous version is in $stage/old" >&2
	fi
	exit 1
fi`

// removeApp renames the application first: when macOS refuses to change it,
// nothing was removed.
const removeApp = `set -eu
app=$1
stage=$(mktemp -d "$(dirname "$app")/.devex.XXXXXX")
trap 'rmdir "$stage" 2>/dev/null || :' EXIT
mv "$app" "$stage/"
rm -rf "$stage"`

func (m macOS) install(ctx context.Context, item VendorItem, file *artifact, scope sdk.OperationScope) (restart bool, err error) {
	if item.kind() == ".pkg" {
		return false, run(ctx, scope, "installer", "-pkg", file.path, "-target", "/")
	}
	return false, m.changeApp(ctx, item, scope, replaceApp, file.path, m.appPath(item), notarizedBy(item.Publisher))
}

func (m macOS) uninstall(ctx context.Context, item VendorItem, _ *installation, scope sdk.OperationScope) (restart bool, err error) {
	if item.App == "" {
		return false, fmt.Errorf("macOS has no uninstaller for %s; remove it the way its vendor describes", item.name())
	}
	return false, m.changeApp(ctx, item, scope, removeApp, m.appPath(item))
}

func (m macOS) changeApp(ctx context.Context, item VendorItem, scope sdk.OperationScope, script string, args ...string) error {
	err := run(ctx, scope, "sh", append([]string{"-c", script, "devex"}, args...)...)
	if err != nil && strings.Contains(err.Error(), "Operation not permitted") {
		return fmt.Errorf("macOS did not let this terminal change %s; allow it in System Settings > Privacy & Security > App Management and run the command again: %w", item.App, err)
	}
	return err
}

// run runs a command that changes the system and keeps its error text.
func run(ctx context.Context, scope sdk.OperationScope, name string, args ...string) error {
	var output bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: scope}, Name: name, Args: args},
		sdk.OperationIO{Stdout: &output, Stderr: &output})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return sdk.QueryError(filepath.Base(name), output.String(), err)
	}
	return nil
}
