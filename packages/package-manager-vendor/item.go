package main

import (
	"cmp"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// VendorItem is one application and the file its vendor publishes for it.
type VendorItem struct {
	sdk.ItemBase
	URL          string                   `json:"url" devex:"required,source=url,description=HTTPS address of the vendor's .dmg, .pkg, .exe or .msi file"`
	Format       string                   `json:"format,omitempty" devex:"enum=exe|msi,description=Installer type (exe or msi) for a Windows download URL without a file extension"`
	Verification sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Additional checksum or OpenPGP signature alongside the required publisher signature"`
	Publisher    string                   `json:"publisher" devex:"required,description=Who must have signed the download: the Apple Team ID on macOS or the organization in the certificate on Windows"`
	App          string                   `json:"app,omitempty" devex:"description=Application bundle in /Applications, such as Docker.app (macOS)"`
	PkgID        string                   `json:"pkg_id,omitempty" devex:"description=Receipt the .pkg file leaves, as pkgutil --pkgs lists it (macOS)"`
	AccountFile  string                   `json:"account_file,omitempty" devex:"description=Set it for a .pkg that sets itself up for the account on the Mac's screen: the property list in /var/tmp in which an administrator can name another one. DevEx installs the package only for the account that runs DevEx, and names it there while the installer runs (macOS)"`
	AccountKey   string                   `json:"account_key,omitempty" devex:"description=Key in account_file that holds the account's name (macOS)"`
	Product      string                   `json:"product,omitempty" devex:"description=Name of the application in the Installed apps list (Windows)"`
	InstallArgs  []string                 `json:"install_args,omitempty" devex:"description=Arguments for the vendor's installer (Windows)"`
	// UpgradeArgs leave out what only the first install decides, such as the
	// backend of Docker Desktop, which the user can have changed since.
	UpgradeArgs         []string `json:"upgrade_args,omitzero" devex:"description=Arguments for the vendor's installer when it replaces an older version, instead of install_args (Windows)"`
	ChromiumUninstaller bool     `json:"chromium_uninstaller,omitempty" devex:"description=Recognize Chromium setup.exe uninstall results 19 (removed) and 29 (restart required) on Windows"`
	// UninstallArgs replace the arguments Windows has on record, which open a
	// window unless the vendor also registered a quiet uninstall command.
	UninstallArgs []string `json:"uninstall_args,omitempty" devex:"description=Arguments that make the vendor's uninstaller run without a window (Windows)"`
}

// VendorSettings has only the settings every plugin takes.
type VendorSettings struct {
	sdk.SettingsBase
}

func (i VendorItem) id() string {
	if i.ID == "" && len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return i.ID
}

// record names the application in DevEx's record of what it installed. An entry
// that now names another application doesn't own that one.
func (i VendorItem) record() string {
	return i.id() + "_" + cmp.Or(i.Product, i.App, i.PkgID)
}

// An installer can register under a generated key, which tells a user nothing.
var generatedKey = regexp.MustCompile("(?i)[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}")

// name is what messages call the application.
func (i VendorItem) name() string {
	switch {
	case i.Product != "" && !generatedKey.MatchString(i.Product):
		return i.Product
	case i.App != "":
		return strings.TrimSuffix(i.App, ".app")
	}
	return i.id()
}

// kind is the download's file type: .dmg, .pkg, .exe or .msi.
func (i VendorItem) kind() string {
	parsed, err := url.Parse(i.URL)
	if err != nil {
		return ""
	}
	if i.Format != "" {
		return "." + i.Format
	}
	return strings.ToLower(path.Ext(parsed.Path))
}

// removable says why an application can't be removed, or returns nil.
func (i VendorItem) removable() error {
	if i.kind() == ".pkg" {
		return fmt.Errorf("macOS has no uninstaller for %s; remove it the way its vendor describes", i.name())
	}
	return nil
}

var (
	appleTeam = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	bundle    = regexp.MustCompile(`^[^/\\:.\x00-\x1f][^/\\:\x00-\x1f]*\.app$`)
	receipt   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// acceptsTerms matches installer arguments that accept a license for the
	// user, such as --accept-license, /AcceptEula or ACCEPT_EULA=1.
	acceptsTerms = regexp.MustCompile(`(?i)(accept|agree).*(licen[cs]e|eula|terms|agreement)|(licen[cs]e|eula|terms).*(accept|agree)`)
)

// accountFolder belongs to root, and only the owner of a file in it can replace it.
const accountFolder = "/var/tmp"

// validate checks the item for this system before anything is downloaded.
func (i VendorItem) validate(goos string) error {
	if i.id() == "" {
		return fmt.Errorf("no application specified")
	}
	if err := i.checkURL(); err != nil {
		return fmt.Errorf("%s: %w", i.id(), err)
	}
	if strings.TrimSpace(i.Publisher) == "" {
		return fmt.Errorf("%s: publisher is missing; DevEx runs a vendor's file only when it knows who must have signed it", i.id())
	}
	var problem string
	switch kind := i.kind(); {
	case goos == "darwin" && (kind == ".exe" || kind == ".msi"), goos == "windows" && (kind == ".dmg" || kind == ".pkg"):
		problem = kind + " files are for another system"
	case goos == "darwin" && !appleTeam.MatchString(i.Publisher):
		problem = fmt.Sprintf("publisher must be an Apple Team ID of 10 letters and digits, not %q", i.Publisher)
	case i.App != "" && !bundle.MatchString(i.App):
		problem = fmt.Sprintf("app must be the name of an application, such as Docker.app, not %q", i.App)
	case i.PkgID != "" && !receipt.MatchString(i.PkgID):
		problem = fmt.Sprintf("invalid pkg_id %q", i.PkgID)
	case kind == ".dmg" && i.App == "":
		problem = "a .dmg file needs app, the application to copy from it"
	case kind == ".pkg" && i.PkgID == "":
		problem = "a .pkg file needs pkg_id, the receipt it leaves"
	case kind == ".pkg" && i.App != "":
		problem = "a .pkg file takes pkg_id, not app"
	case i.AccountFile != "" && (kind != ".pkg" || path.Clean(i.AccountFile) != i.AccountFile || path.Dir(i.AccountFile) != accountFolder):
		// An administrator writes and removes it, so nobody else may be able to
		// replace its folder or the file.
		problem = "account_file is a file in " + accountFolder + " that a .pkg reads"
	case (i.AccountFile == "") != (i.AccountKey == ""):
		problem = "account_file and account_key belong together"
	case (kind == ".exe" || kind == ".msi") && strings.TrimSpace(i.Product) == "":
		problem = "an installer needs product, its name in the Installed apps list"
	}
	if problem != "" {
		return fmt.Errorf("%s: %s", i.id(), problem)
	}
	for _, arg := range slices.Concat(i.InstallArgs, i.UpgradeArgs, i.UninstallArgs) {
		if acceptsTerms.MatchString(arg) {
			return fmt.Errorf("%s: DevEx never accepts a vendor's terms for you, so it can't pass %q", i.id(), arg)
		}
		if strings.ContainsAny(arg, "\"\x00\r\n") {
			return fmt.Errorf("%s: installer arguments can't contain quotation marks or line breaks: %q", i.id(), arg)
		}
	}
	if i.kind() == ".msi" {
		return i.checkMSI(slices.Concat(i.InstallArgs, i.UpgradeArgs, i.UninstallArgs))
	}
	return nil
}

// checkMSI refuses what msiexec only takes with quotation marks inside an
// argument: NAME="a value".
func (i VendorItem) checkMSI(args []string) error {
	for _, arg := range args {
		if strings.ContainsAny(arg, " \t") {
			return fmt.Errorf("%s: arguments for Windows Installer can't contain spaces: %q", i.id(), arg)
		}
	}
	return nil
}
