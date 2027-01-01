// Command dryrunplugin stands in for a plugin during dry runs of the whole
// CLI. DRY_RUN_PLUGIN has its plugin info. It answers questions, and creates
// the file plugin-acted in the home folder when it is asked to change something.
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func main() {
	info := os.Getenv("DRY_RUN_PLUGIN")
	if len(os.Args) == 2 && os.Args[1] == "--plugin-info" {
		fmt.Println(info)
		return
	}
	if len(os.Args) != 5 { // --request <file> --response <file>
		log.Fatal("unexpected arguments")
	}
	if err := answer(info, os.Args[2], os.Args[4]); err != nil {
		log.Fatal(err)
	}
}

func answer(info, requestPath, responsePath string) error {
	var plugin sdk.PluginInfo
	if err := json.Unmarshal([]byte(info), &plugin); err != nil {
		return err
	}
	data, err := os.ReadFile(requestPath) //nolint:gosec // the path DevEx passes to every plugin
	if err != nil {
		return err
	}
	var request sdk.Request
	if err := json.Unmarshal(data, &request); err != nil {
		return err
	}
	response, err := os.OpenFile(responsePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // the path DevEx passes to every plugin
	if err != nil {
		return err
	}
	defer func() { _ = response.Close() }()

	items := []string{""}
	if len(request.Items) > 0 {
		items = nil
	}
	for _, raw := range request.Items {
		var item struct{ ID string }
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		items = append(items, item.ID)
	}
	if request.Command == sdk.CommandDescribe || request.Command == sdk.CommandSchema {
		items = []string{""}
	}
	for _, item := range items {
		result, err := resultFor(plugin.Name, item, request)
		if err != nil {
			return err
		}
		if err := json.NewEncoder(response).Encode(map[string]any{
			"type": "result", "item": item, "status": result.Status, "data": result.Data,
		}); err != nil {
			return err
		}
	}
	return nil
}

func resultFor(plugin, item string, request sdk.Request) (sdk.Result, error) {
	switch request.Command {
	case sdk.CommandSchema:
		return sdk.Result{Status: sdk.StatusInstalled, Data: json.RawMessage(`{"properties":{"item":{"type":"object"}}}`)}, nil
	case sdk.CommandDescribe:
		data, err := json.Marshal(sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion, Plugin: plugin, Command: request.TargetCommand,
			Actions: []sdk.PlannedAction{{Kind: sdk.ActionPackage, Target: "described-package", Scope: sdk.ScopeSystem}},
		})
		return sdk.Result{Status: sdk.StatusInstalled, Data: data}, err
	case sdk.CommandIsInstalled: // only Docker is
		if item == "Docker" || item == "docker" {
			return sdk.Result{Status: sdk.StatusInstalled}, nil
		}
		return sdk.Result{Status: sdk.StatusNotInstalled}, nil
	case "report":
		return sdk.Result{Status: sdk.StatusInstalled, Data: json.RawMessage(
			`{"project_path":".","technologies":[{"name":"Python","category":"Language","confidence":10}],"summary":{"primary_language":"Python"}}`)}, nil
	}
	if request.Options.DryRun {
		fmt.Printf("%s was asked for a dry run of %s\n", plugin, request.Command)
		return sdk.Result{Status: sdk.StatusPlanned}, nil
	}
	return sdk.Result{Status: sdk.StatusInstalled}, os.WriteFile(filepath.Join(os.Getenv("HOME"), "plugin-acted"), nil, 0o600) //nolint:gosec // the spec sets HOME
}
