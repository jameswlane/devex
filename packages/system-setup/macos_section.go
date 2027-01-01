package main

import (
	"fmt"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// printNextStep ends a preview of a macOS section: with unchanged for a dry run,
// and otherwise with the command that applies it.
func printNextStep(dryRun bool, command, config, unchanged string) {
	if dryRun {
		fmt.Println(unchanged)
		return
	}
	hint := "devex plugin run system-setup " + command + " --apply"
	if config != "" {
		hint += " --config " + shellQuote(config)
	}
	fmt.Printf("To apply these changes, run: %s\n", hint)
}

func (p *SystemSetupPlugin) newDescription(command string) sdk.Description {
	return sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       command,
		Actions:       []sdk.PlannedAction{},
	}
}
