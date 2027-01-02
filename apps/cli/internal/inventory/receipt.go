package inventory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// receiptPrefix keys the receipt DevEx writes for an application it installs.
const receiptPrefix = "installed-app-receipt:"

// ReceiptKey is the datastore key of an application's install receipt.
func ReceiptKey(name string) string {
	return receiptPrefix + strings.ToLower(strings.TrimSpace(name))
}

// Receipt records what DevEx installed, as the native package manager
// reported it right after the install.
type Receipt struct {
	// RepositoryAdded is true only if the release package was absent before installation.
	RepositoryAdded bool     `json:"repository_added,omitempty"`
	Manager         string   `json:"manager"`
	Channel         string   `json:"channel,omitempty"`
	Packages        []string `json:"packages"`
	Version         string   `json:"version,omitempty"`
	// Checksum is the one the download was checked against, as "sha256:<hex>"
	// or "sha512:<hex>".
	Checksum    string    `json:"checksum,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
	// MachineID is the salted machine hash Machine.ID reports, so records
	// copied from another machine can be recognized.
	MachineID string `json:"machine_id"`
	ManagedBy string `json:"managed_by"`
}

// Writer is the part of the DevEx datastore Record writes.
type Writer interface {
	Set(key, value string) error
}

// RecordOptions configures Record; zero values use the native query, the
// current time and /etc/machine-id.
type RecordOptions struct {
	RepositoryAdded bool
	Query           Query
	Now             func() time.Time
	MachineIDPath   string
	Checksum        string
}

// Record writes the install receipt for an application DevEx just installed.
// A package manager that cannot be queried leaves the version empty; only a
// canceled context or a datastore failure is an error.
func Record(ctx context.Context, repo Writer, app types.CrossPlatformApp, options RecordOptions) error {
	if options.Query == nil {
		options.Query = NativeQuery
	}
	if options.Now == nil {
		options.Now = time.Now
	}
	opt := app.SelectedOption()
	item := Item{Name: app.Name, Manager: "unknown", Packages: []string{}, State: StateUnknown}
	if opt.Provider != "" {
		item.Manager = opt.Provider
	}
	if err := inspect(ctx, &item, opt, options.Query); err != nil {
		return err
	}
	receipt := Receipt{
		RepositoryAdded: options.RepositoryAdded,
		Manager:         item.Manager, Channel: opt.OptionID(), Packages: item.Packages, InstalledAt: options.Now().UTC(),
		MachineID: machineID(options.MachineIDPath), ManagedBy: "devex", Checksum: options.Checksum,
	}
	if item.State == StateInstalled {
		receipt.Version = item.Version
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if err := repo.Set(ReceiptKey(app.Name), string(data)); err != nil {
		return fmt.Errorf("record install receipt for %s: %w", app.Name, err)
	}
	return nil
}

type missingRepositoriesKey struct{}

// BeforeInstall checks release packages before a shared package transaction
// can install them. A failed query never grants ownership.
func BeforeInstall(ctx context.Context, apps []types.CrossPlatformApp) context.Context {
	var missing map[string]bool
	for _, app := range apps {
		if app.ThirdPartyRepository == nil {
			continue
		}
		opt := app.SelectedOption()
		packages := opt.Packages()
		if len(packages) != 1 {
			continue
		}
		present, _, err := NativeQuery(ctx, opt.Provider, packages[0])
		if err == nil && !present {
			if missing == nil {
				missing = make(map[string]bool)
			}
			missing[app.Name] = true
		}
	}
	if missing == nil {
		return ctx
	}
	return context.WithValue(ctx, missingRepositoriesKey{}, missing)
}

func repositoryAdded(ctx context.Context, repo ReceiptGetter, app types.CrossPlatformApp) bool {
	if app.ThirdPartyRepository == nil {
		return false
	}
	missing, _ := ctx.Value(missingRepositoriesKey{}).(map[string]bool)
	if missing[app.Name] {
		return true
	}
	receipt, ok := ReadReceipt(repo, app.Name)
	return ok && receipt.RepositoryAdded && slices.Equal(receipt.Packages, app.SelectedOption().Packages())
}

// RegisterInstalled writes the tracking row, saved CrossPlatformApp definition,
// and inventory receipt for an installed application. A receipt failure is
// passed to onReceiptError (when non-nil) rather than failing registration.
func RegisterInstalled(ctx context.Context, repo types.Repository, app types.CrossPlatformApp, onReceiptError func(error)) error {
	if repo == nil {
		return nil
	}
	if existing, lookupErr := repo.GetApp(app.Name); lookupErr != nil || existing == nil {
		if err := repo.AddApp(app.Name); err != nil {
			return err
		}
	}
	// The receipt is still written when saving the definition fails, so
	// inventory sees the install; the definition error is returned so the
	// lifecycle stays unfinished and a retry can repair it.
	key := "installed-app-definition:" + strings.ToLower(strings.TrimSpace(app.Name))
	definitionErr := shellrc.Register(app.Name, declaredShellLines(repo, key))
	// The replaced definition stays until its lines are recorded, for the retry.
	if definitionErr == nil {
		if data, err := json.Marshal(app); err != nil {
			definitionErr = err
		} else if err := repo.Set(key, string(data)); err != nil {
			definitionErr = err
		}
	}
	provider := app.SelectedOption().Provider
	checksum, downloaded := installers.TakeInstalledChecksum(provider, app.Name)
	if !downloaded {
		// Nothing was downloaded, so the recorded file is still the installed one.
		if receipt, ok := ReadReceipt(repo, app.Name); ok && receipt.Manager == provider {
			checksum = receipt.Checksum
		}
	}
	if err := Record(ctx, repo, app, RecordOptions{Checksum: checksum, RepositoryAdded: repositoryAdded(ctx, repo, app)}); err != nil && onReceiptError != nil {
		onReceiptError(err)
	}
	return definitionErr
}

// RecordUpgrade refreshes the receipt of an application that a plugin upgraded
// from a download checked against checksum, which may be empty. An application
// without a receipt was not installed by DevEx and gets none.
func RecordUpgrade(ctx context.Context, repo types.Repository, app types.CrossPlatformApp, checksum string) error {
	if repo == nil {
		return nil
	}
	receipt, ok := ReadReceipt(repo, app.Name)
	if !ok {
		return nil
	}
	return Record(ctx, repo, app, RecordOptions{Checksum: checksum, RepositoryAdded: receipt.RepositoryAdded})
}

// declaredShellLines returns the startup lines of the definition saved at key.
func declaredShellLines(repo ReceiptGetter, key string) shellrc.Actions {
	var app types.CrossPlatformApp
	if data, err := repo.Get(key); err != nil || data == "" || json.Unmarshal([]byte(data), &app) != nil {
		return shellrc.Actions{}
	}
	config := app.ToLegacyAppConfig()
	return shellrc.Declared(slices.Concat(config.PreInstall, config.PostInstall))
}

// ReceiptGetter is the minimal datastore interface ReadReceipt needs.
type ReceiptGetter interface {
	Get(key string) (string, error)
}

// ReadReceipt reads and decodes the install receipt recorded for name.
func ReadReceipt(repo ReceiptGetter, name string) (Receipt, bool) {
	if repo == nil {
		return Receipt{}, false
	}
	data, err := repo.Get(ReceiptKey(name))
	if err != nil || data == "" {
		return Receipt{}, false
	}
	var receipt Receipt
	if json.Unmarshal([]byte(data), &receipt) != nil {
		return Receipt{}, false
	}
	return receipt, true
}

func readReceipt(repo Reader, name string) (Receipt, bool) {
	return ReadReceipt(repo, name)
}

// compareReceipt fills the recorded fields of an item and reports drift
// between the receipt and the machine: a different installed version, or a
// receipt written on another machine.
func compareReceipt(repo Reader, item *Item, currentMachine string) []Drift {
	receipt, ok := readReceipt(repo, item.Name)
	if !ok {
		return nil
	}
	item.RecordedVersion, item.RecordedChecksum = receipt.Version, receipt.Checksum
	if !receipt.InstalledAt.IsZero() {
		installedAt := receipt.InstalledAt
		item.InstalledAt = &installedAt
	}
	var drift []Drift
	if receipt.MachineID != "" && receipt.MachineID != "unavailable" && currentMachine != "unavailable" && receipt.MachineID != currentMachine {
		drift = append(drift, Drift{App: item.Name, Kind: "host_changed", Detail: "recorded on another machine (" + receipt.MachineID + "); the DevEx records were copied or restored here"})
	}
	if item.State == StateInstalled && receipt.Version != "" && item.Version != "" && item.Version != receipt.Version {
		drift = append(drift, Drift{App: item.Name, Kind: "changed", Detail: "version " + receipt.Version + " was installed by DevEx; " + item.Manager + " now reports " + item.Version})
	}
	return drift
}
