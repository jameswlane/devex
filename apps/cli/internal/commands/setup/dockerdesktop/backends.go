package dockerdesktop

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Backend is one way for Docker Desktop on Windows to run Linux containers.
type Backend struct {
	Name, Title string
	// Effect says what it is and what it changes on this computer.
	Effect string
}

// BackendCheck names the check that fails while nobody chose a backend.
const BackendCheck = "backend"

// BackendQuestion introduces the choice between backends.
const BackendQuestion = "Docker Desktop runs Linux containers, so it needs one of these on this PC:"

var backendTitles = map[string]string{types.BackendDockerVMM: "Docker VMM", types.BackendWSL2: "WSL 2", types.BackendHyperV: "Hyper-V"}

// InstallNotes says what Docker's installer sets up besides the application,
// which no plugin knows: on Windows it adds Docker Desktop to the programs that
// open at sign-in, and for all users it sets up Hyper-V, whatever the backend.
func InstallNotes(app types.CrossPlatformApp) []string {
	if types.CatalogOS() != "windows" || !app.SelectedOption().SystemRequirements.DockerDesktop {
		return nil
	}
	var notes []string
	if title := backendTitles[app.SelectedOption().SystemRequirements.DesktopBackend]; title != "" {
		notes = append(notes, "Docker Desktop will run Linux containers with "+title+".")
	}
	notes = append(notes, "Docker's installer makes Docker Desktop open each time you sign in to Windows. You can turn that off in Docker Desktop's settings.")
	switch opt := app.SelectedOption(); {
	case opt.SystemRequirements.DesktopBackend == types.BackendHyperV:
		notes = append(notes, "Docker's installer turns on Hyper-V, installs Docker Desktop for all users and adds the account that approves the installation to the docker-users group. "+usersGroup)
	case opt.Provider != types.InstallMethodVendor || opt.Scope == "system":
		notes = append(notes, "Docker's installer installs Docker Desktop for all users, so it also turns on Hyper-V where Windows has it, and adds the account that approves the installation to the docker-users group. "+usersGroup)
	}
	return notes
}

// usersGroup ends the notes about an installation for all users:
// https://docs.docker.com/desktop/setup/install/windows-permission-requirements/
const usersGroup = "When that isn't your own account, an administrator must add yours before you can use the Hyper-V backend. Windows needs a restart when Hyper-V wasn't on yet."

// Backends lists what works on this computer, the recommended one first. The
// list is empty when nothing does, and reason then says why.
func Backends(ctx context.Context, provider string) (backends []Backend, reason string) {
	return host().offered(ctx, provider)
}

func (p probes) offered(ctx context.Context, provider string) (backends []Backend, reason string) {
	facts := p.facts(ctx)
	// Every backend needs these, and only the user can change them.
	for _, check := range []Check{facts.version(), facts.virtualization()} {
		if check.Outcome == Failed {
			return nil, "Docker Desktop can't run on this PC yet. " + check.Message
		}
	}
	if backends, reason = p.usable(ctx, facts, provider); len(backends) == 0 {
		return nil, reason
	}
	for i, backend := range backends {
		if backend.Name == types.BackendWSL2 && p.wsl(ctx).Outcome == Passed {
			backends[i].Effect = "Docker's default. Uses the WSL that this PC already has." + strings.TrimPrefix(backend.Effect, wslEffect)
		}
	}
	return backends, ""
}

// usable leaves out a WSL that is there and can't be used, because the plan
// leaves an existing WSL alone. reason says why no backend is left.
func (p probes) usable(ctx context.Context, facts windowsFacts, provider string) (backends []Backend, reason string) {
	backends, reason = p.backends(facts, provider), noBackend
	i := slices.IndexFunc(backends, func(backend Backend) bool { return backend.Name == types.BackendWSL2 })
	if i < 0 {
		return backends, reason
	}
	for _, check := range p.wslChecks(ctx, facts) {
		if check.Outcome == Failed {
			return slices.Delete(backends, i, i+1), "Docker Desktop can't run on this PC yet. " + check.Message
		}
	}
	return backends, reason
}

const wslEffect = "Docker's default. Installs Windows Subsystem for Linux, without Ubuntu or another distribution, and turns on Virtual Machine Platform. Needs a restart."

// noBackend says why Docker Desktop can't run Linux containers on this PC.
const noBackend = "Docker Desktop can't run on this PC: an organization policy turns off WSL (AllowWSL is 0 in HKLM\\SOFTWARE\\Policies\\WSL), and Docker has no other backend for Windows on Arm."

// backends leaves out Docker VMM on Arm, where Docker doesn't have it, and
// Hyper-V on Arm and on Windows Home, which doesn't have it, and WSL 2 where an
// organization policy denies it.
func (p probes) backends(facts windowsFacts, provider string) []Backend {
	vmm := Backend{types.BackendDockerVMM, backendTitles[types.BackendDockerVMM], "Docker's own virtual machine. No WSL. Turns on two Windows features, Virtual Machine Platform and Windows Hypervisor Platform. May need a restart."}
	wsl := Backend{types.BackendWSL2, backendTitles[types.BackendWSL2], wslEffect}
	hyperV := Backend{types.BackendHyperV, backendTitles[types.BackendHyperV], "Windows' own virtual machines. Turns on Hyper-V, installs Docker Desktop for all users and adds the account that approves the installation to the docker-users group. Needs a restart."}
	state, hasHyperV := facts.Features[hyperVFeature]
	hasHyperV = hasHyperV && state != featureAbsent // its files were removed from this Windows
	if provider != types.InstallMethodVendor && hasHyperV {
		const also = " Docker's installer also turns on Hyper-V, because winget installs it for all users."
		vmm.Effect += also
		wsl.Effect += also
	}
	var all []Backend
	if p.arch != "arm64" {
		all = append(all, vmm)
	}
	if !facts.WSLDenied {
		all = append(all, wsl)
	}
	if p.arch != "arm64" && hasHyperV {
		all = append(all, hyperV)
	}
	return all
}

// backendCheck fails when this computer can't use the backend, or when nobody
// chose one: DevEx adds WSL or a Windows feature only when someone asked for it.
func (p probes) backendCheck(ctx context.Context, facts windowsFacts, provider, backend string) Check {
	const name = BackendCheck
	available, reason := p.usable(ctx, facts, provider)
	names := make([]string, len(available))
	for i, option := range available {
		if option.Name == backend {
			return Check{name, Passed, "Docker Desktop uses " + option.Title + "."}
		}
		names[i] = option.Name
	}
	switch {
	case len(names) == 0:
		return check(name, false, reason)
	case backend == types.BackendHyperV && len(facts.Features) == 0:
		return unknown(name)
	case backend != "":
		return check(name, false, fmt.Sprintf("Docker Desktop can't use %s on this PC. Set backends: {Docker: ...} in your config.yaml to %s.", backend, strings.Join(names, " or ")))
	}
	var text strings.Builder
	text.WriteString(BackendQuestion)
	for _, option := range available {
		fmt.Fprintf(&text, "\n  %s: %s", option.Name, option.Effect)
	}
	fmt.Fprintf(&text, "\nChoose one in a terminal with 'devex install docker', or set backends: {Docker: %s} in your config.yaml.", names[0])
	return Check{name, Failed, text.String()}
}
