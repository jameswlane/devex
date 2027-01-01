package agentapi

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type fileClaim struct {
	path    string
	apps    []string
	sources []string
}

func fileClaims(apps []types.CrossPlatformApp) []*fileClaim {
	var claims []*fileClaim
	index := map[string]*fileClaim{}
	for _, app := range apps {
		add := func(path, source string) {
			key := configfiles.FileKey(path)
			c := index[key]
			if c == nil {
				c = &fileClaim{path: path}
				index[key] = c
				claims = append(claims, c)
			}
			if !slices.Contains(c.apps, app.Name) {
				c.apps = append(c.apps, app.Name)
			}
			if src := configfiles.FileKey(source); !slices.Contains(c.sources, src) {
				c.sources = append(c.sources, src)
			}
		}
		visitCopies(app.SelectedOption(), add)
	}
	return claims
}

func visitCopies(opt types.InstallOption, add func(string, string)) {
	for _, file := range opt.ConfigFiles {
		add(file.Destination, file.Source)
	}
	for _, hook := range slices.Concat(opt.Hooks.PreInstall, opt.Hooks.PostInstall) {
		if hook.Copy != nil {
			add(hook.Copy.Destination, hook.Copy.Source)
		}
	}
	// Theme selection happens during installation. Any offered theme can write.
	for _, theme := range opt.Themes {
		for _, file := range theme.Files {
			add(file.Destination, file.Source)
		}
	}
}

func FilterFiles(apps []types.CrossPlatformApp, choices []channels.ConflictChoice, repo types.Repository) ([]types.CrossPlatformApp, []string) {
	var warnings []string
	if len(choices) == 0 {
		return apps, nil
	}
	apps = slices.Clone(apps)
	for _, c := range choices {
		if c.File == "" || !keepsFile(c, apps, repo) {
			continue
		}
		warnings = append(warnings, omitOtherCopies(apps, c)...)
	}
	if len(warnings) > 0 {
		apps = slices.DeleteFunc(apps, func(app types.CrossPlatformApp) bool {
			if app.SelectedOption().CheckConfigMethod() == nil {
				return false
			}
			warnings = append(warnings, fmt.Sprintf("Skipped %s: no configuration remains to apply.", app.Name))
			return true
		})
	}
	return apps, warnings
}

func omitOtherCopies(apps []types.CrossPlatformApp, c channels.ConflictChoice) []string {
	var warnings []string
	key := configfiles.FileKey(c.File)
	for i, app := range apps {
		if strings.EqualFold(app.Name, c.Keep) || !writesFile(app, key) {
			continue
		}
		apps[i] = withoutFile(app, key)
		warnings = append(warnings, fmt.Sprintf("Left out %s's copy of %s: conflict_choices keeps %s's copy.", app.Name, c.File, c.Keep))
	}
	return warnings
}

// keepsFile reports whether the chosen application really supplies the file:
// its option in this plan writes it, or an earlier run installed it. Without
// that, leaving out the other copies would leave no copy at all.
func keepsFile(c channels.ConflictChoice, apps []types.CrossPlatformApp, repo types.Repository) bool {
	i := slices.IndexFunc(apps, func(app types.CrossPlatformApp) bool { return strings.EqualFold(app.Name, c.Keep) })
	if i < 0 {
		return channels.InstalledChannelForApp(repo, types.CrossPlatformApp{Name: c.Keep}) != ""
	}
	return writesFile(apps[i], configfiles.FileKey(c.File))
}

func writesFile(app types.CrossPlatformApp, key string) bool {
	found := false
	visitCopies(app.SelectedOption(), func(path, _ string) { found = found || configfiles.FileKey(path) == key })
	return found
}

func withoutFile(app types.CrossPlatformApp, key string) types.CrossPlatformApp {
	app = app.Clone()
	omit := func(file types.ConfigFile) bool { return configfiles.FileKey(file.Destination) == key }
	omitHook := func(h types.InstallCommand) bool {
		return h.Copy != nil && configfiles.FileKey(h.Copy.Destination) == key
	}
	filter := func(files *[]types.ConfigFile, hooks *types.Hooks, themes []types.Theme) {
		*files = slices.DeleteFunc(*files, omit)
		hooks.PreInstall = slices.DeleteFunc(hooks.PreInstall, omitHook)
		hooks.PostInstall = slices.DeleteFunc(hooks.PostInstall, omitHook)
		for i := range themes {
			themes[i].Files = slices.DeleteFunc(slices.Clone(themes[i].Files), omit)
		}
	}
	// Materialize inheritance before filtering. An empty option otherwise
	// falls back to the application's mappings and resurrects a copy.
	selected := app.SelectedOption()
	for i, opt := range app.Install {
		opt = app.ResolvedOption(opt).Clone()
		if selected.OptionID() == opt.OptionID() {
			filter(&opt.ConfigFiles, &opt.Hooks, opt.Themes)
		}
		app.Install[i] = opt
	}
	app.ConfigFiles = nil
	app.Hooks = types.Hooks{}
	app.Themes = nil
	return app
}

func changedCopies(before, after []types.CrossPlatformApp) []string {
	remaining := map[string][]string{}
	for _, f := range fileClaims(after) {
		remaining[configfiles.FileKey(f.path)] = f.apps
	}
	var changes []string
	for _, f := range fileClaims(before) {
		if len(f.apps) < 2 || len(f.sources) < 2 {
			continue
		}
		writers := remaining[configfiles.FileKey(f.path)]
		switch len(writers) {
		case 0:
			changes = append(changes, "leave "+f.path+" unchanged")
		case 1:
			changes = append(changes, fmt.Sprintf("use %s's copy of %s", writers[0], f.path))
		}
	}
	return changes
}
