package types

// InstallMethodVendor installs the file that an application's vendor publishes
// for macOS or Windows. Its plugin asks for administrator rights itself, for the
// vendor's installer only, and says in its notes when it does.
const InstallMethodVendor = "vendor"

// StatesItsChanges reports whether the provider's plugin says for each
// application what it changes, with which rights and why, so a plan shows that.
func (opt InstallOption) StatesItsChanges() bool {
	return opt.Provider == InstallMethodVendor || opt.Provider == InstallMethodWindowsFeature
}
