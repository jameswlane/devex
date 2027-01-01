package types

import "strings"

type installIndex map[string]int

func (index installIndex) addFirst(name string, i int) {
	if _, taken := index[name]; name != "" && !taken {
		index[name] = i
	}
}

func installKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// InstallLookup resolves names and install commands before slugs, even when
// the matching application is unavailable on this host. Selection decides
// whether to report or skip those applications.
func InstallLookup(apps []CrossPlatformApp) func(string) (CrossPlatformApp, bool) {
	exact, unsupported := installIndex{}, installIndex{}
	slugs, otherSlugs := installIndex{}, installIndex{}
	for i, app := range apps {
		if app.IsSupported() {
			exact[installKey(app.Name)] = i
			if cmd := app.SelectedOption().InstallCommand(); cmd != "" {
				exact[installKey(cmd)] = i
			}
			slugs.addFirst(AppSlug(app.Name), i)
			continue
		}
		unsupported[installKey(app.Name)] = i
		for _, opt := range app.Install {
			unsupported.addFirst(installKey(opt.InstallCommand()), i)
		}
		otherSlugs.addFirst(AppSlug(app.Name), i)
	}
	return func(name string) (CrossPlatformApp, bool) {
		k := installKey(name)
		if i, ok := exact[k]; ok {
			return apps[i], true
		}
		if i, ok := unsupported[k]; ok {
			return apps[i], true
		}
		slug := AppSlug(name)
		if i, ok := slugs[slug]; ok {
			return apps[i], true
		}
		if i, ok := otherSlugs[slug]; ok {
			return apps[i], true
		}
		return CrossPlatformApp{}, false
	}
}
