package tui

import (
	"context"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// batchRunState is shared by all apps in one installation run so batched
// provider work is not repeated per app.
type batchRunState struct {
	mu                 sync.Mutex
	preinstalled       map[string]bool
	batchInstalled     map[string]bool
	batchErrors        map[string]error
	refreshedProviders map[string]bool
	unansweredWarnings []unansweredPluginWarning
}

func (s *batchRunState) mark(set *map[string]bool, key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if *set == nil {
		*set = make(map[string]bool)
	}
	(*set)[key] = true
}

func (s *batchRunState) has(set map[string]bool, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return set[key]
}

func (s *batchRunState) setError(key string, err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.batchErrors == nil {
		s.batchErrors = make(map[string]error)
	}
	s.batchErrors[key] = err
}

func (s *batchRunState) errorFor(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.batchErrors[key]
}

// settled reports whether name already has a package outcome (preinstalled,
// installed by an earlier batch / unfinished-present skip, or failed in a
// batch) and must be left out of subsequent package batch candidates.
func (s *batchRunState) settled(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preinstalled[name] || s.batchInstalled[name] || s.batchErrors[name] != nil
}

// PackageBatch reports what PreparePackageBatch did for each app.
type PackageBatch struct {
	// Preinstalled holds apps whose packages were all installed before the run.
	Preinstalled map[string]bool
	// BatchInstalled holds apps whose packages the shared transaction installed.
	// Their own install step is skipped; config files and hooks still run.
	BatchInstalled map[string]bool
	// BatchErrors holds per-app errors reported by a batched provider operation.
	BatchErrors map[string]error
	// RefreshedProviders holds providers whose package lists were already
	// refreshed up front in this run so per-app installs pass skip_update: true.
	RefreshedProviders map[string]bool
}

// PreparePackageBatch runs the TUI's package batch planner without a TUI, so
// unattended installs get the same batched provider transactions. A failed
// transport call leaves BatchInstalled empty so each app installs on its own.
// Apps whose installer plugin is unavailable stay out of the batch so they
// fail on their own, as before.
func PreparePackageBatch(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings) (PackageBatch, error) {
	available := make([]types.CrossPlatformApp, 0, len(apps))
	for _, app := range apps {
		opt := app.SelectedOption()
		// Keep Linux Docker apps when dockerd exists so preparePackageRun can
		// repair the daemon via package-manager-docker even if the catalog
		// provider plugin is absent.
		if installers.UsesStructuredProviderItem(ctx, opt.Provider, opt.Config) && (!installers.IsLinuxDockerOption(opt) || !installers.DockerDaemonPresent()) {
			if !installers.IsInstallerSupported(ctx, opt.Provider) {
				continue
			}
		}
		available = append(available, app)
	}
	available, err := policyBatchable(ctx, available, settings.HomeDir)
	if err != nil {
		return PackageBatch{}, err
	}
	si := NewStreamingInstaller(nil, repo, ctx, settings)
	defer si.cancel()
	err = si.preparePackageRun(ctx, apps, available, settings.HomeDir)
	si.batch.mu.Lock()
	defer si.batch.mu.Unlock()
	for _, w := range si.batch.unansweredWarnings {
		installers.WarnUnansweredPluginOnce(tuiErrWriter, w.key, w.message)
	}
	batchErrors := make(map[string]error, len(si.batch.batchErrors))
	for name, batchErr := range si.batch.batchErrors {
		batchErrors[name] = batchErr
	}
	return PackageBatch{
		Preinstalled:       copySet(si.batch.preinstalled),
		BatchInstalled:     copySet(si.batch.batchInstalled),
		BatchErrors:        batchErrors,
		RefreshedProviders: copySet(si.batch.refreshedProviders),
	}, err
}

func copySet(set map[string]bool) map[string]bool {
	result := make(map[string]bool, len(set))
	for key, value := range set {
		result[key] = value
	}
	return result
}
