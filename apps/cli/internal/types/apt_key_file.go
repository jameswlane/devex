package types

import "strings"

// AptKeyFileRootField is the field of an apt source that tells the plugin
// which configuration folder its key_file is relative to. Only DevEx sets it:
// a configuration that could choose it could name any file on the computer.
const AptKeyFileRootField = "key_file_root"

// SetAptKeyFileRoot sets the configuration folder for every source of an apt
// section or settings block that has a key_file. It replaces any value the
// configuration itself gives, and an empty root only removes that. Names are
// compared like the plugin reads them, without regard to case.
func SetAptKeyFileRoot(section map[string]any, root string) {
	for name, value := range section {
		if !strings.EqualFold(name, "sources") {
			continue
		}
		sources, _ := value.([]any)
		for _, entry := range sources {
			source, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			hasFile := false
			for field := range source {
				switch {
				case strings.EqualFold(field, AptKeyFileRootField):
					delete(source, field)
				case strings.EqualFold(field, "key_file"):
					hasFile = true
				}
			}
			if hasFile && root != "" {
				source[AptKeyFileRootField] = root
			}
		}
	}
}

// SetAptKeyFileRoot does the same for the apt options of an application.
func (app CrossPlatformApp) SetAptKeyFileRoot(root string) {
	for _, opt := range app.Install {
		if opt.Provider == "apt" {
			SetAptKeyFileRoot(opt.Config, root)
		}
	}
}

// EachAptKeyFile calls replace with the configuration folder and key_file of
// every source of an apt section, and sets both to what it returns.
func EachAptKeyFile(section map[string]any, replace func(root, name string) (string, string)) {
	for key, value := range section {
		sources, _ := value.([]any)
		if !strings.EqualFold(key, "sources") {
			continue
		}
		for _, entry := range sources {
			source, _ := entry.(map[string]any)
			for field, value := range source {
				if name, ok := value.(string); ok && strings.EqualFold(field, "key_file") && name != "" {
					root, _ := source[AptKeyFileRootField].(string)
					source[AptKeyFileRootField], source[field] = replace(root, name)
				}
			}
		}
	}
}
