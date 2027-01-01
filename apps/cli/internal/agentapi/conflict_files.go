package agentapi

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type fileClaim struct {
	path    string
	apps    []string
	sources []string
}

func fileClaims(apps []types.CrossPlatformApp, records channels.RecordReader) []*fileClaim {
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
		visitCopies(app, records, add)
	}
	return claims
}

// visitCopies passes add the destination and source of each file that
// installing app writes.
func visitCopies(app types.CrossPlatformApp, records channels.RecordReader, add func(string, string)) {
	opt := app.SelectedOption()
	for _, file := range opt.ConfigFiles {
		add(file.Destination, file.Source)
	}
	for _, hook := range slices.Concat(opt.Hooks.PreInstall, opt.Hooks.PostInstall) {
		if hook.Copy != nil {
			add(hook.Copy.Destination, hook.Copy.Source)
		}
	}
	for _, file := range appliedTheme(app.Name, opt.Themes, records).Files {
		add(file.Destination, file.Source)
	}
}

// appliedTheme returns the theme that this run applies: the saved global
// theme, or else the one applied to this application before. It applies none
// when the application offers neither, or when the run isn't interactive.
func appliedTheme(name string, themes []types.Theme, records channels.RecordReader) types.Theme {
	if records == nil || !interaction.IsInteractiveMode() {
		return types.Theme{}
	}
	for _, key := range []string{"global_theme", "app_theme_" + name} {
		saved, err := records.Get(key)
		if err != nil || saved == "" {
			continue
		}
		if i := slices.IndexFunc(themes, func(theme types.Theme) bool { return theme.Name == saved }); i >= 0 {
			return themes[i]
		}
	}
	return types.Theme{}
}

// FilterFiles leaves out the copies of a shared file that the saved choices
// don't keep. Known has the definitions of the applications outside apps.
func FilterFiles(apps []types.CrossPlatformApp, choices []channels.ConflictChoice, known []types.CrossPlatformApp, records channels.RecordReader) ([]types.CrossPlatformApp, []string) {
	var warnings []string
	if len(choices) == 0 {
		return apps, nil
	}
	apps = slices.Clone(apps)
	for _, c := range choices {
		if c.File == "" || !keepsFile(c, apps, known, records) {
			continue
		}
		warnings = append(warnings, omitOtherCopies(apps, c, records)...)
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

func omitOtherCopies(apps []types.CrossPlatformApp, c channels.ConflictChoice, records channels.RecordReader) []string {
	var warnings []string
	key := configfiles.FileKey(c.File)
	for i, app := range apps {
		if strings.EqualFold(app.Name, c.Keep) || !writesFile(app, key, records) {
			continue
		}
		apps[i] = withoutFile(app, key)
		warnings = append(warnings, fmt.Sprintf("Left out %s's copy of %s: conflict_choices keeps %s's copy.", app.Name, c.File, c.Keep))
	}
	return warnings
}

// keepsFile reports whether the chosen application really supplies the file:
// its option in this plan writes it, or the option that an earlier run
// installed does. Without that, leaving out the other copies would leave no
// copy at all.
func keepsFile(c channels.ConflictChoice, apps, known []types.CrossPlatformApp, records channels.RecordReader) bool {
	key := configfiles.FileKey(c.File)
	chosen := func(app types.CrossPlatformApp) bool { return strings.EqualFold(app.Name, c.Keep) }
	if i := slices.IndexFunc(apps, chosen); i >= 0 {
		return writesFile(apps[i], key, records)
	}
	app := types.CrossPlatformApp{Name: c.Keep}
	if i := slices.IndexFunc(known, chosen); i >= 0 {
		app = known[i]
	}
	if channels.InstalledChannelForApp(records, app) == "" {
		return false
	}
	installed, err := channels.InstalledDefinition(records, app)
	return err == nil && writesFile(installed, key, records)
}

func writesFile(app types.CrossPlatformApp, key string, records channels.RecordReader) bool {
	found := false
	visitCopies(app, records, func(path, _ string) { found = found || configfiles.FileKey(path) == key })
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

func changedCopies(before, after []types.CrossPlatformApp, records channels.RecordReader) []string {
	remaining := map[string][]string{}
	for _, f := range fileClaims(after, records) {
		remaining[configfiles.FileKey(f.path)] = f.apps
	}
	var changes []string
	for _, f := range fileClaims(before, records) {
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
