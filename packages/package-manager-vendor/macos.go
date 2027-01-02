package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strings"
	"time"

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
	// path is the PATH of scripts that can run as an administrator. The user's
	// own PATH can name folders that other programs write to.
	path string
}

func newMacOS() macOS {
	return macOS{
		applications: "/Applications",
		caskrooms:    []string{"/opt/homebrew/Caskroom", "/usr/local/Caskroom"},
		writable:     writable,
		path:         "/usr/bin:/bin:/usr/sbin:/sbin",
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
		// Homebrew moves the application and leaves a link to it. The name isn't
		// part of the pattern, because it can hold characters like [.
		links, _ := filepath.Glob(filepath.Join(caskroom, "*", "*", "*.app"))
		for _, link := range links {
			if strings.EqualFold(filepath.Base(link), item.App) {
				found.manager = "Homebrew"
				found.removal = "brew uninstall --cask " + filepath.Base(filepath.Dir(filepath.Dir(link)))
			}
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

// mounted reports whether a disk image is open in an otherwise empty folder.
func mounted(folder string) bool {
	entries, err := os.ReadDir(folder)
	return err != nil || len(entries) > 0
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// accountTaken refuses a package for which an administrator chose an account.
func accountTaken(item VendorItem) error {
	if item.AccountFile == "" || !exists(item.AccountFile) {
		return nil
	}
	return fmt.Errorf("%s already chooses an account for %s's package, so DevEx doesn't install it; ask this Mac's administrator", item.AccountFile, item.name())
}

// ready refuses to replace or remove an application that runs, or one that
// somebody else signed.
func (m macOS) ready(ctx context.Context, item VendorItem, _ *installation, scope sdk.OperationScope) error {
	if err := accountTaken(item); err != nil {
		return err
	}
	if err := canAsk(ctx, item, scope); err != nil {
		return err
	}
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

// canAsk refuses a change that needs an administrator where nobody can be asked.
// macOS shows its prompt only to an account that is logged in on the screen, and
// an unattended run needs a sudo that asks for nothing.
func canAsk(ctx context.Context, item VendorItem, scope sdk.OperationScope) error {
	if scope != sdk.ScopeSystem || sdk.NewPrivilegeResolver().Elevated {
		return nil
	}
	if sdk.IsUnattended(ctx) {
		// Do not probe sudo by running a root shell before verification.
		return nil
	}
	if !onScreen(ctx) {
		return sdk.NewAuthorizationRequiredError(item.name()+" needs an administrator, and macOS can't ask for one in this session, such as one over ssh; run the command in Terminal on the Mac itself", nil)
	}
	return ctx.Err()
}

var auditSession = regexp.MustCompile(`(?m)^\s*asid = (\d+)`)

// onScreen reports whether macOS can show this process a dialog. tmux started
// from Terminal doesn't say that it is in the session on the Mac's screen
// (Aqua), but it has that session's number.
func onScreen(ctx context.Context) bool {
	name, _, err := sdk.RunQuery(ctx, "launchctl", "managername")
	if err == nil && strings.TrimSpace(name) == "Aqua" {
		return true
	}
	session := func(target string) string {
		out, _, err := sdk.RunQuery(ctx, "launchctl", "print", target)
		if found := auditSession.FindStringSubmatch(out); err == nil && found != nil {
			return found[1]
		}
		return ""
	}
	screen := session(fmt.Sprintf("gui/%d", os.Getuid()))
	return screen != "" && screen == session(fmt.Sprintf("pid/%d", os.Getpid()))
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

func (m macOS) open(ctx context.Context, item VendorItem, file, checksum string) (*artifact, error) {
	if err := unchanged(file, checksum); err != nil {
		return nil, err
	}
	if item.kind() == ".pkg" {
		opened, err := openPkg(ctx, item, file)
		if opened != nil {
			opened.checksum = checksum
		}
		return opened, err
	}
	mount := filepath.Join(filepath.Dir(file), "image")
	if err := os.Mkdir(mount, 0o700); err != nil {
		return nil, err
	}
	// RunQuery gives hdiutil no input, so an image that asks to accept a
	// license stops here instead of being accepted. Its own check of the image
	// takes minutes; the signature check below covers what gets installed.
	detach := func() {
		ctx := context.WithoutCancel(ctx)
		if _, _, err := sdk.RunQuery(ctx, "hdiutil", "detach", mount); err != nil {
			if _, _, err := sdk.RunQuery(ctx, "hdiutil", "detach", "-force", mount); err != nil && mounted(mount) {
				fmt.Fprintf(os.Stderr, "Warning: the disk image for %s is still open at %s: %v\n", item.name(), mount, err)
			}
		}
	}
	if _, _, err := sdk.RunQuery(ctx, "hdiutil", "attach", "-noverify", "-nobrowse", "-readonly", "-noautoopen", "-mountpoint", mount, file); err != nil {
		detach() // a canceled hdiutil can have opened the image already
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("open the disk image for %s (DevEx never accepts a license in one): %w", item.name(), err)
	}
	opened := &artifact{path: filepath.Join(mount, item.App), close: detach}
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

// notarizationWait is the time between two questions. macOS can ask Apple over
// the internet, and leaves the line out when no answer came.
var notarizationWait = 2 * time.Second

func openPkg(ctx context.Context, item VendorItem, file string) (*artifact, error) {
	var out, notarization string
	var signed bool
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(notarizationWait):
			}
		}
		text, _, err := sdk.RunQuery(ctx, "pkgutil", "--check-signature", file)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		signer := pkgSigner.FindStringSubmatch(text)
		signed = err == nil && signer != nil && signer[1] == item.Publisher &&
			strings.HasPrefix(field(text, "Status:"), "signed by a developer certificate issued by Apple")
		out, notarization = text, field(text, "Notarization:")
		if !signed || notarization != "" {
			break
		}
	}
	if signed && notarization == "" {
		return nil, fmt.Errorf("nothing was installed: Apple team %s signed the download for %s, but macOS did not confirm Apple's notarization; check the internet connection and try again", item.Publisher, item.name())
	}
	if !signed || !strings.HasPrefix(notarization, "trusted by the Apple notary service") {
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
PATH=$1; shift
new=$1 app=$2 requirement=$3 replaces=$4 version=$5
stage=$(mktemp -d "$(dirname "$app")/.devex.XXXXXX")
trap 'rm -rf "$stage"' EXIT
copy="$stage/$(basename "$app")"
# A shell only acts on a signal once its command ended, except while it waits.
ditto "$new" "$copy" &
copying=$!
trap 'kill "$copying" 2>/dev/null || :; wait "$copying" || :; exit 1' HUP INT TERM
wait "$copying"
trap 'exit 1' HUP INT TERM
if [ "$(id -u)" = 0 ]; then
	# The image names an account of the vendor's own computer.
	owner=root:admin
	if [ -e "$app" ]; then owner=$(stat -f %u:%g "$app"); fi
	chown -RP "$owner" "$copy"
fi
codesign --verify --deep --strict -R "$requirement" "$copy"
trap '' HUP INT TERM
if [ -e "$app" ] && [ "$replaces" != yes ]; then
	echo "$app appeared during the install, so DevEx changed nothing" >&2
	exit 1
fi
if [ "$replaces" = yes ] && [ "$(plutil -extract CFBundleShortVersionString raw -o - "$app/Contents/Info.plist" 2>/dev/null || :)" != "$version" ]; then
	echo "$app changed during the install, so DevEx left it alone" >&2
	exit 1
fi
if [ -e "$app" ]; then mv "$app" "$stage/old"; fi
if [ ! -e "$app" ] && mv "$copy" "$app"; then
	# When another program put a folder there just now, mv moved ours into it.
	[ -e "$app/$(basename "$app")" ] || exit 0
	rm -rf "$app/$(basename "$app")" || : # the previous version must still survive
fi
if [ -e "$stage/old" ] && { [ -e "$app" ] || ! mv "$stage/old" "$app"; }; then
	trap - EXIT
	echo "The previous version is in $stage/old" >&2
fi
exit 1`

// installPkg installs a copy that only an administrator can change, and only
// when it still is the file that was checked and has the right signer. A package
// that chooses an account must still choose the one DevEx runs for, also when
// somebody else takes the screen while it installs.
const installPkg = `set -eu
PATH=$1; shift
stage=$(mktemp -d /var/tmp/devex.XXXXXX)
trap 'rm -rf "$stage"' EXIT
trap 'exit 1' HUP INT TERM
cp "$1" "$stage/download.pkg"
if ! echo "$3  $stage/download.pkg" | shasum -a "$2" -c - >/dev/null 2>&1; then
	echo "another program changed the download after DevEx checked it" >&2
	exit 1
fi
if ! pkgutil --check-signature "$stage/download.pkg" | grep -q "^ *1\. Developer ID Installer: .*($4) *\$"; then
	echo "the download is not signed by Apple team $4" >&2
	exit 1
fi
if [ -n "$6" ] && { [ -e "$6" ] || [ -L "$6" ] || [ "$(stat -f %Su /dev/console)" != "$5" ]; }; then
	echo "the package would set itself up for another account than $5: the one that is logged in on this Mac's screen, or that $6 names" >&2
	exit 1
fi
if [ -n "$6" ]; then
	(umask 077; printf '%s' "$7" >"$stage/account")
	trap '[ ! "$6" -ef "$stage/account" ] || rm -f "$6"; rm -rf "$stage"' EXIT
	# Fails when another program made anything there just now, also a symlink.
	link "$stage/account" "$6"
	# Keeps a file that an administrator put there while the installer ran.
	trap 'rm -rf "$stage"; ! printf "%s" "$7" | cmp -s - "$6" || rm -f "$6"' EXIT
	# Homebrew ignores a file that has a second name.
	rm "$stage/account"
fi
installer -pkg "$stage/download.pkg" -target /`

// removeApp renames the application first: when macOS refuses to change it,
// nothing was removed.
const removeApp = `set -eu
PATH=$1; shift
app=$1
stage=$(mktemp -d "$(dirname "$app")/.devex.XXXXXX")
trap 'rmdir "$stage" 2>/dev/null || :' EXIT
mv "$app" "$stage/"
rm -rf "$stage"`

func (m macOS) install(ctx context.Context, item VendorItem, file *artifact, scope sdk.OperationScope) (restart bool, err error) {
	if item.kind() == ".pkg" {
		kind, digest, _ := strings.Cut(file.checksum, ":")
		if !sdk.IsUnattended(ctx) {
			fmt.Fprintf(os.Stderr, "macOS asks for an administrator to install %s. Once you agree, stopping DevEx doesn't stop Apple's installer.\n", item.name())
		}
		err := m.script(ctx, scope, installPkg, file.path, strings.TrimPrefix(kind, "sha"), digest, item.Publisher, accountName(), item.AccountFile, accountChoice(item.AccountKey))
		if ctx.Err() != nil {
			err = fmt.Errorf("stopped waiting for Apple's installer, which can still finish: %w", ctx.Err())
		}
		return false, err
	}
	replaces, version := "no", ""
	if file.replaces != nil {
		replaces, version = "yes", file.replaces.version
	}
	return false, m.changeApp(ctx, item, scope, replaceApp, file.path, m.appPath(item), notarizedBy(item.Publisher), replaces, version)
}

func (m macOS) uninstall(ctx context.Context, item VendorItem, _ *installation, scope sdk.OperationScope) (restart bool, err error) {
	return false, m.changeApp(ctx, item, scope, removeApp, m.appPath(item))
}

// accountChoice is a property list that names the account DevEx works for.
func accountChoice(key string) string {
	var text strings.Builder
	escape := func(value string) {
		_ = xml.EscapeText(&text, []byte(value)) // a Builder never fails
	}
	text.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\"><dict><key>")
	escape(key)
	text.WriteString("</key><string>")
	escape(accountName())
	text.WriteString("</string></dict></plist>\n")
	return text.String()
}

// accountName is the account DevEx works for, also behind sudo.
func accountName() string {
	if invoking, err := sdk.InvokingUser(); err == nil && invoking != nil {
		return invoking.Username
	}
	current, err := user.Current()
	if err != nil {
		return "" // matches nobody on the screen
	}
	return current.Username
}

func (m macOS) changeApp(ctx context.Context, item VendorItem, scope sdk.OperationScope, script string, args ...string) error {
	err := m.script(ctx, scope, script, args...)
	if err != nil && strings.Contains(err.Error(), "Operation not permitted") {
		return fmt.Errorf("macOS did not let this terminal change %s; allow it in System Settings > Privacy & Security > App Management and run the command again: %w", item.App, err)
	}
	return err
}

func (m macOS) script(ctx context.Context, scope sdk.OperationScope, script string, args ...string) error {
	err := run(ctx, scope, "/bin/sh", append([]string{"-c", script, "devex", m.path}, args...)...)
	if _, denied := errors.AsType[*sdk.AuthorizationError](err); denied && sdk.IsUnattended(ctx) {
		return sdk.NewAuthorizationRequiredError("this installation needs an administrator, and this run can't ask for one; run the command in Terminal on the Mac itself", err)
	}
	return err
}

// run runs a command that changes the system and keeps its error text.
func run(ctx context.Context, scope sdk.OperationScope, name string, args ...string) error {
	var stdout, stderr bytes.Buffer // not one buffer: both are written at once
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: scope}, Name: name, Args: args},
		sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		reason := strings.TrimSpace(stderr.String())
		if strings.Contains(err.Error(), reason) {
			reason = "" // macOS reports it in both places
		}
		return sdk.QueryError(filepath.Base(name), reason+"\n"+stdout.String(), err)
	}
	return nil
}
