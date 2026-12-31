package main

import (
	"context"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
)

type part struct{ name, file, program, values string }

var panel = part{"panel", panelFile, "lxqt-panel", panelSettings}

var configuration = []part{
	panel,
	{"session", sessionFile, "lxqt-session", `[Environment]
GTK_CSD=0

[Keyboard]
delay=500
interval=30

[Mouse]
accel_factor=20
accel_threshold=10
left_handed=false`},
	{"Qt mouse settings", qtFile, "lxqt-session", `[Qt]
doubleClickInterval=400
wheelScrollLines=3`},
}

func configurePaths() []string {
	var paths []string
	for _, part := range configuration {
		paths = append(paths, configPath(part.file))
	}
	return paths
}

func (part part) apply() ([]sdk.Change, error) {
	if !sdk.CommandExists(part.program) {
		return nil, fmt.Errorf("%s is not installed", part.program)
	}
	return editFile(part.file, func(old string) string {
		section := "General"
		for line := range strings.Lines(part.values) {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "[") {
				section = strings.Trim(line, "[]")
				continue
			}
			if k, v, ok := strings.Cut(line, "="); ok {
				old = setINIValue(old, section, k, v)
			}
		}
		return old
	})
}

func (p *LXQtPlugin) handleConfigure(_ context.Context, cc *sdk.CommandContext, _ []LXQtItem, _ LXQtSettings) ([]sdk.Result, error) {
	if err := p.requireLXQt(); err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return planned("configure", configurePaths()...), nil
	}
	fmt.Println("Configuring LXQt desktop environment...")
	result := sdk.Result{Item: "configure"}
	var failures []string
	for _, part := range configuration {
		changes, err := part.apply()
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", part.name, err))
			continue
		}
		fmt.Printf("✓ Configured %s\n", part.name)
		result.Changes = append(result.Changes, changes...)
	}
	result.Status = settingsfile.Status(result.Changes)
	if len(failures) > 0 {
		result.Status = sdk.StatusFailed
		result.Error = "Failed to configure " + strings.Join(failures, ", ")
		fmt.Println(result.Error)
	} else {
		fmt.Println("LXQt configuration complete!")
	}
	if len(result.Changes) > 0 {
		fmt.Println(restart)
	}
	return []sdk.Result{result}, nil
}
