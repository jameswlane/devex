package types

import (
	"maps"
	"slices"
	"strings"
)

// The ways Docker Desktop on Windows can run Linux containers, as its installer
// names them.
const (
	BackendDockerVMM = "docker-vmm"
	BackendWSL2      = "wsl-2"
	BackendHyperV    = "hyper-v"
	// BackendNone means that the user chose not to install Docker Desktop. It is
	// an answer to a question and never saved.
	BackendNone = "none"
)

// DockerBackends lists the backends a configuration can name.
var DockerBackends = []string{BackendDockerVMM, BackendWSL2, BackendHyperV}

// The catalog applications that a backend needs first. Each is an item of its
// own, so the plan names it and the user can undo it.
const (
	appWSL                 = "WSL"
	appHypervisorPlatform  = "Windows Hypervisor Platform"
	dockerBackendFlag      = "--backend="
	dockerForThisUserFlag  = "--user"
	vendorInstallArguments = "install_args"
	vendorUpgradeArguments = "upgrade_args"
)

// TakesDockerBackend reports whether app installs Docker Desktop on Windows.
func (app CrossPlatformApp) TakesDockerBackend() bool {
	return catalogOS == "windows" && app.SelectedOption().SystemRequirements.DockerDesktop
}

// withDockerBackend makes opt install Docker Desktop with backend.
func withDockerBackend(opt InstallOption, backend string) InstallOption {
	opt.SystemRequirements.DesktopBackend = backend
	if backend == "" || backend == BackendNone {
		return opt
	}
	vendor := opt.Provider == InstallMethodVendor
	switch {
	case backend == BackendWSL2:
		opt.DependsOn = unionStrings(opt.DependsOn, []string{appWSL})
	case backend == BackendDockerVMM && vendor:
		// For all users, Docker's installer turns the features on itself.
		opt.DependsOn = unionStrings(opt.DependsOn, []string{appHypervisorPlatform})
	}
	opt.Config = maps.Clone(opt.Config)
	if !vendor {
		// The plugin's own default, which released plugins don't take by name.
		delete(opt.Config, "backend")
		if backend != BackendWSL2 {
			opt.Config["backend"] = backend
		}
		return opt
	}
	for _, key := range []string{vendorInstallArguments, vendorUpgradeArguments} {
		if args, ok := opt.Config[key].([]any); ok {
			// An upgrade without the argument keeps the one Docker Desktop uses.
			opt.Config[key] = backendArguments(args, backend, key == vendorInstallArguments)
		}
	}
	if backend == BackendHyperV {
		opt.Scope = "system" // Docker doesn't offer it for one account
	}
	return opt
}

// KeepingScope returns opt for the copy that is installed with scope, which an
// upgrade can't change. Docker's installer takes its scope as an argument.
func (opt InstallOption) KeepingScope(scope string) InstallOption {
	opt.Scope = scope
	args, ok := opt.Config[vendorUpgradeArguments].([]any)
	if scope == "system" && ok && opt.SystemRequirements.DockerDesktop {
		opt.Config = maps.Clone(opt.Config)
		opt.Config[vendorUpgradeArguments] = slices.DeleteFunc(slices.Clone(args), func(arg any) bool { return arg == dockerForThisUserFlag })
	}
	return opt
}

func backendArguments(list []any, backend string, required bool) []any {
	args := slices.Clone(list)
	for i, arg := range args {
		if text, ok := arg.(string); ok && strings.HasPrefix(text, dockerBackendFlag) {
			args[i] = dockerBackendFlag + backend
			required = false
		}
	}
	if required {
		args = append(args, dockerBackendFlag+backend)
	}
	return slices.DeleteFunc(args, func(arg any) bool { return backend == BackendHyperV && arg == dockerForThisUserFlag })
}
