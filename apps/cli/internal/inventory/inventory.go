// Package inventory exports the software DevEx manages on a machine, with the
// versions the native package managers report, and reconciles DevEx's records
// with what is actually installed.
package inventory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// SchemaVersion identifies the export format.
const SchemaVersion = "devex.inventory/v1"

// Item states.
const (
	StateInstalled = "installed" // tracked and present natively
	StateMissing   = "missing"   // tracked but not present natively
	StateUnknown   = "unknown"   // the install method cannot be queried
)

// Item is one managed application.
type Item struct {
	Name       string   `json:"name" yaml:"name"`
	Manager    string   `json:"manager" yaml:"manager"`
	Packages   []string `json:"packages" yaml:"packages"`
	Version    string   `json:"version,omitempty" yaml:"version,omitempty"`
	State      string   `json:"state" yaml:"state"`
	ManagedBy  string   `json:"managed_by" yaml:"managed_by"`
	Definition bool     `json:"definition_recorded" yaml:"definition_recorded"`
	Detail     string   `json:"detail,omitempty" yaml:"detail,omitempty"`
	// RecordedVersion, RecordedChecksum and InstalledAt come from the receipt
	// DevEx wrote when it installed the application.
	RecordedVersion  string     `json:"recorded_version,omitempty" yaml:"recorded_version,omitempty"`
	RecordedChecksum string     `json:"recorded_checksum,omitempty" yaml:"recorded_checksum,omitempty"`
	InstalledAt      *time.Time `json:"installed_at,omitempty" yaml:"installed_at,omitempty"`
}

// Machine identifies the host without revealing it.
type Machine struct {
	ID       string `json:"id" yaml:"id"`
	OS       string `json:"os" yaml:"os"`
	Arch     string `json:"arch" yaml:"arch"`
	Hostname string `json:"hostname,omitempty" yaml:"hostname,omitempty"`
}

// Inventory is the export.
type Inventory struct {
	SchemaVersion string    `json:"schema_version" yaml:"schema_version"`
	GeneratedAt   time.Time `json:"generated_at" yaml:"generated_at"`
	DevexVersion  string    `json:"devex_version" yaml:"devex_version"`
	Machine       Machine   `json:"machine" yaml:"machine"`
	Items         []Item    `json:"items" yaml:"items"`
	Drift         []Drift   `json:"drift" yaml:"drift"`
}

// Drift is a difference between DevEx's records and the machine.
type Drift struct {
	App    string `json:"app" yaml:"app"`
	Kind   string `json:"kind" yaml:"kind"` // missing, no_definition, changed, host_changed, unmanaged
	Detail string `json:"detail" yaml:"detail"`
}

// Query reports whether a package is installed natively and its version.
type Query func(ctx context.Context, manager, pkg string) (installed bool, version string, err error)

// ErrUnsupported means the manager cannot be queried.
var ErrUnsupported = errors.New("unsupported install method")

// Options configures Build.
type Options struct {
	DevexVersion    string
	IncludeHostname bool
	Query           Query
	Now             func() time.Time
	MachineIDPath   string
	// Resolve returns the current catalog definition for an application
	// without a recorded one.
	Resolve func(name string) (types.CrossPlatformApp, bool)
	// Catalog, when set, lists the definitions checked for software that is
	// installed natively but not tracked by DevEx.
	Catalog func() []types.CrossPlatformApp
}

// Reader is the part of the DevEx datastore Build reads.
type Reader interface {
	ListApps() ([]types.AppConfig, error)
	Get(key string) (string, error)
}

// Build lists tracked applications and checks each one natively.
func Build(ctx context.Context, repo Reader, options Options) (Inventory, error) {
	if options.Query == nil {
		options.Query = NativeQuery
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	tracked, err := repo.ListApps()
	if err != nil {
		return Inventory{}, fmt.Errorf("read DevEx records: %w", err)
	}
	result := Inventory{
		SchemaVersion: SchemaVersion, GeneratedAt: options.Now().UTC(), DevexVersion: options.DevexVersion,
		Machine: machine(options), Items: []Item{}, Drift: []Drift{},
	}
	for _, record := range tracked {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		item := Item{Name: record.Name, ManagedBy: "devex", Manager: "unknown", Packages: []string{}, State: StateUnknown}
		definition, found := RecordedDefinition(repo, record.Name)
		item.Definition = found
		if !found {
			detail := "DevEx has no recorded definition; reinstall it with devex install to record one"
			if options.Resolve != nil {
				if current, ok := options.Resolve(record.Name); ok {
					definition = current
					detail += "; checked with the current catalog definition"
				}
			}
			result.Drift = append(result.Drift, Drift{App: record.Name, Kind: "no_definition", Detail: detail})
		}
		opt := definition.SelectedOption()
		if opt.Provider != "" {
			item.Manager = opt.Provider
		}
		if err := inspect(ctx, &item, opt, options.Query); err != nil {
			return result, err
		}
		if item.State == StateMissing {
			result.Drift = append(result.Drift, Drift{App: record.Name, Kind: "missing", Detail: "tracked by DevEx but not installed according to " + item.Manager})
		}
		result.Drift = append(result.Drift, compareReceipt(repo, &item, result.Machine.ID)...)
		result.Items = append(result.Items, item)
	}
	if options.Catalog != nil {
		if err := addUnmanaged(ctx, &result, tracked, options); err != nil {
			return result, err
		}
	}
	// A query canceled during the last item must not yield a successful export.
	if err := ctx.Err(); err != nil {
		return result, err
	}
	sort.Slice(result.Items, func(i, j int) bool { return result.Items[i].Name < result.Items[j].Name })
	sort.Slice(result.Drift, func(i, j int) bool {
		if result.Drift[i].App != result.Drift[j].App {
			return result.Drift[i].App < result.Drift[j].App
		}
		return result.Drift[i].Kind < result.Drift[j].Kind
	})
	return result, nil
}

// RecordedDefinition returns the definition saved when name was installed.
func RecordedDefinition(repo ReceiptGetter, name string) (types.CrossPlatformApp, bool) {
	data, err := repo.Get("installed-app-definition:" + strings.ToLower(strings.TrimSpace(name)))
	if err != nil || data == "" {
		return types.CrossPlatformApp{Name: name}, false
	}
	var app types.CrossPlatformApp
	if json.Unmarshal([]byte(data), &app) != nil {
		return types.CrossPlatformApp{Name: name}, false
	}
	return app, true
}

func queryable(manager string) bool {
	policy := providers.Policy(manager)
	return policy.Known && policy.Inventory
}

// inspect resolves the native package identifiers of a definition and checks
// them. It returns an error only when the context ends; every other failure
// leaves the item unknown with a detail.
func inspect(ctx context.Context, item *Item, opt types.InstallOption, query Query) error {
	request, parseErr := opt.ResolvePackages()
	if parseErr == nil {
		item.Packages = request.Packages
	} else if pkgs := opt.Packages(); len(pkgs) > 0 {
		item.Packages = append([]string(nil), pkgs...)
	}
	switch {
	case item.Manager == "unknown":
		item.Detail = "no package recorded"
		return nil
	case !queryable(item.Manager):
		if !providers.Policy(item.Manager).Known {
			item.Detail = providers.MissingPolicyError(item.Manager).Error()
			return nil
		}
		item.Detail = item.Manager + " packages are not queried"
		return nil
	case parseErr != nil:
		item.Packages = []string{}
		item.Detail = "cannot read package identifiers from the definition: " + parseErr.Error() + "; list them under packages in the definition"
		return nil //nolint:nilerr // the item's detail reports the error
	case len(item.Packages) == 0:
		item.Detail = "no package recorded"
		return nil
	}
	if suffix := providers.Policy(item.Manager).ArtifactSuffix; suffix != "" {
		for _, pkg := range item.Packages {
			if strings.Contains(pkg, "/") || strings.HasSuffix(strings.ToLower(pkg), suffix) {
				item.Detail = pkg + " is a package file, not an installed package name"
				return nil
			}
		}
	}
	return check(installers.WithItemScope(ctx, opt.Scope), item, query)
}

// check queries every package; the item is installed only if all are.
func check(ctx context.Context, item *Item, query Query) error {
	versions := make([]string, 0, len(item.Packages))
	for _, pkg := range item.Packages {
		installed, version, err := query(ctx, item.Manager, pkg)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if errors.Is(err, ErrUnsupported) {
			item.State, item.Detail = StateUnknown, item.Manager+" packages are not queried"
			return nil
		}
		if err != nil {
			item.State, item.Detail = StateUnknown, "query failed: "+firstLine(err.Error())
			return nil
		}
		if !installed {
			item.State = StateMissing
			item.Detail = pkg + " is not installed"
			return nil
		}
		if version != "" {
			versions = append(versions, version)
		}
	}
	item.State = StateInstalled
	if len(versions) > 0 {
		item.Version = versions[0]
		if len(item.Packages) > 1 {
			item.Version = strings.Join(versions, ", ")
		}
	}
	return nil
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return line
}

// addUnmanaged adds catalog applications that the native package manager
// reports installed but DevEx does not track. Only verified installs count;
// missing and unqueryable applications are left out.
func addUnmanaged(ctx context.Context, result *Inventory, tracked []types.AppConfig, options Options) error {
	known := make(map[string]bool, len(tracked))
	for _, record := range tracked {
		known[strings.ToLower(strings.TrimSpace(record.Name))] = true
	}
	for _, app := range options.Catalog() {
		key := strings.ToLower(strings.TrimSpace(app.Name))
		if key == "" || known[key] {
			continue
		}
		known[key] = true
		opt := app.SelectedOption()
		if !queryable(opt.Provider) {
			continue
		}
		item := Item{Name: app.Name, ManagedBy: "none", Manager: opt.Provider, Packages: []string{}, State: StateUnknown}
		if err := inspect(ctx, &item, opt, options.Query); err != nil {
			return err
		}
		if item.State != StateInstalled {
			continue
		}
		result.Items = append(result.Items, item)
		result.Drift = append(result.Drift, Drift{App: app.Name, Kind: "unmanaged", Detail: "installed with " + item.Manager + " but not tracked by DevEx; install it with devex install to manage it"})
	}
	return ctx.Err()
}

// machineID returns a salted hash of the machine-id at path, or
// "unavailable". The hash identifies the machine across exports without
// revealing its machine-id.
func machineID(path string) string {
	if path == "" {
		path = "/etc/machine-id"
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) == "" {
		return "unavailable"
	}
	sum := sha256.Sum256([]byte("devex-inventory:" + strings.TrimSpace(string(data))))
	return hex.EncodeToString(sum[:])[:16]
}

func machine(options Options) Machine {
	result := Machine{ID: machineID(options.MachineIDPath), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if options.IncludeHostname {
		result.Hostname, _ = os.Hostname()
	}
	return result
}

// NativeQuery asks the package manager. It reports a package as absent only
// when the manager says so; a missing executable, a daemon or permission
// failure or any other error is returned so the item stays unknown.
func NativeQuery(ctx context.Context, manager, pkg string) (bool, string, error) {
	if pkg == "" || strings.HasPrefix(pkg, "-") {
		return false, "", fmt.Errorf("invalid package name %q", pkg)
	}
	res, err := installers.QueryPackageResult(ctx, manager, sdk.CommandIsInstalled, pkg)
	if err != nil {
		return false, "", err
	}
	switch res.Status {
	case sdk.StatusInstalled, sdk.StatusAlreadyInstalled:
		return true, res.Version, nil
	case sdk.StatusNotInstalled:
		return false, "", nil
	default:
		return false, "", fmt.Errorf("unexpected %s query status %q", manager, res.Status)
	}
}
