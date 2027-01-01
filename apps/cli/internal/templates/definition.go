package templates

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func fillDefinition(source *types.AppConfig, ctx EvaluationContext) (*types.AppConfig, error) {
	app := mapDefinition(source, func(s string) string { return interpolateString(s, ctx) })
	var err error
	app.InstallCommand, err = definitionCommand(app.InstallMethod, source.InstallCommand, ctx)
	if err != nil {
		return nil, fmt.Errorf("install command of %s: %w", app.Name, err)
	}
	app.UninstallCommand, err = definitionCommand(removalCommandMethod(app.InstallMethod), source.UninstallCommand, ctx)
	if err != nil {
		return nil, fmt.Errorf("uninstall command of %s: %w", app.Name, err)
	}
	if err := checkPackages(app, source.Packages); err != nil {
		return nil, fmt.Errorf("packages of %s: %w", app.Name, err)
	}
	original, _ := source.ProviderConfig["options"].(map[string]any)
	options, _ := app.ProviderConfig["options"].(map[string]any)
	for _, key := range providerCommandKeys(app.InstallMethod) {
		if command, ok := original[key].(string); ok && options != nil {
			options[key], err = definitionCommand(app.InstallMethod, command, ctx)
			if err != nil {
				return nil, fmt.Errorf("provider %s of %s: %w", key, app.Name, err)
			}
		}
	}
	return app, nil
}

// Script downloads run the uninstall command in the host shell.
func removalCommandMethod(method string) string {
	if providers.Policy(method).ScriptDownload {
		return "script"
	}
	return method
}

func providerCommandKeys(method string) []string {
	if method == types.InstallMethodPlugin {
		return []string{"command", "uninstall_command", "upgrade_command"}
	}
	return []string{"command"}
}

func definitionCommand(method, command string, ctx EvaluationContext) (string, error) {
	if !interpolationPattern.MatchString(command) {
		return command, nil
	}
	if method == "script" {
		if err := checkShellText(command); err != nil {
			return "", err
		}
		return interpolateString(command, ctx), nil
	}
	// Remove whitespace inside expressions so they stay together during
	// splitting. Only the author of the template can introduce more words.
	words, err := types.SplitInstallCommand(method, interpolationPattern.ReplaceAllString(command, "{{$1}}"))
	if err != nil {
		return "", err
	}
	for i, word := range words {
		words[i] = interpolateString(word, ctx)
		if err := checkOption(word, words[i]); err != nil {
			return "", err
		}
	}
	return types.JoinCommandWords(words), nil
}

// checkPackages checks the filled packages of app against their source. The
// packages of a script without a command are its shell text.
func checkPackages(app *types.AppConfig, source []string) error {
	for i, text := range source {
		check := checkOption(text, app.Packages[i])
		if app.InstallMethod == "script" {
			check = checkShellText(text)
		}
		if check != nil {
			return check
		}
	}
	return nil
}

// checkOption refuses a word that only its value turns into an option. Only the
// author of the template can write one.
func checkOption(word, value string) error {
	if strings.HasPrefix(word, "{{") && word != value && strings.HasPrefix(value, "-") {
		return fmt.Errorf("the value of %s starts with \"-\", so the installer would read it as an option", word)
	}
	return nil
}

// checkShellText refuses values that the shell could read as code. DevEx sets
// the system facts itself, so they are safe.
func checkShellText(text string) error {
	for _, match := range interpolationPattern.FindAllStringSubmatch(text, -1) {
		if !strings.HasPrefix(match[1], "system.") {
			return fmt.Errorf("shell text cannot contain %s, because the shell could run its value as code. Use a shell step with args instead", match[0])
		}
	}
	return nil
}

// checkDefinition refuses expressions where filling them in is not safe.
func checkDefinition(app *types.AppConfig, inputs map[string]TemplateInput) error {
	shellText := map[string][]string{"shell_updates": app.ShellUpdates}
	for name, hooks := range map[string][]types.InstallCommand{"pre_install": app.PreInstall, "post_install": app.PostInstall} {
		for _, hook := range hooks {
			shellText[name] = append(shellText[name], hook.Shell)
			for key, value := range hook.ShellInit {
				shellText[name] = append(shellText[name], key, value)
			}
			for key, value := range hook.Alias {
				shellText[name] = append(shellText[name], key, value)
			}
		}
	}
	if app.InstallMethod == "script" {
		shellText["install_command"] = []string{app.InstallCommand}
		shellText["packages"] = app.Packages
	}
	if removalCommandMethod(app.InstallMethod) == "script" {
		shellText["uninstall_command"] = []string{app.UninstallCommand}
	}
	for _, field := range slices.Sorted(maps.Keys(shellText)) {
		for _, text := range shellText[field] {
			if err := checkShellText(text); err != nil {
				return fmt.Errorf("definition %s: %w", field, err)
			}
		}
	}
	public := *app
	public.InstallCommand, public.ProviderConfig = "", nil
	return checkPublicText(reflect.ValueOf(public), inputs)
}

// checkPublicText refuses sensitive inputs in names, paths and other text that
// DevEx saves and writes to its log.
func checkPublicText(value reflect.Value, inputs map[string]TemplateInput) error {
	var err error
	mapTemplateStrings(value, func(text string) string {
		for _, match := range interpolationPattern.FindAllStringSubmatch(text, -1) {
			if name, ok := strings.CutPrefix(match[1], "inputs."); ok && inputs[name].Sensitive && err == nil {
				err = fmt.Errorf("input %q is sensitive, so an application can use it only in args, install_command and provider_config. DevEx saves and logs the other fields", name)
			}
		}
		return text
	})
	return err
}

// mapDefinition copies the typed fields and the arbitrary provider tree.
// Use the same walk for expansion and redaction so they cover the same strings.
func mapDefinition(app *types.AppConfig, transform func(string) string) *types.AppConfig {
	out := new(types.AppConfig)
	reflect.ValueOf(out).Elem().Set(mapTemplateStrings(reflect.ValueOf(app).Elem(), transform))
	return out
}

func mapTemplateStrings(v reflect.Value, transform func(string) string) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.String:
		return reflect.ValueOf(transform(v.String())).Convert(t)
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		for i := 0; i < v.NumField(); i++ {
			if out.Field(i).CanSet() {
				out.Field(i).Set(mapTemplateStrings(v.Field(i), transform))
			}
		}
		return out
	case reflect.Interface, reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return v
		}
	default:
		return v
	}
	switch v.Kind() {
	case reflect.Pointer:
		out := reflect.New(t.Elem())
		out.Elem().Set(mapTemplateStrings(v.Elem(), transform))
		return out
	case reflect.Map:
		out := reflect.MakeMapWithSize(t, v.Len())
		for iter := v.MapRange(); iter.Next(); {
			out.SetMapIndex(mapTemplateStrings(iter.Key(), transform), mapTemplateStrings(iter.Value(), transform))
		}
		return out
	case reflect.Slice:
		out := reflect.MakeSlice(t, v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(mapTemplateStrings(v.Index(i), transform))
		}
		return out
	default:
		return mapTemplateStrings(v.Elem(), transform)
	}
}
