package templates

import (
	"fmt"
	"reflect"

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
	}
	return types.JoinCommandWords(words), nil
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
