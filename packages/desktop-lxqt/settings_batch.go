package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	paths := make([]string, 0, len(configuration))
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

// Qt falls back to the system file key by key. Our INI reader takes the
// last occurrence, so put the user's settings last for lookups only.
func addPanelPlugins(data, defaults string) string {
	effective := defaults + "\n[General]\n" + data
	if panels := panelList(effective); panels != rawINIValue(effective, "General", "panels") {
		data = setINIValue(data, "General", "panels", panels)
	}
	list := rawINIValue(effective, "panel1", "plugins")
	types := map[string]bool{}
	used := map[string]bool{}
	var plugins []string
	for entry := range strings.SplitSeq(list, ",") {
		name := strings.Trim(strings.TrimSpace(entry), `"`)
		if name == "" || name == "@Invalid()" {
			continue
		}
		plugins = append(plugins, entry)
		used[name] = true
		types[iniValue(effective, name, "type")] = true
	}
	lines := strings.Split(effective, "\n")
	for _, kind := range []string{"mainmenu", "taskbar", "tray", "worldclock"} {
		if types[kind] || kind == "mainmenu" && types["fancymenu"] {
			continue
		}
		name := availableInstance(lines, used, kind)
		data = setINIValue(data, name, "type", kind)
		plugins = append(plugins, " "+name)
	}
	updated := strings.TrimSpace(strings.Join(plugins, ","))
	if updated == list {
		return data
	}
	return setINIValue(data, "panel1", "plugins", updated)
}

func availableInstance(lines []string, used map[string]bool, kind string) string {
	name := kind
	for i := 2; ; i++ {
		header, _ := findINI(lines, name, "type")
		if !used[name] && header < 0 {
			return name
		}
		name = fmt.Sprintf("%s%d", kind, i)
	}
}

func (part part) apply() ([]sdk.Change, error) {
	if err := part.available(); err != nil {
		return nil, err
	}
	if part.file != panelFile {
		return editFile(part.file, part.merge)
	}
	defaults, err := systemSetting(panelFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return editFile(part.file, func(old string) string {
		return part.merge(addPanelPlugins(old, defaults))
	})
}

func (part part) merge(old string) string {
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
