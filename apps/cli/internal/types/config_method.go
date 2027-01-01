package types

import "fmt"

// InstallMethodConfig installs no package. It only applies the config_files and
// hooks of its option, on every platform, and an uninstall takes them back.
const InstallMethodConfig = "config"

// InstallsWithoutPlugin reports whether the CLI carries out method itself and
// sends no plugin a request: script runs the option's shell command, and config
// has nothing to install.
func InstallsWithoutPlugin(method string) bool {
	return method == "script" || method == InstallMethodConfig
}

// errNothingToApply reports a config option that does nothing.
var errNothingToApply = fmt.Errorf("provider %s installs no package, so it needs config_files or hooks", InstallMethodConfig)

// CheckConfigMethod refuses a config option that has nothing to apply. opt must
// have the application's defaults. Themes don't count: only the TUI applies them.
func (opt InstallOption) CheckConfigMethod() error {
	if opt.Provider != InstallMethodConfig {
		return nil
	}
	if len(opt.ConfigFiles) == 0 && opt.Hooks.IsEmpty() {
		return errNothingToApply
	}
	return nil
}
