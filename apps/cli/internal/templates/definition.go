package templates

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Definitions may contain another tool's templates, such as Docker's
// {{.State.Status}}. Only expand paths that DevEx resolves.
var definitionExpression = regexp.MustCompile(`\{\{\s*((?:inputs|system|resource)\.[^{}\s]+)\s*\}\}`)

func definitionText(text string, ctx EvaluationContext) string {
	return definitionExpression.ReplaceAllStringFunc(text, func(match string) string {
		return interpolateString(match, ctx)
	})
}

func checkDefinitionInputs(action *TemplateAppAction, inputs map[string]TemplateInput) error {
	if action == nil || action.App == nil || action.legacy {
		return nil
	}
	var err error
	mapDefinition(action.App, func(s string) string {
		for _, match := range definitionExpression.FindAllStringSubmatch(s, -1) {
			if name, ok := strings.CutPrefix(match[1], "inputs."); ok {
				if _, known := inputs[name]; !known {
					err = fmt.Errorf("unknown input %q in app.definition", name)
				}
			}
		}
		return s
	})
	return err
}

func fillDefinition(source *types.AppConfig, ctx EvaluationContext) (*types.AppConfig, error) {
	app := mapDefinition(source, func(s string) string { return definitionText(s, ctx) })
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
	if !definitionExpression.MatchString(command) {
		return command, nil
	}
	if method == "script" {
		return definitionText(command, ctx), nil
	}
	// Remove whitespace inside expressions so they stay together during
	// splitting. Only the author of the template can introduce more words.
	words, err := types.SplitInstallCommand(method, definitionExpression.ReplaceAllString(command, "{{$1}}"))
	if err != nil {
		return "", err
	}
	for i, word := range words {
		words[i] = definitionText(word, ctx)
	}
	return types.JoinCommandWords(words), nil
}

// mapDefinition copies the typed fields and the arbitrary provider tree.
// Use the same walk for expansion and redaction so they cover the same strings.
func mapDefinition(app *types.AppConfig, transform func(string) string) *types.AppConfig {
	out := new(types.AppConfig)
	reflect.ValueOf(out).Elem().Set(mapDefinitionValue(reflect.ValueOf(app).Elem(), transform))
	return out
}

func mapDefinitionValue(v reflect.Value, transform func(string) string) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.String:
		return reflect.ValueOf(transform(v.String())).Convert(t)
	case reflect.Struct:
		out := reflect.New(t).Elem()
		out.Set(v)
		for i := 0; i < v.NumField(); i++ {
			if out.Field(i).CanSet() {
				out.Field(i).Set(mapDefinitionValue(v.Field(i), transform))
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
		out.Elem().Set(mapDefinitionValue(v.Elem(), transform))
		return out
	case reflect.Map:
		out := reflect.MakeMapWithSize(t, v.Len())
		for iter := v.MapRange(); iter.Next(); {
			out.SetMapIndex(mapDefinitionValue(iter.Key(), transform), mapDefinitionValue(iter.Value(), transform))
		}
		return out
	case reflect.Slice:
		out := reflect.MakeSlice(t, v.Len(), v.Len())
		for i := range v.Len() {
			out.Index(i).Set(mapDefinitionValue(v.Index(i), transform))
		}
		return out
	default:
		return mapDefinitionValue(v.Elem(), transform)
	}
}
