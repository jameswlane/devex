package main

import (
	"context"
	"fmt"
	"os"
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

func wayland() bool { return os.Getenv("XDG_SESSION_TYPE") == "wayland" }

func (part part) available() error {
	if !sdk.CommandExists(part.program) {
		return fmt.Errorf("%s is not installed", part.program)
	}
	return nil
}

func planParts(command string, parts []part) ([]sdk.Result, error) {
	var paths []string
	for _, part := range parts {
		if err := part.available(); err != nil {
			return nil, err
		}
		paths = append(paths, configPath(part.file))
	}
	return planned(command, paths...), nil
}

func panelList(old string) string {
	value := rawINIValue(old, "General", "panels")
	if value == "" {
		return "panel1"
	}
	for name := range strings.SplitSeq(value, ",") {
		if strings.Trim(strings.TrimSpace(name), `"`) == "panel1" {
			return value
		}
	}
	return value + ", panel1"
}

func (part part) apply() ([]sdk.Change, error) {
	if err := part.available(); err != nil {
		return nil, err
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
				if k == "panels" {
					v = panelList(old)
				}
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
		return planParts("configure", configuration)
	}
	fmt.Println("Configuring LXQt desktop environment...")
	result := sdk.Result{Item: "configure"}
	var failures []string
	for _, part := range configuration {
		if part.file == sessionFile && wayland() {
			fmt.Println("Skipping X11 keyboard and mouse settings on Wayland.")
			part.name = "session environment"
			part.values = "[Environment]\nGTK_CSD=0"
		}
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
